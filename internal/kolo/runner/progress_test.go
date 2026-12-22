package runner

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/guard"
)

// Scaled clocks for these tests: a minute is 10ms, so the old 20-minute
// limit is 200ms, the stall window (15m) 150ms and the backstop (3h) 1.8s.
const (
	scaledMinute = 10 * time.Millisecond
	oldLimit     = 20 * scaledMinute
)

// claudeStream prints stream-json events every 40ms for d, then the result.
func claudeStream(d time.Duration) string {
	n := int(d / (40 * time.Millisecond))
	return `i=0; while [ $i -lt ` + strconv.Itoa(n) + ` ]; do
  echo '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]},"session_id":"s-long"}'
  sleep 0.04; i=$((i+1))
done
echo '{"type":"result","subtype":"success","is_error":false,"result":"Done after a long while.","session_id":"s-long"}'`
}

// A CLI that keeps streaming events for longer than the old 20-minute
// limit is not stopped: its output is progress.
func TestStreamingRunIsNotKilled(t *testing.T) {
	s := newSetup(t, cli.Claude, claudeStream(3*oldLimit))
	s.r.Stall = 15 * scaledMinute
	s.r.Timeout = 180 * scaledMinute
	s.r.Budget = 90 * time.Second
	start := time.Now()
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	if took := time.Since(start); took < 3*oldLimit {
		t.Fatalf("finished after %s, before the stream ended", took)
	}
	posts := s.f.posts()
	if len(posts) != 1 || posts[0].Body["body"] != "Done after a long while." {
		t.Fatalf("posts %v", posts)
	}
	// The run heartbeats tell Agora the budget.
	var budget any
	for _, r := range s.f.requests() {
		if strings.HasPrefix(r.Path, "/api/v1/runner/runs/") && strings.HasSuffix(r.Path, "/heartbeat") {
			budget = r.Body["budget_seconds"]
		}
	}
	if budget != float64(90) {
		t.Fatalf("budget_seconds %v", budget)
	}
}

