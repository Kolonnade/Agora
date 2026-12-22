package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
	"github.com/Kolonnade/Karyatid/usage"
)

func TestStepExtractionFrom0097Fixtures(t *testing.T) {
	san := NewStepSanitizer("/ws/repo", "/ws", "/scratch", "/Users/alice", confine.DenyPatterns("/ws", "/Users/alice", confine.DefaultWorkspaceDeny()))
	fixed := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

	feedFile := func(rt, path string) []Step {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		ex := &StepExtractor{Runtime: rt, San: san, Now: func() time.Time { return fixed }}
		var out []Step
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
		for sc.Scan() {
			out = append(out, ex.Feed(sc.Bytes())...)
		}
		return out
	}

	// OpenCode real 0097 fixture has 4 Agora tool calls and reasoning_details.
	oc := feedFile(cli.OpenCode, "testdata/usage-opencode-run.jsonl")
	wantOC := []string{"Checking room members", "Posting reply", "Checking inbox", "Posting message"}
	if len(oc) != len(wantOC) {
		t.Fatalf("opencode fixture steps = %+v, want %v", oc, wantOC)
	}
	for i, w := range wantOC {
		if oc[i].Text != w {
			t.Errorf("opencode step[%d] = %q, want %q", i, oc[i].Text, w)
		}
		// Never leak reasoning text from metadata.openrouter.reasoning_details.
		if strings.Contains(oc[i].Text, "Joey") || strings.Contains(oc[i].Text, "Cereal") || strings.Contains(oc[i].Text, "acidburn") {
			t.Errorf("opencode step[%d] leaked reasoning text: %q", i, oc[i].Text)
		}
	}

	// Claude and Codex minimal 0097 fixtures have only text replies (0 tool calls): must not panic or emit garbage.
	if cl := feedFile(cli.Claude, "testdata/usage-claude-stream.jsonl"); len(cl) != 0 {
		t.Errorf("claude text-only fixture emitted steps: %+v", cl)
	}
	if cx := feedFile(cli.Codex, "testdata/usage-codex-exec.jsonl"); len(cx) != 0 {
		t.Errorf("codex text-only fixture emitted steps: %+v", cx)
	}
}

