package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/taskfiles"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/detect"
)

const runnerKey = "agora_RunnerKey0123456789"

// script writes an executable shell script.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

type req struct {
	Method, Path, Auth string
	Body               map[string]any
}

// fake is just enough of Agora's runner API.
type fake struct {
	*httptest.Server
	mu        sync.Mutex
	reqs      []req
	runs      []*Run
	cancelRun bool // heartbeat answers 409
	// serving is the runner runOne started last ("" for none). A claim that
	// a stopped one left on its way gets no run: it would be lost, where
	// Agora queues it again when its lease ends.
	serving  string
	finished chan map[string]any
	// unavailable is how many "finish" and "post" calls answer 503 first,
	// as a restarting server behind a proxy does.
	unavailable map[string]int
	// listed is what GET .../messages returns after the run starts: the
	// first listing (the runner's starting point) gets only last_seq 10.
	listed []map[string]any
	lists  int
	// tasks is what GET /api/v1/tasks returns; taskQueries records its
	// queries.
	tasks       []map[string]any
	taskQueries []string
	// onePerAgent hands out a run only while its agent has none running,
	// as the server does (ClaimRun); running maps a run id to its agent.
	onePerAgent bool
	running     map[string]string
	claims      int
	// claimBodies are the claims' bodies (0187: one_shot).
	claimBodies []map[string]any
	// legacy refuses the heartbeat's concurrency and workers, as an Agora
	// from before 0038 does; legacyKinds its kinds, as one from before
	// 0050 does.
	legacy      bool
	legacyKinds bool
	// legacyHash refuses the heartbeat's runtimes_hash, as an Agora from
	// before 0118 does; storedHash is the hash of the runtimes report it
	// last stored, as a newer one keeps it.
	legacyHash bool
	storedHash string
	// remove answers heartbeats with remove: true, as Agora does for a
	// runner its owner removed (0088).
	remove bool
	// files are the assets the run token may download (0041), by id.
	files map[string]fakeFile
	// legacyClaim refuses the claim's kinds, as an Agora from before 0034
	// does; gitClaims are git_status claims to hand out first.
	legacyClaim bool
	gitClaims   []map[string]any
	// hbProgress is added to run heartbeat answers: the run's last
	// report_progress, as Agora returns it (0064).
	hbProgress map[string]any
	// taskState is what POST /api/v1/runner/tasks/state answers (0053), by
	// task id; nil answers 404, as an Agora from before 0053 does.
	taskState map[string]map[string]any
	// extra, when set, answers a request first (it reports whether it
	// did): a test's own endpoints, such as stateful tasks (0175).
	extra func(w http.ResponseWriter, r *http.Request, body map[string]any) bool
	// tokens are more run tokens it accepts (runs with their own).
	tokens []string
}

// fakeFile is an asset the fake serves: its metadata, its bytes, and an
// image's display variant.
type fakeFile struct {
	Asset   client.Asset
	Data    []byte
	Display []byte
}

func (f *fake) addFile(a client.Asset, data []byte, display []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.files == nil {
		f.files = map[string]fakeFile{}
	}
	if a.Size == 0 {
		a.Size = int64(len(data))
	}
	f.files[a.ID] = fakeFile{Asset: a, Data: data, Display: display}
}

