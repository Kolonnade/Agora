package runner

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// queueTasks is a stateful two-task queue for the fake Agora (0175): just
// enough of list_tasks (room, assignee, status, ready), claim_task,
// update_task, get_thread and check_messages for a real coder to work it.
type queueTasks struct {
	mu     sync.Mutex
	tasks  []map[string]any // oldest first
	events []string         // "claim <title>", "<status> <title>", in order
}

func (q *queueTasks) find(id string) map[string]any {
	for _, k := range q.tasks {
		if k["id"] == id {
			return k
		}
	}
	return nil
}

// ready: every task k waits on is done or cancelled, or is the same
// coder's work under review (0176).
func (q *queueTasks) ready(k map[string]any) bool {
	ws, _ := k["waits_on"].([]string)
	for _, id := range ws {
		w := q.find(id)
		if w == nil {
			return false
		}
		switch w["status"] {
		case "done", "cancelled":
		case "needs_review", "in_review", "approved":
			if k["status"] == "approved" || w["assignee"] != k["assignee"] {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (q *queueTasks) serve(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == "GET" && p == "/api/v1/tasks":
		qs := r.URL.Query()
		out := []map[string]any{}
		for i := len(q.tasks) - 1; i >= 0; i-- { // newest first, as Agora lists them
			k := q.tasks[i]
			if s := qs.Get("status"); s != "" && k["status"] != s {
				continue
			}
			if a := strings.TrimPrefix(qs.Get("assignee"), "@"); a != "" && k["assignee"] != a {
				continue
			}
			if qs.Get("ready") == "true" && !q.ready(k) {
				continue
			}
			out = append(out, k)
		}
		writeJSON(w, 200, map[string]any{"tasks": out})
	case r.Method == "POST" && strings.HasPrefix(p, "/api/v1/tasks/") && strings.HasSuffix(p, "/claim"):
		k := q.find(strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/tasks/"), "/claim"))
		if k == nil {
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "no such task"}})
		} else if k["status"] != "open" {
			writeJSON(w, 409, map[string]any{"error": map[string]string{"code": "already_claimed", "message": "this task is not open"}, "task": k})
		} else {
			k["status"], k["claimed_by"] = "claimed", "elliot/run"
			q.events = append(q.events, "claim "+k["title"].(string))
			writeJSON(w, 200, map[string]any{"task": k})
		}
	case r.Method == "PATCH" && strings.HasPrefix(p, "/api/v1/tasks/"):
		k := q.find(strings.TrimPrefix(p, "/api/v1/tasks/"))
		if k == nil {
			writeJSON(w, 404, map[string]any{"error": map[string]string{"code": "not_found", "message": "no such task"}})
			return true
		}
		if st, _ := body["status"].(string); st != "" && st != k["status"] {
			if st == "needs_review" {
				rv, _ := body["reviewer"].(string)
				if rv = strings.TrimPrefix(rv, "@"); rv == "" && k["reviewer"] == nil {
					writeJSON(w, 400, map[string]any{"error": map[string]string{"code": "reviewer_required", "message": "name a reviewer: one of dennis"}})
					return true
				} else if rv != "" {
					k["reviewer"] = rv
				}
			}
			k["status"] = st
			q.events = append(q.events, st+" "+k["title"].(string))
		}
		if n, ok := body["status_note"].(string); ok {
			k["status_note"] = n
		}
		if a, ok := body["assignee"].(string); ok {
			k["assignee"] = strings.TrimPrefix(a, "@")
			q.events = append(q.events, "assign "+k["title"].(string)+" "+k["assignee"].(string))
		}
		if ws, ok := body["waits_on"].([]any); ok && len(ws) > 0 {
			var ids []string
			for _, x := range ws {
				ref, _ := x.(string)
				for _, o := range q.tasks {
					if id := o["id"].(string); strings.HasPrefix(id, ref) || strings.HasPrefix(o["title"].(string), ref) {
						ids = append(ids, id)
					}
				}
			}
			k["waits_on"] = ids
			q.events = append(q.events, "waits "+k["title"].(string))
		}
		writeJSON(w, 200, map[string]any{"task": k})
	case r.Method == "GET" && strings.HasPrefix(p, "/api/v1/messages/") && strings.HasSuffix(p, "/thread"):
		id := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/messages/"), "/thread")
		root := map[string]any{"id": id, "body": "Task announcement", "author": map[string]any{"handle": "brennan"}}
		for _, k := range q.tasks {
			if k["message_id"] == id {
				root["body"] = "**Task:** " + k["title"].(string) + "\n\n" + k["body"].(string)
			}
		}
		writeJSON(w, 200, map[string]any{"root": root, "replies": []any{}})
	case r.Method == "GET" && p == "/api/v1/inbox":
		writeJSON(w, 200, map[string]any{"items": []any{}})
	default:
		return false
	}
	return true
}

// TestSmokeQueue runs a real Claude Code (haiku), built by kolo under the
// outer sandbox with the env scrubbed, as a coder with a two-task queue
// against the fake Agora (0175, 0176): task 2 waits on task 1. In one run
// and one session it must claim and finish task 1, set it needs_review
// with the reviewer, then claim and finish task 2 (ready because task 1 is
// its own work under review) without waiting for the review. A second run,
// the review asking for changes on task 1, must resume the same session.
// It costs a few cents, so it runs only with AGORA_RUNNER_SMOKE=1.
func TestSmokeQueue(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	d := &detect.Detector{}
	if d.Bin(cli.Claude) == "" {
		t.Skip("claude not installed")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	root, err := os.MkdirTemp(home, ".agora-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	ws := filepath.Join(root, "ws")
	proj := filepath.Join(ws, "proj")
	os.MkdirAll(proj, 0o700)
	os.WriteFile(filepath.Join(proj, "AGENTS.md"), []byte("# Test project\n\nEach task names a file to create. Create it, then commit it on the current branch with the task's title as the message. No tests, no review steps of your own: the task's reviewer is @dennis.\n"), 0o600)
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = proj
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Elliot")
	git("config", "user.email", "elliot@example.com")
	git("add", ".")
	git("commit", "-q", "-m", "Start")

	f := newFake(t)
	me, reviewers := "elliot", []string{"dennis"}
	q := &queueTasks{tasks: []map[string]any{
		{"id": "a1b2c3d4-0000-4000-8000-000000000001", "title": "#0001 Add alpha.txt", "status": "open", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": "m-task-1", "waits_on": []string{},
			"body": "Issues, in order:\n1. #0001 — Add alpha.txt\n\nCreate alpha.txt containing the line: alpha. Its reviewer may ask for a small follow-up in the same file."},
		{"id": "b2c3d4e5-0000-4000-8000-000000000002", "title": "#0002 Add beta.txt", "status": "open", "assignee": me, "reviewers": reviewers,
			"room": "studio", "team": "core", "message_id": "m-task-2", "waits_on": []string{"a1b2c3d4-0000-4000-8000-000000000001"},
			"body": "Issues, in order:\n1. #0002 — Add beta.txt\n\nCreate beta.txt containing the single line: beta"},
	}}
	f.extra = q.serve
	var mu sync.Mutex
	var logs []string
	r := &Runner{
		Client: client.New(f.URL, runnerKey), Name: "smoke", Dir: filepath.Join(root, "runner"), Version: "test",
		Detector: d, Timeout: 10 * time.Minute, HeartbeatEvery: time.Hour, Outer: mech, Home: home, Workspace: ws,
		SessionTurns: DefaultSessionTurns, SessionChars: DefaultSessionChars, SessionContext: DefaultSessionContext,
		Logf: func(format string, a ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, a...))
			mu.Unlock()
			t.Logf(format, a...)
		},
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))

	task := func(i int) *TaskInfo {
		q.mu.Lock()
		defer q.mu.Unlock()
		k := q.tasks[i]
		ti := &TaskInfo{ID: k["id"].(string), Title: k["title"].(string), Body: k["body"].(string), Status: k["status"].(string), Team: "core",
			Room: "studio", MessageID: k["message_id"].(string), Assignee: &me, Reviewers: reviewers, WaitsOn: k["waits_on"].([]string)}
		if rv, ok := k["reviewer"].(string); ok {
			ti.Reviewer = &rv
		}
		return ti
	}
	mk := func(id, reason string, ti *TaskInfo, body string) *Run {
		run := sampleRun()
		run.ID, run.Reason = id, reason
		run.Agent.Runtime, run.Agent.Model, run.Agent.Access = cli.Claude, "haiku", AccessWorkspace
		run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
		run.Agent.Instructions = "You are Elliot, a coder. Be brief."
		run.Room.ProjectPath = proj
		run.TaskID, run.Task = ti.ID, ti
		thread := ti.MessageID
		run.ThreadID = &thread
		run.Context = nil
		run.Trigger = client.Message{ID: "", Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan"}, Body: body,
			Via: &client.Via{Label: "task status"}}
		return run
	}

	start := time.Now()
	run1 := mk("smoke-queue-1", "assignment", task(0), "**Task:** "+task(0).Title)
	out, err := r.Execute(context.Background(), run1)
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	t.Logf("run 1 (%s) answered:\n%s", time.Since(start).Round(time.Second), out.Text)
	q.mu.Lock()
	events := slices.Clone(q.events)
	q.mu.Unlock()
	t.Logf("task events in run 1: %q", events)
	want := []string{"claim #0001 Add alpha.txt", "needs_review #0001 Add alpha.txt", "claim #0002 Add beta.txt", "needs_review #0002 Add beta.txt"}
	if !slices.Equal(events, want) {
		t.Errorf("run 1's task events %q, want %q", events, want)
	}
	if q.find(q.tasks[0]["id"].(string))["reviewer"] != "dennis" {
		t.Errorf("task 1 went to review without the reviewer: %v", q.tasks[0])
	}
	for name, body := range map[string]string{"alpha.txt": "alpha", "beta.txt": "beta"} {
		if b, err := os.ReadFile(filepath.Join(proj, name)); err != nil || strings.TrimSpace(string(b)) != body {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
	t.Logf("git log:\n%s", git("log", "--oneline", "--all"))
	if run1.currentTask() != q.tasks[1]["id"] {
		t.Errorf("kolo did not see the run go on to task 2 (current %q)", run1.currentTask())
	}
	sess1, ok := r.state.Get(run1.Agent.ID, "queue:r1", cli.Claude)
	if !ok || sess1.SessionID == "" || sess1.Task != q.tasks[1]["id"] {
		t.Fatalf("queue session after run 1: %+v", sess1)
	}
	if run1.usage != nil {
		t.Logf("run 1 usage: %d tokens (input %d, cache read %d, cache write %d, output %d), %d turns, %d tool calls, context %d",
			run1.usage.Tokens(), run1.usage.InputTokens, run1.usage.CacheReadTokens, run1.usage.CacheWriteTokens, run1.usage.OutputTokens,
			run1.usage.Turns, run1.usage.ToolCalls, run1.usage.Context)
	}

	// The review asks for changes on task 1: the status wake resumes the
	// queue session.
	q.mu.Lock()
	q.tasks[0]["status"] = "changes_requested"
	q.events = nil
	q.mu.Unlock()
	run2 := mk("smoke-queue-2", "status", task(0), "**Status → changes_requested** (was in_review). Status note: @dennis: alpha.txt needs a second line, checked\n\n"+
		"Make the change, verify it, and set needs_review again (the same reviewer is kept). Then go on with your next ready task, if you have one.")
	start = time.Now()
	out, err = r.Execute(context.Background(), run2)
	if err != nil {
		t.Fatalf("run 2: %v", err)
	}
	t.Logf("run 2 (%s) answered:\n%s", time.Since(start).Round(time.Second), out.Text)
	q.mu.Lock()
	events = slices.Clone(q.events)
	q.mu.Unlock()
	t.Logf("task events in run 2: %q", events)
	sess2, _ := r.state.Get(run2.Agent.ID, "queue:r1", cli.Claude)
	if run2.usage == nil || run2.usage.Fresh || sess2.SessionID != sess1.SessionID || sess2.Turns != 2 {
		t.Errorf("run 2 did not resume the queue session %s: session %+v, usage %+v", sess1.SessionID, sess2, run2.usage)
	}
	if !slices.Contains(events, "needs_review #0001 Add alpha.txt") {
		t.Errorf("run 2 did not send task 1 back to review: %q", events)
	}
	if b, _ := os.ReadFile(filepath.Join(proj, "alpha.txt")); strings.TrimSpace(string(b)) != "alpha\nchecked" {
		t.Errorf("alpha.txt after the fix: %q", b)
	}
	if run2.usage != nil {
		t.Logf("run 2 usage: %d tokens (input %d, cache read %d, cache write %d, output %d), %d turns, %d tool calls",
			run2.usage.Tokens(), run2.usage.InputTokens, run2.usage.CacheReadTokens, run2.usage.CacheWriteTokens, run2.usage.OutputTokens,
			run2.usage.Turns, run2.usage.ToolCalls)
	}
	mu.Lock()
	all := strings.Join(logs, "\n")
	mu.Unlock()
	if strings.Contains(all, "starting a new one") || strings.Contains(all, "starting a fresh one") {
		t.Errorf("a run started a new session:\n%s", all)
	}
}