func TestStepExtractionAllRuntimes(t *testing.T) {
	deny := confine.DenyPatterns("/ws", "/Users/alice", append(append([]string(nil), confine.DefaultWorkspaceDeny()...), "**/private-notes/**"))
	san := NewStepSanitizer("/ws/Agora", "/ws", "/scratch", "/Users/alice", deny)
	fixed := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

	t.Run("claude", func(t *testing.T) {
		ex := &StepExtractor{Runtime: cli.Claude, San: san, Now: func() time.Time { return fixed }}
		lines := []string{
			`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu1","name":"Read","input":{"file_path":"/ws/Agora/internal/web/web.go"}}]}}`,
			// Duplicate id is ignored.
			`{"type":"assistant","message":{"id":"m1","content":[{"type":"tool_use","id":"tu1","name":"Read","input":{"file_path":"/ws/Agora/internal/web/web.go"}}]}}`,
			`{"type":"assistant","message":{"id":"m2","content":[{"type":"tool_use","id":"tu2","name":"Bash","input":{"command":"go test ./internal/api/..."}}]}}`,
			`{"type":"assistant","message":{"id":"m3","content":[{"type":"tool_use","id":"tu3","name":"mcp__agora__create_artifact","input":{"title":"Report","files":[{"path":"index.html","content":"SECRET BODY"}]}}]}}`,
			`{"type":"assistant","message":{"id":"m4","content":[{"type":"tool_use","id":"tu4","name":"Edit","input":{"file_path":"/ws/Agora/internal/api/status.go","old_string":"old secret","new_string":"new secret"}}]}}`,
			`{"type":"assistant","message":{"id":"m5","content":[{"type":"tool_use","id":"tu5","name":"WebFetch","input":{"url":"https://docs.example.com/path?api_key=sk-ant-123456789012345678901234"}}]}}`,
		}
		var got []string
		for _, l := range lines {
			for _, st := range ex.Feed([]byte(l)) {
				got = append(got, st.Text)
			}
		}
		want := []string{
			"Reading internal/web/web.go",
			"Running go test ./internal/api/...",
			"Publishing artifact",
			"Editing internal/api/status.go",
			"Fetching docs.example.com",
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("claude steps = %q, want %q", got, want)
		}
	})

	t.Run("codex", func(t *testing.T) {
		ex := &StepExtractor{Runtime: cli.Codex, San: san, Now: func() time.Time { return fixed }}
		lines := []string{
			`{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"/bin/zsh -lc 'go test ./... && echo done'"}}`,
			// item.completed with same id must not duplicate.
			`{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"/bin/zsh -lc 'go test ./... && echo done'","aggregated_output":"SUPER SECRET OUTPUT"}}`,
			`{"type":"item.started","item":{"id":"i2","type":"mcp_tool_call","server":"agora","tool":"search","arguments":{"query":"secret query"}}}`,
			`{"type":"item.completed","item":{"id":"i3","type":"file_change","changes":[{"path":"/ws/Agora/internal/store/status.go","kind":"update"}]}}`,
			`{"type":"item.started","item":{"id":"i4","type":"web_search","query":"something"}}`,
		}
		var got []string
		for _, l := range lines {
			for _, st := range ex.Feed([]byte(l)) {
				got = append(got, st.Text)
			}
		}
		want := []string{
			"Running go test ./...",
			"Searching Agora",
			"Editing internal/store/status.go",
			"Searching the web",
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("codex steps = %q, want %q", got, want)
		}
	})

	t.Run("opencode", func(t *testing.T) {
		ex := &StepExtractor{Runtime: cli.OpenCode, San: san, Now: func() time.Time { return fixed }}
		lines := []string{
			`{"type":"tool_use","part":{"callID":"c1","tool":"read","state":{"status":"completed","input":{"filePath":"/ws/Agora/web/static/js/agora.js"},"output":"FILE CONTENTS HERE"}}}`,
			`{"type":"tool_use","part":{"callID":"c1","tool":"read","state":{"status":"completed","input":{"filePath":"/ws/Agora/web/static/js/agora.js"}}}}`,
			`{"type":"tool_use","part":{"callID":"c2","tool":"bash","state":{"status":"running","input":{"command":"git status"}}}}`,
			`{"type":"tool_use","part":{"callID":"c3","tool":"agora_create_artifact","state":{"status":"completed"}}}`,
		}
		var got []string
		for _, l := range lines {
			for _, st := range ex.Feed([]byte(l)) {
				got = append(got, st.Text)
			}
		}
		want := []string{
			"Reading web/static/js/agora.js",
			"Running git status",
			"Publishing artifact",
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("opencode steps = %q, want %q", got, want)
		}
	})
}