func newFake(t *testing.T) *fake {
	f := &fake{finished: make(chan map[string]any, 10)}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fake) requests() []req {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]req(nil), f.reqs...)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(b, &body)
	f.mu.Lock()
	f.reqs = append(f.reqs, req{r.Method, r.URL.Path, r.Header.Get("Authorization"), body})
	f.mu.Unlock()
	p := r.URL.Path
	auth := r.Header.Get("Authorization")
	runnerPath := strings.HasPrefix(p, "/api/v1/runner/")
	f.mu.Lock()
	otherToken := slices.Contains(f.tokens, strings.TrimPrefix(auth, "Bearer "))
	f.mu.Unlock()
	if runnerPath && auth != "Bearer "+runnerKey || !runnerPath && auth != "Bearer agora_RunToken0123456789" && !otherToken {
		writeJSON(w, 401, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "bad key"}})
		return
	}
	kind := ""
	if strings.HasSuffix(p, "/finish") {
		kind = "finish"
	} else if r.Method == "POST" && strings.HasSuffix(p, "/messages") {
		kind = "post"
	}
	if kind != "" {
		f.mu.Lock()
		down := f.unavailable[kind] > 0
		if down {
			f.unavailable[kind]--
		}
		f.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "<html>503 Service Unavailable</html>")
			return
		}
	}
	f.mu.Lock()
	extra := f.extra
	f.mu.Unlock()
	if extra != nil && extra(w, r, body) {
		return
	}
	switch {
	case p == "/api/v1/runner/heartbeat":
		f.mu.Lock()
		legacy, legacyKinds, remove := f.legacy, f.legacyKinds, f.remove
		f.mu.Unlock()
		if _, ok := body["concurrency"]; ok && legacy {
			writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "bad_request", "message": `invalid JSON body: json: unknown field "concurrency"`}})
			return
		}
		if _, ok := body["kinds"]; ok && legacyKinds {
			writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "bad_request", "message": `invalid JSON body: json: unknown field "kinds"`}})
			return
		}
		hash, hasHash := body["runtimes_hash"].(string)
		f.mu.Lock()
		legacyHash := f.legacyHash
		f.mu.Unlock()
		if hasHash && legacyHash {
			writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "bad_request", "message": `invalid JSON body: json: unknown field "runtimes_hash"`}})
			return
		}
		if remove {
			writeJSON(w, 200, map[string]any{"agents": []any{}, "lease_seconds": 120, "remove": true})
			return
		}
		out := map[string]any{"agents": []any{map[string]any{"id": "ag1", "handle": "elliot", "runtime": "claude"}}, "lease_seconds": 120}
		if hasHash {
			f.mu.Lock()
			if _, full := body["runtimes"]; full {
				f.storedHash = hash
				out["need_runtimes"] = false
			} else {
				out["need_runtimes"] = hash != f.storedHash
			}
			f.mu.Unlock()
		}
		writeJSON(w, 200, out)
	case p == "/api/v1/runner/git":
		writeJSON(w, 200, map[string]any{"ok": true, "changed": true})
	case p == "/api/v1/runner/claim":
		f.mu.Lock()
		if _, ok := body["kinds"]; ok && f.legacyClaim {
			f.mu.Unlock()
			writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "invalid", "message": `invalid JSON body: json: unknown field "kinds"`}})
			return
		}
		if len(f.gitClaims) > 0 && body["kinds"] != nil {
			g := f.gitClaims[0]
			f.gitClaims = f.gitClaims[1:]
			f.mu.Unlock()
			writeJSON(w, 200, map[string]any{"run": g})
			return
		}
		if from := r.Header.Get(testRunnerHeader); from != "" && from != f.serving {
			f.mu.Unlock()
			w.WriteHeader(204)
			return
		}
		f.claims++
		f.claimBodies = append(f.claimBodies, body)
		var run *Run
		for i, q := range f.runs {
			if f.onePerAgent && slices.Contains(slices.Collect(maps.Values(f.running)), q.Agent.ID) {
				continue
			}
			run, f.runs = q, slices.Delete(f.runs, i, i+1)
			if f.running == nil {
				f.running = map[string]string{}
			}
			f.running[run.ID] = run.Agent.ID
			break
		}
		f.mu.Unlock()
		if run == nil {
			time.Sleep(20 * time.Millisecond)
			w.WriteHeader(204)
			return
		}
		writeJSON(w, 200, run)
	case strings.HasSuffix(p, "/heartbeat"):
		f.mu.Lock()
		c := f.cancelRun
		f.mu.Unlock()
		if c {
			writeJSON(w, 409, map[string]any{"error": map[string]string{"code": "conflict", "message": "cancelled"}})
			return
		}
		ans := map[string]any{"lease_seconds": 120}
		f.mu.Lock()
		maps.Copy(ans, f.hbProgress)
		f.mu.Unlock()
		writeJSON(w, 200, ans)
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/runs/") && strings.HasSuffix(p, "/progress"):
		writeJSON(w, 200, map[string]any{"ok": true, "next_report_in_minutes": 5, "note": "Noted. Next report in about 5 minutes."})
	case strings.HasSuffix(p, "/finish"):
		f.mu.Lock()
		delete(f.running, strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/runner/runs/"), "/finish"))
		f.mu.Unlock()
		f.finished <- body
		writeJSON(w, 200, map[string]any{})
	case r.Method == "POST" && p == "/api/v1/runner/tasks/state":
		f.mu.Lock()
		known := f.taskState
		out := []map[string]any{}
		ts, _ := body["tasks"].([]any)
		for _, x := range ts {
			id, _ := x.(map[string]any)["id"].(string)
			if st, ok := known[id]; ok {
				out = append(out, map[string]any{"id": id, "status": st["status"], "room_id": st["room_id"], "team_id": st["team_id"]})
			}
		}
		f.mu.Unlock()
		if known == nil {
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": p}})
			return
		}
		writeJSON(w, 200, map[string]any{"tasks": out})
	case r.Method == "GET" && p == "/api/v1/me":
		writeJSON(w, 200, map[string]any{"member": map[string]any{"handle": "elliot"},
			"key": map[string]any{"label": "run", "scopes": []string{"rooms:read", "messages:write", "assets:read", "assets:write", "tasks:write"}}})
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/assets/"):
		rest := strings.TrimPrefix(p, "/api/v1/assets/")
		id, sub, _ := strings.Cut(rest, "/")
		f.mu.Lock()
		ff, found := f.files[id]
		f.mu.Unlock()
		if !found {
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "no such file in your rooms"}})
			return
		}
		switch sub {
		case "":
			writeJSON(w, 200, map[string]any{"asset": ff.Asset})
		case "content":
			w.Header().Set("Content-Type", ff.Asset.ContentType)
			w.Header().Set("Content-Disposition", `attachment; filename="`+ff.Asset.Filename+`"`)
			_, _ = w.Write(ff.Data)
		case "content/display":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(ff.Display)
		default:
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "no such variant"}})
		}
	case r.Method == "POST" && strings.HasSuffix(p, "/assets"):
		writeJSON(w, 201, map[string]any{"asset": map[string]any{"id": "as-" + fmt.Sprint(body["filename"]), "filename": body["filename"], "content_type": body["content_type"], "size": body["size"]}})
	case r.Method == "PUT" && strings.HasSuffix(p, "/content"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/assets/"), "/content")
		writeJSON(w, 200, map[string]any{"asset": map[string]any{"id": id, "status": "ready"}})
	case r.Method == "POST" && strings.HasSuffix(p, "/messages"):
		writeJSON(w, 201, map[string]any{"message": map[string]any{"id": "m-reply"}})
	case r.Method == "GET" && p == "/api/v1/tasks":
		f.mu.Lock()
		f.taskQueries = append(f.taskQueries, r.URL.RawQuery)
		ts := append([]map[string]any{}, f.tasks...)
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"tasks": ts})
	case r.Method == "GET" && strings.HasSuffix(p, "/messages"):
		f.mu.Lock()
		f.lists++
		msgs := []map[string]any{}
		if f.lists > 1 && r.URL.Query().Get("thread") == "" {
			msgs = append(msgs, f.listed...)
		}
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"messages": msgs, "last_seq": 10})
	default:
		writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": p}})
	}
}

