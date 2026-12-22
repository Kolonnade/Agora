package runner

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// TestSmokeLeadWake runs a real Claude Code (haiku), built by kolo under
// the outer sandbox with the env scrubbed, as a team lead woken with the
// board (0177): two new unassigned tasks, #0002 building on #0001, and two
// coders. The wake must start a fresh session (a saved lead session is
// not resumed) and plan from the board: both tasks to one coder, in
// order. It costs a few cents, so it runs only with AGORA_RUNNER_SMOKE=1.
func TestSmokeLeadWake(t *testing.T) {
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
	os.MkdirAll(filepath.Join(proj, "issues"), 0o700)
	os.WriteFile(filepath.Join(proj, "AGENTS.md"), []byte("# Test project\n\nIssues are in issues/NNNN.md. Every change is reviewed by @dennis.\n"), 0o600)
	os.WriteFile(filepath.Join(proj, "issues", "0001.md"), []byte("# 0001 — Add alpha.txt\n\nCreate alpha.txt.\n"), 0o600)
	os.WriteFile(filepath.Join(proj, "issues", "0002.md"), []byte("# 0002 — Add a second line to alpha.txt\n\n## Relation\n\nBuilds on 0001 (same file).\n"), 0o600)

	f := newFake(t)
	q := &queueTasks{tasks: []map[string]any{
		{"id": "a1b2c3d4-0000-4000-8000-000000000001", "title": "#0001 Add alpha.txt", "status": "open", "room": "studio", "team": "core",
			"message_id": "m-task-1", "waits_on": []string{}, "issue": "0001", "body": "Create alpha.txt."},
		{"id": "b2c3d4e5-0000-4000-8000-000000000002", "title": "#0002 Second line in alpha.txt", "status": "open", "room": "studio", "team": "core",
			"message_id": "m-task-2", "waits_on": []string{}, "issue": "0002", "body": "Add a second line to alpha.txt."},
	}}
	f.extra = func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		if r.Method == "POST" && r.URL.Path == "/api/v1/tasks" {
			// A combined task (0163).
			q.mu.Lock()
			title, _ := body["title"].(string)
			a, _ := body["assignee"].(string)
			k := map[string]any{"id": fmt.Sprintf("c0c0c0c0-0000-4000-8000-%012d", len(q.tasks)), "title": title, "status": "open", "room": "studio", "team": "core",
				"message_id": fmt.Sprintf("m-task-%d", len(q.tasks)+1), "waits_on": []string{}, "body": body["body"]}
			if a = strings.TrimPrefix(a, "@"); a != "" {
				k["assignee"] = a
				q.events = append(q.events, "assign "+title+" "+a)
			}
			q.tasks = append(q.tasks, k)
			q.events = append(q.events, "create "+title)
			q.mu.Unlock()
			writeJSON(w, 201, map[string]any{"task": k})
			return true
		}
		return q.serve(w, r, body)
	}
	r := &Runner{
		Client: client.New(f.URL, runnerKey), Name: "smoke", Dir: filepath.Join(root, "runner"), Version: "test",
		Detector: d, Timeout: 10 * time.Minute, HeartbeatEvery: time.Hour, Outer: mech, Home: home, Workspace: ws,
		SessionTurns: DefaultSessionTurns, SessionChars: DefaultSessionChars, SessionContext: DefaultSessionContext,
		Logf: func(format string, a ...any) { t.Logf(format, a...) },
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))

	run := sampleRun()
	run.ID, run.Reason, run.ThreadID, run.Context = "smoke-lead-1", "queue", nil, nil
	run.Agent.Handle, run.Agent.Name, run.Agent.ID = "gideon", "Gideon", "ag-lead"
	run.Agent.Runtime, run.Agent.Model, run.Agent.Access = cli.Claude, "haiku", AccessWorkspace
	run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
	run.Agent.Instructions = "You are Gideon, the team's lead. Be brief."
	run.Room.ProjectPath = proj
	// A saved lead session from an earlier wake: it must not be resumed.
	r.state.Put(run.Agent.ID, run.sessionScope(), Session{Runtime: cli.Claude, SessionID: "00000000-0000-4000-8000-00000000dead", Fingerprint: sessionFingerprint(run), Turns: 7})
	board := "**What woke you:**\n" +
		"- New task \"#0001 Add alpha.txt\" (a1b2c3d4) arrived, unassigned.\n" +
		"- New task \"#0002 Second line in alpha.txt\" (b2c3d4e5) arrived, unassigned.\n\n" +
		"**The board** (the team's work as it is now; you start fresh each wake, so this is what you know of it):\n\n" +
		"Coders:\n- elliot: queue empty\n- james: queue empty\n\n**Free coders:** elliot, james.\n\n" +
		"Unfinished tasks: 2 (unassigned 2); done 0, cancelled 0.\n\nOpen, unassigned:\n" +
		"- **#0001 Add alpha.txt** (`a1b2c3d4`), issue 0001, unassigned\n" +
		"- **#0002 Second line in alpha.txt** (`b2c3d4e5`), issue 0002, unassigned\n\n" +
		"As the team's lead you plan once: give each coder its whole queue at once (update_task with the task's id, assignee, reviewers, and waits_on for the order). " +
		"Then end the run; answer exactly NO_REPLY if you only planned and assigned tasks."
	run.Trigger = client.Message{Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan", Name: "Brennan", Kind: "person"}, Body: board,
		Via: &client.Via{Label: "task status"}}

	start := time.Now()
	out, err := r.Execute(context.Background(), run)
	if err != nil {
		t.Fatalf("lead wake: %v", err)
	}
	t.Logf("lead wake (%s) answered:\n%s", time.Since(start).Round(time.Second), out.Text)
	q.mu.Lock()
	events := slices.Clone(q.events)
	q.mu.Unlock()
	t.Logf("task events: %q", events)
	if run.usage == nil || !run.usage.Fresh || run.usage.FreshReason != FreshLeadWake {
		t.Fatalf("the lead wake did not start fresh: usage %+v", run.usage)
	}
	t.Logf("usage: %d tokens (input %d, cache read %d, cache write %d, output %d), %d turns, fresh %v (%s)",
		run.usage.Tokens(), run.usage.InputTokens, run.usage.CacheReadTokens, run.usage.CacheWriteTokens, run.usage.OutputTokens,
		run.usage.Turns, run.usage.Fresh, run.usage.FreshReason)
	who := map[string]string{}
	for _, e := range events {
		if rest, ok := strings.CutPrefix(e, "assign "); ok {
			i := strings.LastIndex(rest, " ")
			who[rest[:i]] = rest[i+1:]
		}
	}
	// Planned: both related issues with one coder, as two tasks in order or
	// one combined task.
	a, b := who["#0001 Add alpha.txt"], who["#0002 Second line in alpha.txt"]
	combined := ""
	for title, c := range who {
		if strings.Contains(title, "#0001") && strings.Contains(title, "#0002") {
			combined = c
		}
	}
	if (a == "" || a != b) && combined == "" {
		t.Errorf("the lead didn't give the two related issues to one coder: %v", who)
	}
}