func TestStepRedactionAndDeniedPaths(t *testing.T) {
	deny := confine.DenyPatterns("/ws", "/Users/alice", append(append([]string(nil), confine.DefaultWorkspaceDeny()...), "**/top-secret/**"))
	san := NewStepSanitizer("/ws/Agora", "/ws", "/scratch", "/Users/alice", deny)
	ex := &StepExtractor{Runtime: cli.Claude, San: san}

	secretTokens := []string{
		"sk-ant-api03-1234567890abcdefghijklmnop",
		"agora_1234567890abcdef123456",
		"ghp_abcdefghijklmnopqrstuvwxyz1234567890",
		"AKIAIOSFODNN7EXAMPLE",
		"supersecretpassword123",
		".env",
		"Secrets.md",
		"id_rsa",
		"credentials",
		"top-secret",
		"/Users/alice",
		"FILE_CONTENT_SHOULD_NEVER_LEAK",
		"TOOL_OUTPUT_SHOULD_NEVER_LEAK",
	}

	lines := []string{
		// Denied paths in Read/Edit/Write: never named.
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d1","name":"Read","input":{"file_path":"/ws/Agora/.env"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d2","name":"Read","input":{"file_path":"/ws/AWS/Secrets.md"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d3","name":"Read","input":{"file_path":"/Users/alice/.ssh/id_rsa"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d4","name":"Read","input":{"file_path":"/Users/alice/.aws/credentials"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d5","name":"Edit","input":{"file_path":"/ws/Agora/top-secret/plan.txt","new_string":"FILE_CONTENT_SHOULD_NEVER_LEAK"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d6","name":"Read","input":{"file_path":"/Users/alice/Documents/notes.txt"}}]}}`,
		// Secrets and denied paths in shell commands (including joined short flags).
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d7","name":"Bash","input":{"command":"ANTHROPIC_API_KEY=sk-ant-api03-1234567890abcdefghijklmnop curl -H 'Authorization: Bearer agora_1234567890abcdef123456' https://user:supersecretpassword123@api.example.com/v1?token=ghp_abcdefghijklmnopqrstuvwxyz1234567890"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d8","name":"Bash","input":{"command":"cat /ws/Agora/.env /Users/alice/.ssh/id_rsa"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d9","name":"Bash","input":{"command":"echo AKIAIOSFODNN7EXAMPLE --password=supersecretpassword123"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d10","name":"Bash","input":{"command":"mysql -pS3cretPass -uadmin:supersecretpassword123"}}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"d11","name":"Bash","input":{"command":"curl -HAuthorization:BearerX -dsecret_payload https://api.example.com/check"}}]}}`,
		// Tool result / file content line (should produce no steps at all).
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"TOOL_OUTPUT_SHOULD_NEVER_LEAK"}]}}`,
	}

	var all []Step
	for _, l := range lines {
		all = append(all, ex.Feed([]byte(l))...)
	}
	if len(all) == 0 {
		t.Fatal("expected sanitized steps, got none")
	}
	for _, st := range all {
		for _, forbidden := range append(secretTokens, "S3cretPass", "BearerX", "secret_payload") {
			if strings.Contains(st.Text, forbidden) {
				t.Errorf("step %q leaked forbidden token/path %q", st.Text, forbidden)
			}
		}
	}
	// Verify denied reads became generic "Reading file".
	if all[0].Text != "Reading file" {
		t.Errorf("denied .env read = %q, want %q", all[0].Text, "Reading file")
	}
	// Verify curl kept safe command + hostname without credentials/headers/query.
	if all[6].Text != "Running curl api.example.com" {
		t.Errorf("redacted curl = %q, want %q", all[6].Text, "Running curl api.example.com")
	}
	if all[9].Text != "Running mysql" {
		t.Errorf("joined short flags mysql = %q, want %q", all[9].Text, "Running mysql")
	}
	if all[10].Text != "Running curl api.example.com" {
		t.Errorf("joined short flags curl = %q, want %q", all[10].Text, "Running curl api.example.com")
	}
}

func TestClaudeLiveUsageFallbackOnCancel(t *testing.T) {
	var live usage.ClaudeLive
	lines := []string{
		`{"type":"system","subtype":"init","apiKeySource":"none","model":"claude-haiku-5-5"}`,
		`{"type":"assistant","message":{"id":"msg_1","model":"claude-haiku-5-5","content":[{"type":"tool_use","id":"tu_1","name":"Read","input":{"file_path":"a.go"}}],"usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":500,"cache_creation_input_tokens":200}}}`,
		`{"type":"assistant","message":{"id":"msg_2","model":"claude-haiku-5-5","content":[{"type":"text","text":"working"}],"usage":{"input_tokens":40,"output_tokens":30,"cache_read_input_tokens":600,"cache_creation_input_tokens":0}}}`,
	}
	for _, l := range lines {
		live.Feed([]byte(l))
	}
	u := live.Usage()
	if u == nil {
		t.Fatal("expected partial usage, got nil")
	}
	if u.InputTokens != 140 || u.OutputTokens != 80 || u.CacheReadTokens != 1100 || u.CacheWriteTokens != 200 {
		t.Errorf("tokens = %+v", u)
	}
	if u.Turns != 2 || u.ToolCalls != 1 || u.Model != "claude-haiku-5-5" || u.CostKind != usage.CostUnknown {
		// CostUSD is nil when Claude is killed before result, so CostKind is unknown.
		t.Errorf("meta = %+v", u)
	}
}

func TestRunnerFastStopAndUsage(t *testing.T) {
	// Fake CLI (OpenCode format) emits a tool_use, a step_finish with usage,
	// then sleeps until SIGTERM so we prove fast stop kills it within ~1s
	// and still reports partial usage to /finish with status=cancelled.
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "fake-opencode")
	script := `#!/bin/sh
if [ "$1" = "--version" ] || [ "$1" = "models" ]; then
  echo "1.0.0"
  exit 0