func (f *fake) posts() []req {
	var out []req
	for _, r := range f.requests() {
		if r.Method == "POST" && strings.HasSuffix(r.Path, "/messages") {
			out = append(out, r)
		}
	}
	return out
}

type setup struct {
	f     *fake
	r     *Runner
	bin   string
	dir   string
	home  string
	argsF string
}

func newSetup(t *testing.T, runtime, body string) *setup {
	t.Helper()
	s := &setup{f: newFake(t), bin: t.TempDir(), dir: t.TempDir(), home: t.TempDir()}
	s.argsF = filepath.Join(s.bin, "args.txt")
	exe := script(t, s.bin, runtime, `case "$1" in --version) echo 1.0.0; exit;; models) exit;; esac
printf '%s\n' "$@" > "`+s.argsF+`"
env > "`+s.argsF+`.env"
`+body)
	s.r = &Runner{
		Client: client.New(s.f.URL, runnerKey), Name: "test", Hostname: "host", Dir: s.dir,
		Detector:       &detect.Detector{Bins: map[string]string{runtime: exe}, Only: []string{runtime}, Home: s.home},
		Environ:        []string{"HOME=" + s.home, "PATH=/usr/bin:/bin", "AGORA_KEY=agora_ShouldNotLeak000", "CODEX_HOME=" + filepath.Join(s.home, ".codex")},
		Timeout:        10 * time.Second,
		HeartbeatEvery: 50 * time.Millisecond,
		ClaimWait:      1,
		Logf:           testLogf(t),
	}
	return s
}