// A CLI that goes silent for longer than --stall is stopped, and its
// thread gets a notice with the last report.
func TestSilentRunIsStopped(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"system","subtype":"init","session_id":"s-quiet"}'
sleep 30
echo '{"type":"result","is_error":false,"result":"too late","session_id":"s-quiet"}'`)
	s.r.Stall = 300 * time.Millisecond
	s.r.Timeout = 20 * time.Second
	s.f.hbProgress = map[string]any{"progress_at": time.Now().UTC().Format(time.RFC3339Nano), "progress_doing": "waiting for the build"}
	start := time.Now()
	fin := s.runOne(t, sampleRun())
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("stopped after %s", took)
	}
	if fin["status"] != "failed" || !strings.Contains(fin["error"].(string), "no progress for 300ms") {
		t.Fatalf("finish %v", fin)
	}
	posts := s.f.posts()
	if len(posts) != 1 {
		t.Fatalf("posts %v", posts)
	}
	body := posts[0].Body["body"].(string)
	if !strings.Contains(body, "stopped: no progress for 300ms") || !strings.Contains(body, "last report: waiting for the build") {
		t.Fatalf("notice %q", body)
	}
}

// The backstop (--timeout) still stops a run that keeps streaming.
func TestBackstopStopsRun(t *testing.T) {
	s := newSetup(t, cli.Claude, claudeStream(30*time.Second))
	s.r.Stall = 5 * time.Second
	s.r.Timeout = 400 * time.Millisecond
	start := time.Now()
	fin := s.runOne(t, sampleRun())
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("stopped after %s", took)
	}
	if fin["status"] != "failed" || !strings.Contains(fin["error"].(string), "timed out after 400ms") {
		t.Fatalf("finish %v", fin)
	}
}

// Claude's stream-json: the runner keeps only the result event (the
// reply and the session id); the rest, tool results included, only shows
// progress. The events are as Claude Code 2.1 prints them.
func TestParseClaudeStreamJSON(t *testing.T) {
	big := strings.Repeat("x", 3<<20)
	stream := `{"type":"system","subtype":"init","cwd":"/w","session_id":"fc08f666","tools":[],"mcp_servers":[],"model":"claude-haiku-5-5","permissionMode":"dontAsk"}
{"type":"assistant","message":{"model":"claude-haiku-5-5","id":"msg_1","type":"message","role":"assistant","content":[{"type":"thinking","thinking":"Let me look."}]},"parent_tool_use_id":null,"session_id":"fc08f666"}
{"type":"assistant","message":{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"Read","input":{"file_path":"/w/a.go"}}]},"session_id":"fc08f666"}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"` + big + `"}]},"session_id":"fc08f666"}
{"type":"rate_limit_event","rate_limit_info":{},"uuid":"u","session_id":"fc08f666"}
{"duration_api_ms":687,"stop_reason":"end_turn","session_id":"fc08f666","usage":{"iterations":[{"input_tokens":2,"type":"message"}]},"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"All **done**."}
`
	live := guard.NewLiveness()
	started := time.Now()
	sink := guard.NewStreamSink(live, guard.KeepFor(cli.Claude), 64<<20)
	// In odd-sized chunks, as a pipe delivers them.
	src := strings.NewReader(stream)
	buf := make([]byte, 4093)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			_, _ = sink.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
	}
	if quiet, _ := live.Since(); quiet >= time.Since(started) {
		t.Fatal("the stream did not count as progress")
	}
	kept := sink.Bytes()
	if len(kept) > 2000 || bytes.Contains(kept, []byte(`"tool_use"`)) {
		t.Fatalf("kept %d bytes: %.200s", len(kept), kept)
	}
	res, err := runtime.Parse(cli.Claude, kept, nil)
	if err != nil || res.Text != "All **done**." || res.SessionID != "fc08f666" || res.Err != "" {
		t.Fatalf("parse %+v %v", res, err)
	}

	// An error result is the error.
	sink = guard.NewStreamSink(nil, guard.KeepFor(cli.Claude), 64<<20)
	_, _ = sink.Write([]byte(`{"type":"system","subtype":"init","session_id":"s2"}` + "\n" +
		`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"","session_id":"s2"}`))
	res, err = runtime.Parse(cli.Claude, sink.Bytes(), nil)
	if err != nil || res.Err != "error_max_turns" || res.SessionID != "s2" {
		t.Fatalf("error result %+v %v", res, err)
	}
	// No result at all (killed): no answer.
	sink = guard.NewStreamSink(nil, guard.KeepFor(cli.Claude), 64<<20)
	_, _ = sink.Write([]byte(`{"type":"assistant","message":{"content":[]},"session_id":"s3"}` + "\n"))
	if _, err := runtime.Parse(cli.Claude, sink.Bytes(), nil); err == nil {
		t.Fatal("no result parsed as an answer")
	}
}

// A report_progress call that Agora took counts as progress at once, with
// its doing; one Agora refused does not.
func TestReportProgressThroughLocalMCP(t *testing.T) {
	s := newSetup(t, cli.Claude, `true`)
	run := sampleRun()
	run.live = guard.NewLiveness()
	started := time.Now()
	lm, err := s.r.serveMCP(context.Background(), run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()
	cs, err := connectLocal(t, lm.URL, run.Token)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	out, isErr := callText(t, cs, "report_progress", map[string]any{"doing": "running the tests", "eta_minutes": 10, "percent": 70})
	if isErr || !strings.Contains(out, "Next report in about 5 minutes") {
		t.Fatalf("report_progress: %v %s", isErr, out)
	}
	quiet, doing := run.live.Since()
	if quiet >= time.Since(started) || doing != "running the tests" {
		t.Fatalf("liveness %s %q", quiet, doing)
	}
	var sent map[string]any
	for _, r := range s.f.requests() {
		if r.Path == "/api/v1/runs/current/progress" {
			sent = r.Body
		}
	}
	if sent["doing"] != "running the tests" || sent["eta_minutes"] != float64(10) || sent["percent"] != float64(70) {
		t.Fatalf("sent %v", sent)
	}

	refused := progressCaller{Caller: client.New(s.f.URL, "agora_WrongToken").Caller(), live: guard.NewLiveness()}
	started = time.Now()
	st, _, _, _ := refused.Do(context.Background(), "", http.MethodPost, "/api/v1/runs/current/progress", strings.NewReader(`{"doing":"x","eta_minutes":1}`), nil)
	// Nothing was recorded, so the quiet time goes back to before started.
	elapsed := time.Since(started)
	if quiet, doing := refused.live.Since(); st != http.StatusUnauthorized || quiet < elapsed || doing != "" {
		t.Fatalf("a refused report counted: %d %s", st, quiet)
	}
}

// The prompt gives the budget and asks for progress reports.
func TestPromptHasBudget(t *testing.T) {
	run := sampleRun()
	run.budget = 30 * time.Minute
	p := BuildPrompt(run, 0)
	for _, want := range []string{
		"You have about 30 minutes for this run (budget).",
		"Call report_progress about every 5 minutes with what you're doing and a rough ETA.",
		"Commit and keep the status note current as you go.",
		"Near the budget, wrap up and give your next step (continue to keep going).",
	} {
		if !strings.Contains(p.System, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	run.budget = 0
	if p := BuildPrompt(run, 0); !strings.Contains(p.System, "You have about 1 hour for this run") {
		t.Error("the default budget is not 1 hour")
	}
	for d, want := range map[time.Duration]string{time.Hour: "about 1 hour", 2 * time.Hour: "about 2 hours", 90 * time.Minute: "about 1.5 hours", 20 * time.Minute: "about 20 minutes"} {
		if got := budgetWords(d); got != want {
			t.Errorf("budgetWords(%s) = %q, want %q", d, got, want)
		}
	}
}

// Per-agent budgets override the runner's.
func TestBudgetFor(t *testing.T) {
	r := &Runner{Budget: 45 * time.Minute, BudgetFor: map[string]time.Duration{"chatty": 10 * time.Minute}}
	if r.budgetFor("chatty") != 10*time.Minute || r.budgetFor("@Chatty") != 10*time.Minute || r.budgetFor("coder") != 45*time.Minute {
		t.Fatal("budgetFor")
	}
	if (&Runner{}).budgetFor("x") != DefaultBudget || (&Runner{}).stall() != guard.DefaultStall {
		t.Fatal("defaults")
	}
}