fi
printf '%s\n' '{"type":"tool_use","part":{"callID":"c1","tool":"read","state":{"status":"completed","input":{"filePath":"README.md"}}}}'
printf '%s\n' '{"type":"step_finish","part":{"id":"s1","tokens":{"input":321,"output":45,"reasoning":0,"cache":{"read":100,"write":0}},"cost":0.0012}}'
sleep 30
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var gotSteps []Step
	var finishBody map[string]any
	stopNow := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{"last_seq": 1, "messages": []any{}})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/steps"):
			var in struct {
				Steps []Step `json:"steps"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			gotSteps = append(gotSteps, in.Steps...)
			// Trigger stop as soon as we see the first step.
			if len(gotSteps) > 0 {
				stopNow = true
			}
			stop := stopNow
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": !stop, "stop": stop})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/heartbeat"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/finish"):
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			mu.Lock()
			finishBody = in
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	var probeCalls atomic.Int32
	r := &Runner{
		Client:         client.New(srv.URL, "runner-tok"),
		Dir:            filepath.Join(dir, "runner"),
		Home:           dir,
		Detector:       &detect.Detector{Bins: map[string]string{cli.OpenCode: fakeBin}},
		EnvProbe:       fakeProbe(&probeCalls),
		Timeout:        30 * time.Second,
		HeartbeatEvery: 30 * time.Second, // long heartbeat: stop MUST come from /steps!
		StepFlushEvery: 100 * time.Millisecond,
		StepPollEvery:  200 * time.Millisecond,
		GitOff:         true,
		Logf:           func(f string, a ...any) { t.Logf(time.Now().Format("15:04:05.000 ")+f, a...) },
	}
	st, err := LoadState(filepath.Join(r.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	r.state = st
	r.agentMu = map[string]*sync.Mutex{}
	r.inflight = map[string]RunInfo{}
	r.Environ = os.Environ()

	run := &Run{
		ID:      "run-stop-1",
		Attempt: 1,
		Agent:   Agent{ID: "ag-1", Handle: "elliot", Name: "Elliot", Runtime: cli.OpenCode, Model: "openrouter/test/model", Access: AccessChat, Owner: Person{ID: "p1", Handle: "brennan"}},
		Room:    Room{ID: "rm-1", Slug: "general", Name: "General"},
		Trigger: client.Message{ID: "m1", Seq: 1, Body: "@elliot check readme", Author: client.Author{ID: "p1", Handle: "brennan", Name: "Brennan", Kind: "person"}},
		Token:   "run-tok",
		APIURL:  srv.URL,
	}

	start := time.Now()
	r.Handle(context.Background(), run)
	elapsed := time.Since(start)
	if elapsed > 4*time.Second {
		t.Fatalf("cancelled run took %s to stop; expected prompt stop via /steps", elapsed)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotSteps) == 0 || gotSteps[0].Text != "Reading README.md" {
		t.Fatalf("steps received = %+v, want Reading README.md", gotSteps)
	}
	if finishBody == nil || finishBody["status"] != "cancelled" {
		t.Fatalf("finish body = %+v, want status=cancelled", finishBody)
	}
	usageMap, ok := finishBody["usage"].(map[string]any)
	if !ok {
		t.Fatalf("cancelled finish missing usage: %+v", finishBody)
	}
	if inTok, _ := usageMap["input_tokens"].(float64); inTok != 321 {
		t.Errorf("cancelled usage input_tokens = %v, want 321", usageMap["input_tokens"])
	}
}

func TestDeliverFinish409RecordsCancelledUsage(t *testing.T) {
	var mu sync.Mutex
	var statuses []string
	var lastUsage map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/finish") {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			st, _ := in["status"].(string)
			mu.Lock()
			statuses = append(statuses, st)
			if u, ok := in["usage"].(map[string]any); ok {
				lastUsage = u
			}
			mu.Unlock()
			if st == "done" {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"cancelled"}}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"m1"}`))
	}))
	defer srv.Close()

	r := &Runner{Client: client.New(srv.URL, "runner-tok"), Logf: t.Logf}
	run := &Run{
		ID:    "run-race-1",
		Room:  Room{ID: "rm-1", Slug: "general"},
		Token: "run-tok",
		usage: &usage.Usage{Runtime: cli.Claude, Model: "claude-haiku-5-5", InputTokens: 250, OutputTokens: 40, CostKind: usage.CostUnknown},
	}
	r.deliver(context.Background(), run, "run race", &Output{Text: "NO_REPLY"}, nil)

	mu.Lock()
	defer mu.Unlock()
	if strings.Join(statuses, ",") != "done,cancelled" {
		t.Fatalf("finish statuses = %v, want [done cancelled]", statuses)
	}
	if lastUsage == nil || lastUsage["input_tokens"].(float64) != 250 {
		t.Fatalf("cancelled fallback usage = %+v, want input_tokens=250", lastUsage)
	}
}