// testLogf is t.Logf until the test ends, then silent: a heartbeat or
// claim goroutine that logs a moment after the test has finished would
// otherwise panic ("Log in goroutine after … has completed").
func testLogf(t *testing.T) func(string, ...any) {
	var mu sync.Mutex
	done := false
	t.Cleanup(func() { mu.Lock(); done = true; mu.Unlock() })
	return func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			t.Logf(format, args...)
		}
	}
}

const testRunnerHeader = "X-Test-Runner"

// asRunner marks requests as coming from one of a test's runners.
type asRunner struct {
	name string
	next http.RoundTripper
}

func (a asRunner) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(testRunnerHeader, a.name)
	return a.next.RoundTrip(req)
}

// runOne queues run, serves until it finishes, and returns the finish body.
func (s *setup) runOne(t *testing.T, run *Run) map[string]any {
	t.Helper()
	c, h := *s.r.Client, *s.r.Client.HTTP
	if a, ok := h.Transport.(asRunner); ok {
		h.Transport = a.next
	}
	s.f.mu.Lock()
	s.f.runs = append(s.f.runs, run)
	s.f.serving = fmt.Sprintf("%s after %d requests", run.ID, len(s.f.reqs))
	h.Transport = asRunner{s.f.serving, h.Transport}
	s.f.mu.Unlock()
	c.HTTP = &h
	s.r.Client = &c
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}()
	select {
	case fin := <-s.f.finished:
		return fin
	case <-time.After(15 * time.Second):
		t.Fatal("the run never finished")
	}
	return nil
}

func TestRunnerClaude(t *testing.T) {
	s := newSetup(t, cli.Claude, `mkdir -p outbox && printf 'chart' > outbox/chart.png
echo '{"type":"result","is_error":false,"result":"Here is the chart.","session_id":"sess-42"}'`)
	run := sampleRun()
	fin := s.runOne(t, run)
	if fin["status"] != "done" || fin["reply_message_id"] != "m-reply" {
		t.Fatalf("finish %v", fin)
	}
	posts := s.f.posts()
	if len(posts) != 1 {
		t.Fatalf("posts %v", posts)
	}
	p := posts[0]
	if p.Path != "/api/v1/rooms/studio/messages" || p.Body["body"] != "Here is the chart." || p.Body["thread_id"] != "m-root" {
		t.Errorf("post %+v", p)
	}
	if ids, _ := p.Body["attachments"].([]any); len(ids) != 1 || ids[0] != "as-chart.png" {
		t.Errorf("attachments %v", p.Body["attachments"])
	}
	work := filepath.Join(s.dir, "elliot", "studio")
	if _, err := os.Stat(filepath.Join(work, "outbox", "sent", "chart.png")); err != nil {
		t.Errorf("not moved to sent: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "outbox", "chart.png")); err == nil {
		t.Error("still in the outbox")
	}
	args, _ := os.ReadFile(s.argsF)
	if !strings.Contains(string(args), "--append-system-prompt") || strings.Contains(string(args), run.Token) {
		t.Errorf("args:\n%s", args)
	}
	env, _ := os.ReadFile(s.argsF + ".env")
	if !strings.Contains(string(env), "AGORA_RUN_TOKEN=kolo_live_") || strings.Contains(string(env), run.Token) || strings.Contains(string(env), "ShouldNotLeak") {
		t.Errorf("env:\n%s", env)
	}
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	if ss, ok := st.Get("ag1", "r1", cli.Claude); !ok || ss.SessionID != "sess-42" || ss.LastSeq != 12 {
		t.Errorf("state %+v", st.Sessions)
	}
	// Heartbeat reported the runtime. Only a heartbeat whose runtimes
	// changed carries them (0118); later ones send just the hash.
	var hb map[string]any
	for _, r := range s.f.requests() {
		if r.Path == "/api/v1/runner/heartbeat" && r.Body["runtimes"] != nil {
			hb = r.Body
			break
		}
	}
	if rts, _ := hb["runtimes"].(map[string]any); rts == nil || rts["claude"] == nil || hb["name"] != "test" {
		t.Errorf("heartbeat %v", hb)
	}

	// The next run resumes the session.
	run2 := sampleRun()
	run2.ID = "run-2"
	s.runOne(t, run2)
	args, _ = os.ReadFile(s.argsF)
	if !strings.Contains(string(args), "--resume\nsess-42\n") {
		t.Errorf("not resumed:\n%s", args)
	}

	// A request from someone else (here: the owner instead of a teammate)
	// changes the rules in the prompt, so it starts a new session rather
	// than inheriting the earlier conversation.
	run3 := sampleRun()
	run3.ID = "run-3"
	run3.Trigger.Author = client.Author{ID: run3.Agent.Owner.ID, Handle: run3.Agent.Owner.Handle, Name: run3.Agent.Owner.Name}
	if run3.Agent.Owner.Handle == "" {
		t.Skip("sample run has no owner")
	}
	s.runOne(t, run3)
	args, _ = os.ReadFile(s.argsF)
	if strings.Contains(string(args), "--resume") {
		t.Errorf("resumed across a change of requester:\n%s", args)
	}
}

func TestRunnerNoReply(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"NO_REPLY","session_id":"s"}'`)
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "done" || fin["reply_message_id"] != nil {
		t.Errorf("finish %v", fin)
	}
	if p := s.f.posts(); len(p) != 0 {
		t.Errorf("posted %v", p)
	}
}

func TestRunnerFailure(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo "boom: disk full" >&2; exit 1`)
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "failed" || !strings.Contains(fmt.Sprint(fin["error"]), "disk full") {
		t.Errorf("finish %v", fin)
	}
	p := s.f.posts()
	if len(p) != 1 || !strings.HasPrefix(fmt.Sprint(p[0].Body["body"]), "⚠️ run failed: claude failed") {
		t.Errorf("posts %v", p)
	}
}

func TestRunnerCancelled(t *testing.T) {
	s := newSetup(t, cli.Claude, `sleep 30`)
	s.f.cancelRun = true
	s.f.mu.Lock()
	s.f.runs = append(s.f.runs, sampleRun())
	s.f.mu.Unlock()
	// The runner says when the run has stopped. The CLI's own files can't
	// tell: on a busy computer the run is cancelled before the CLI starts.
	stopped := make(chan struct{})
	var once sync.Once
	logf := s.r.Logf
	s.r.Logf = func(format string, args ...any) {
		logf(format, args...)
		if strings.HasSuffix(format, "(cancelled)") {
			once.Do(func() { close(stopped) })
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	select {
	case <-stopped:
	case <-time.After(20 * time.Second): // the CLI would run for 30
		t.Error("the CLI was not killed")
	}
	cancel()
	<-done
	if p := s.f.posts(); len(p) != 0 {
		t.Errorf("posted %v", p)
	}
	// A stopped run records its partial usage with status "cancelled" (0101),
	// and never finishes as done or failed.
	select {
	case fin := <-s.f.finished:
		if fin["status"] != "cancelled" {
			t.Errorf("finished a cancelled run as %v: %v", fin["status"], fin)
		}
	default:
	}
}

func TestRunnerTimeout(t *testing.T) {
	s := newSetup(t, cli.Claude, `sleep 30`)
	s.r.Timeout = 300 * time.Millisecond
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "failed" || !strings.Contains(fmt.Sprint(fin["error"]), "timed out") {
		t.Errorf("finish %v", fin)
	}
}

func TestRunnerCodexImages(t *testing.T) {
	s := newSetup(t, cli.Codex, `img="$CODEX_HOME/generated_images/th-1"
mkdir -p "$img" && printf 'PNG' > "$img/cat.png"
while [ $# -gt 0 ]; do if [ "$1" = -o ]; then printf 'Drew a cat.' > "$2"; fi; shift; done
echo '{"type":"thread.started","thread_id":"th-1"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"Drew a cat."}}'`)
	run := sampleRun()
	run.Agent.Runtime = cli.Codex
	run.ThreadID = nil
	os.MkdirAll(filepath.Join(s.home, ".codex", "generated_images"), 0o700)
	fin := s.runOne(t, run)
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	p := s.f.posts()
	if len(p) != 1 || p[0].Body["body"] != "Drew a cat." || p[0].Body["thread_id"] != nil {
		t.Fatalf("posts %v", p)
	}
	if ids, _ := p[0].Body["attachments"].([]any); len(ids) != 1 || ids[0] != "as-cat.png" {
		t.Errorf("attachments %v", p[0].Body["attachments"])
	}
	// Generated images stay where Codex put them.
	if _, err := os.Stat(filepath.Join(s.home, ".codex", "generated_images", "th-1", "cat.png")); err != nil {
		t.Error(err)
	}
}

func TestRunnerResumeFallback(t *testing.T) {
	s := newSetup(t, cli.Claude, `case "$*" in *--resume*) echo "No conversation found" >&2; exit 1;; esac
echo '{"type":"result","is_error":false,"result":"fresh","session_id":"new"}'`)
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	st.Put("ag1", "r1", Session{Runtime: cli.Claude, SessionID: "gone", LastSeq: 5})
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	st, _ = LoadState(filepath.Join(s.dir, "state.json"))
	if ss, _ := st.Get("ag1", "r1", cli.Claude); ss.SessionID != "new" {
		t.Errorf("state %+v", st.Sessions)
	}
}

func TestRunnerUnauthorized(t *testing.T) {
	s := newSetup(t, cli.Claude, `true`)
	s.r.Client = client.New(s.f.URL, "agora_WrongKey000000000")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.r.Run(ctx); err == nil || !strings.Contains(err.Error(), "agents:run") {
		t.Errorf("Run: %v", err)
	}
}

func TestRunnerUsesItsOwnURLAndRidesOutRestarts(t *testing.T) {
	s := newSetup(t, cli.Claude, `while [ $# -gt 0 ]; do if [ "$1" = --mcp-config ]; then cp "$2" "$(dirname "$0")/mcp.json"; fi; shift; done
echo '{"type":"result","is_error":false,"result":"Back.","session_id":"s"}'`)
	s.r.Version = "kolo test"
	// The server names itself differently (its BASE_URL); the runner keeps
	// to the URL it was configured with, for MCP too.
	run := sampleRun()
	run.APIURL = "https://agora.example"
	s.f.unavailable = map[string]int{"post": 2, "finish": 1}
	fin := s.runOne(t, run)
	if fin["status"] != "done" || fin["reply_message_id"] != "m-reply" {
		t.Fatalf("finish %v", fin)
	}
	if p := s.f.posts(); len(p) != 3 { // two 503s, then one success
		t.Fatalf("posts %d", len(p))
	}
	finishes := 0
	for _, r := range s.f.requests() {
		if strings.HasSuffix(r.Path, "/finish") {
			finishes++
		}
	}
	if finishes != 2 { // one 503, then the real one
		t.Fatalf("finishes %d", finishes)
	}
	args, _ := os.ReadFile(s.argsF)
	mcp, _ := os.ReadFile(filepath.Join(s.bin, "mcp.json"))
	// kolo serves MCP to the CLI locally (0041) and calls the server it was
	// configured with.
	if strings.Contains(string(args), "agora.example") || strings.Contains(string(mcp), "agora.example") || !strings.Contains(string(mcp), `"url":"http://127.0.0.1:`) {
		t.Errorf("MCP URL not the local one:\n%s\n%s", args, mcp)
	}
	me := false
	for _, r := range s.f.requests() {
		me = me || r.Path == "/api/v1/me" && r.Auth == "Bearer "+run.Token
	}
	if !me {
		t.Error("the local MCP server did not ask the configured server for the run token's scopes")
	}
	if strings.Contains(string(args), run.Token) {
		t.Error("the token is on the command line")
	}
	var hb map[string]any
	for _, r := range s.f.requests() {
		if r.Path == "/api/v1/runner/heartbeat" {
			hb = r.Body
		}
	}
	if hb["version"] != "kolo test" {
		t.Errorf("heartbeat %v", hb)
	}
}

func TestTransient(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&client.Error{Status: 502}, true},
		{&client.Error{Status: 503}, true},
		{&client.Error{Status: 504}, true},
		{&client.Error{Status: 500}, false},
		{&client.Error{Status: 409}, false},
		{&net.OpError{Op: "dial", Err: errors.New("connection refused")}, true},
		{&net.OpError{Op: "read", Err: errors.New("reset")}, false},
		{nil, false},
	} {
		if got := transient(c.err); got != c.want {
			t.Errorf("transient(%v) = %v", c.err, got)
		}
	}
	for i := 0; i < 100; i++ {
		if d := jitter(10 * time.Second); d < 8*time.Second || d > 12*time.Second {
			t.Fatalf("jitter %s", d)
		}
	}
}

// An agent that already posted its answer with Agora's post tool is not
// posted a second time; its task announcements and other members' messages
// do not count.
func TestRunnerSkipsFinalTextAfterToolPost(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"I posted the summary above.","session_id":"s"}'`)
	s.f.listed = []map[string]any{
		{"id": "m-other", "seq": 11, "author": map[string]any{"id": "u-alex"}, "body": "thanks"},
		{"id": "m-task", "seq": 12, "author": map[string]any{"id": "ag1"}, "body": "Task", "task": map[string]any{"id": "t1"}},
		{"id": "m-mine", "seq": 13, "author": map[string]any{"id": "ag1"}, "body": "Summary: …"},
	}
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "done" || fin["reply_message_id"] != "m-mine" {
		t.Fatalf("finish %v", fin)
	}
	if posts := s.f.posts(); len(posts) != 0 {
		t.Fatalf("posted again: %v", posts)
	}
}

// Only a task announcement by the agent: the final text is still posted.
func TestRunnerPostsWhenOnlyTaskAnnounced(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"Made a task for it.","session_id":"s"}'`)
	s.f.listed = []map[string]any{
		{"id": "m-task", "seq": 12, "author": map[string]any{"id": "ag1"}, "body": "Task", "task": map[string]any{"id": "t1"}},
	}
	fin := s.runOne(t, sampleRun())
	if fin["reply_message_id"] != "m-reply" || len(s.f.posts()) != 1 {
		t.Fatalf("finish %v posts %v", fin, s.f.posts())
	}
}

// The runner notes a newer kolo once while it stays available, and again
// after it was current in between.
func TestWatchUpdates(t *testing.T) {
	answers := []bool{true, true, false, true}
	var mu sync.Mutex
	var logs []string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	i := 0
	r := &Runner{
		Client:      client.New("https://agora.example", "k"),
		UpdateEvery: time.Millisecond,
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
		UpdateAvailable: func(context.Context) (bool, error) {
			if i == len(answers) {
				cancel()
				return false, context.Canceled
			}
			i++
			return answers[i-1], nil
		},
	}
	r.watchUpdates(ctx)
	if len(logs) != 2 || !strings.Contains(logs[0], "kolo update") {
		t.Errorf("logs %q", logs)
	}
}

func TestRunnerMirrorsTasks(t *testing.T) {
	s := newSetup(t, cli.Claude, `cat tasks/core/1a2b3c4d.md > "$HOME/seen.md"
echo '{"type":"result","is_error":false,"result":"Read it.","session_id":"sess-7"}'`)
	s.f.tasks = []map[string]any{{"id": "1a2b3c4d-0000-4000-8000-000000000001", "team_id": "9f9f9f9f-0000-4000-8000-000000000009", "team": "core",
		"room": "studio", "title": "Ship the chart", "body": "Use the new colours.", "status": "open", "created_by": "dana",
		"created_at": "2026-11-20T10:00:00Z", "updated_at": "2026-11-20T10:00:00Z"}}
	work := filepath.Join(s.dir, "elliot", "studio")
	// A file of a task that is gone is removed at the start of the run.
	os.MkdirAll(filepath.Join(work, "tasks", "core"), 0o700)
	stale := taskfiles.Render(taskfiles.Task{ID: "dead0000-0000-4000-8000-000000000000", Team: "core", Title: "Old"})
	os.WriteFile(filepath.Join(work, "tasks", "core", "dead0000.md"), stale, 0o644)

	if fin := s.runOne(t, sampleRun()); fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	seen, err := os.ReadFile(filepath.Join(s.home, "seen.md"))
	if err != nil || !strings.Contains(string(seen), "# 1a2b3c4d — Ship the chart") || !strings.Contains(string(seen), "Use the new colours.") {
		t.Fatalf("the CLI did not see the task file (%v):\n%s", err, seen)
	}
	if _, err := os.Stat(filepath.Join(work, "tasks", "core", "dead0000.md")); !os.IsNotExist(err) {
		t.Errorf("stale task file kept: %v", err)
	}
	// Read with the run token, for the run's room, at the start and the end.
	s.f.mu.Lock()
	qs := append([]string{}, s.f.taskQueries...)
	s.f.mu.Unlock()
	if len(qs) != 2 || qs[0] != "room=studio" {
		t.Errorf("task queries %v", qs)
	}
	for _, r := range s.f.requests() {
		if r.Path == "/api/v1/tasks" && r.Auth != "Bearer agora_RunToken0123456789" {
			t.Errorf("tasks read with %q", r.Auth)
		}
	}
	args, _ := os.ReadFile(s.argsF)
	real, _ := filepath.EvalSymlinks(work)
	if !strings.Contains(string(args), "tasks are copied into "+filepath.Join(real, "tasks", "core")+",") {
		t.Errorf("the prompt does not point at the task files:\n%s", args)
	}
}

func TestRunnerSessionLimits(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-1"}'`)
	s.r.SessionTurns = 2
	s.runOne(t, sampleRun())
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	ss, _ := st.Get("ag1", "r1", cli.Claude)
	if ss.Turns != 1 || ss.Chars == 0 || len(ss.Seen) != 3 {
		t.Fatalf("after one turn %+v", ss)
	}
	run2 := sampleRun()
	run2.ID = "run-2"
	s.runOne(t, run2)
	args, _ := os.ReadFile(s.argsF)
	if !strings.Contains(string(args), "--resume\nsess-1\n") {
		t.Errorf("second turn not resumed:\n%s", args)
	}
	st, _ = LoadState(filepath.Join(s.dir, "state.json"))
	if ss, _ = st.Get("ag1", "r1", cli.Claude); ss.Turns != 2 {
		t.Fatalf("after two turns %+v", ss)
	}
	// The third run starts fresh, with the whole context again.
	run3 := sampleRun()
	run3.ID = "run-3"
	s.runOne(t, run3)
	args, _ = os.ReadFile(s.argsF)
	if strings.Contains(string(args), "--resume") || !strings.Contains(string(args), "Here is the log") {
		t.Errorf("third turn should start a fresh session with the context:\n%s", args)
	}
	st, _ = LoadState(filepath.Join(s.dir, "state.json"))
	if ss, _ = st.Get("ag1", "r1", cli.Claude); ss.Turns != 1 {
		t.Errorf("fresh session %+v", ss)
	}
	// A size limit does the same.
	s.r.SessionTurns, s.r.SessionChars = 0, 10
	run4 := sampleRun()
	run4.ID = "run-4"
	s.runOne(t, run4)
	args, _ = os.ReadFile(s.argsF)
	if strings.Contains(string(args), "--resume") {
		t.Errorf("size limit ignored:\n%s", args)
	}
}

// Task runs keep a CLI session per agent and task (0043): a second task in
// the same room starts a new session, a follow-up in the first task's
// thread resumes the first task's, and a run that is not a task's keeps
// the room's session (including one saved before task sessions existed).
func TestRunnerSessionPerTask(t *testing.T) {
	s := newSetup(t, cli.Claude, `n=$(cat "$(dirname "$0")/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$(dirname "$0")/n"
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-'$n'"}'`)
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	// A room session saved by an older runner.
	if err := st.Put("ag1", "r1", Session{Runtime: cli.Claude, SessionID: "room-old", LastSeq: 5, Fingerprint: sessionFingerprint(sampleRun())}); err != nil {
		t.Fatal(err)
	}
	task := func(id, runID string) *Run {
		r := sampleRun()
		r.ID, r.TaskID = runID, id
		r.Task = &TaskInfo{ID: id, Title: "Task " + id, Status: "open"}
		return r
	}
	resumed := func() string {
		t.Helper()
		args, _ := os.ReadFile(s.argsF)
		if _, after, ok := strings.Cut(string(args), "--resume\n"); ok {
			id, _, _ := strings.Cut(after, "\n")
			return id
		}
		return ""
	}

	s.runOne(t, task("task-a", "run-1"))
	if got := resumed(); got != "" {
		t.Fatalf("first task resumed %q (the room's session?)", got)
	}
	s.runOne(t, task("task-b", "run-2"))
	if got := resumed(); got != "" {
		t.Fatalf("second task in the same room resumed %q", got)
	}
	s.runOne(t, task("task-a", "run-3"))
	if got := resumed(); got != "sess-1" {
		t.Fatalf("follow-up in the first task's thread resumed %q, want sess-1", got)
	}
	plain := sampleRun()
	plain.ID = "run-4"
	s.runOne(t, plain)
	if got := resumed(); got != "room-old" {
		t.Fatalf("non-task run resumed %q, want the room's session", got)
	}
	st, _ = LoadState(filepath.Join(s.dir, "state.json"))
	a, _ := st.Get("ag1", "task:task-a", cli.Claude)
	b, _ := st.Get("ag1", "task:task-b", cli.Claude)
	room, _ := st.Get("ag1", "r1", cli.Claude)
	// (The fake CLI names a new session id on every call.)
	if a.SessionID != "sess-3" || a.Turns != 2 || b.SessionID != "sess-2" || b.Turns != 1 || room.SessionID != "sess-4" {
		t.Fatalf("sessions %+v", st.Sessions)
	}
}
