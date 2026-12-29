package runner

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Karyatid/cli"
)

// Coders work their queue in one session (0175); reviewers keep one
// session per room (0176).

// queueRun is a run of agent elliot on task id, as its coder (role
// RoleCoder), its reviewer (RoleReviewer) or a member asked in its thread
// ("").
func queueRun(runID, taskID, role string) *Run {
	r := sampleRun()
	r.ID, r.TaskID, r.Reason = runID, taskID, "assignment"
	me, other := "elliot", "dennis"
	r.Task = &TaskInfo{ID: taskID, Title: "Task " + taskID, Status: "open", Team: "core"}
	switch role {
	case RoleCoder:
		r.Task.Assignee = &me
	case RoleReviewer:
		r.Reason = "status"
		r.Task.Status, r.Task.Assignee, r.Task.Reviewer = "needs_review", &other, &me
	default:
		r.Reason = "mention"
		r.Task.Assignee = &other
	}
	return r
}

func TestQueueRole(t *testing.T) {
	claimedBy := "elliot/run-7"
	for _, c := range []struct {
		name string
		run  *Run
		role string
		key  string
	}{
		{"assignee", queueRun("r", "ta", RoleCoder), RoleCoder, "queue:r1"},
		{"reviewer", queueRun("r", "ta", RoleReviewer), RoleReviewer, "review:r1"},
		{"asked in the thread", queueRun("r", "ta", ""), "", "task:ta"},
		{"claimant through its run token", func() *Run {
			r := queueRun("r", "ta", "")
			r.Task.ClaimedBy = &claimedBy
			return r
		}(), RoleCoder, "queue:r1"},
		{"the reviewer once approved: its coder's again", func() *Run {
			r := queueRun("r", "ta", RoleReviewer)
			r.Task.Status = "approved"
			return r
		}(), "", "task:ta"},
		{"pipeline coder", func() *Run {
			r := queueRun("r", "ta", RoleCoder)
			r.Pipeline = &RunPipeline{Role: "coder"}
			return r
		}(), "", "task:ta"},
		{"the lead's queue wake", func() *Run {
			r := queueRun("r", "ta", RoleCoder)
			r.Reason = "queue"
			return r
		}(), "", "task:ta"},
		{"no task", sampleRun(), "", "r1"},
	} {
		if got := c.run.queueRole(); got != c.role {
			t.Errorf("%s: role %q, want %q", c.name, got, c.role)
		}
		if got := c.run.sessionScope(); got != c.key {
			t.Errorf("%s: session %q, want %q", c.name, got, c.key)
		}
	}
}

// One session spans a coder's tasks in the room, and a reviewer's
// reviews; it compacts (--autocompact) instead of starting over at the
// size limits. Other task runs keep a session per task, and the room's
// conversation its own session.
func TestRunnerQueueSession(t *testing.T) {
	s := newSetup(t, cli.Claude, `n=$(cat "$(dirname "$0")/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$(dirname "$0")/n"
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-'$n'"}'`)
	// Size limits a queue session ignores: chars after the first run.
	s.r.SessionTurns, s.r.SessionChars, s.r.SessionContext = 20, 10, 150000
	args := func() string {
		b, _ := os.ReadFile(s.argsF)
		return string(b)
	}
	resumed := func() string {
		if _, after, ok := strings.Cut(args(), "--resume\n"); ok {
			id, _, _ := strings.Cut(after, "\n")
			return id
		}
		return ""
	}
	s.runOne(t, queueRun("run-1", "task-a", RoleCoder))
	if resumed() != "" || !strings.Contains(args(), "--autocompact\n150000\n") {
		t.Fatalf("coder's first task: resumed %q, args %q", resumed(), args())
	}
	s.runOne(t, queueRun("run-2", "task-b", RoleCoder))
	if got := resumed(); got != "sess-1" {
		t.Fatalf("the coder's next task resumed %q, want its queue session sess-1", got)
	}
	s.runOne(t, queueRun("run-3", "task-c", RoleReviewer))
	if got := resumed(); got != "" {
		t.Fatalf("the agent's first review resumed %q (its coder session?)", got)
	}
	s.runOne(t, queueRun("run-4", "task-d", RoleReviewer))
	if got := resumed(); got != "sess-3" || !strings.Contains(args(), "--autocompact") {
		t.Fatalf("the second review resumed %q, want its review session sess-3", got)
	}
	s.runOne(t, queueRun("run-5", "task-e", ""))
	if got := resumed(); got != "" || strings.Contains(args(), "--autocompact") {
		t.Fatalf("a run asked in another task's thread resumed %q (args %q)", got, args())
	}
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	q, _ := st.Get("ag1", "queue:r1", cli.Claude)
	rv, _ := st.Get("ag1", "review:r1", cli.Claude)
	if q.SessionID != "sess-2" || q.Turns != 2 || q.Task != "task-b" || rv.Turns != 2 || rv.Task != "task-d" {
		t.Fatalf("sessions %+v", st.Sessions)
	}
	// Five times the turn limit, then a fresh one.
	q.Turns = 20*CompactTurns - 1
	st.Put("ag1", "queue:r1", q)
	s.runOne(t, queueRun("run-6", "task-f", RoleCoder))
	if got := resumed(); got != q.SessionID {
		t.Fatalf("under five times the turn limit resumed %q", got)
	}
	s.runOne(t, queueRun("run-7", "task-g", RoleCoder))
	if got := resumed(); got != "" {
		t.Fatalf("at five times the turn limit resumed %q", got)
	}
}

// A queue session that holds third-party content (0166) is resumed,
// narrowed, for the same task, and not carried into another task.
func TestRunnerQueueUntrustedNewTask(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-x"}'`)
	put := func() {
		st, _ := LoadState(filepath.Join(s.dir, "state.json"))
		r := queueRun("x", "task-a", RoleCoder)
		st.Put("ag1", "queue:r1", Session{Runtime: cli.Claude, SessionID: "sess-u", Fingerprint: sessionFingerprint(r), Untrusted: true, Task: "task-a", Turns: 1})
	}
	saved := func() Session {
		st, _ := LoadState(filepath.Join(s.dir, "state.json"))
		ss, _ := st.Get("ag1", "queue:r1", cli.Claude)
		return ss
	}
	// (The runner decodes its own copy of the run from the claim, so the
	// session it saves tells whether the run was narrowed.)
	put()
	fin := s.runOne(t, queueRun("run-1", "task-a", RoleCoder))
	if u, _ := fin["usage"].(map[string]any); u["fresh"] == true || !saved().Untrusted {
		t.Fatalf("same task: usage %v, session %+v", fin["usage"], saved())
	}
	put()
	fin = s.runOne(t, queueRun("run-2", "task-b", RoleCoder))
	if u, _ := fin["usage"].(map[string]any); u["fresh_reason"] != FreshUntrusted || saved().Untrusted || saved().Task != "task-b" {
		t.Fatalf("another task: usage %v, session %+v", fin["usage"], saved())
	}
}

// Compaction per runtime (0175): Claude Code --autocompact, Codex
// model_auto_compact_token_limit in the run's profile, OpenCode
// compaction.auto; nothing without it.
func TestCompactionFlags(t *testing.T) {
	dir := t.TempDir()
	for _, compact := range []int64{0, 120000, 50000, -1} {
		j := newJob(runtime.Job{ID: "run-1", OpenCodeVersion: "1.19.5", Access: AccessWorkspace, Outer: true, Home: dir, WorkDir: dir, StateDir: filepath.Join(dir, "state"), CodexEnvHome: filepath.Join(dir, "codex"),
			System: "s", Prompt: "u", MCPURL: "http://127.0.0.1:1/mcp", Compact: compact})
		inv, err := runtime.Build(cli.Claude, "/bin/cli", j)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.Index(inv.Args, "--autocompact")
		want := map[int64]string{120000: "120000", 50000: "100000", -1: "auto"}[compact]
		if (i >= 0) != (want != "") || (i >= 0 && inv.Args[i+1] != want) {
			t.Errorf("claude, compact %d: %q", compact, inv.Args)
		}
		inv, err = runtime.Build(cli.Codex, "/bin/cli", j)
		if err != nil {
			t.Fatal(err)
		}
		prof, _ := os.ReadFile(inv.Remove[0])
		has := strings.Contains(string(prof), "model_auto_compact_token_limit = ")
		if has != (compact > 0) || (compact == 120000 && !strings.Contains(string(prof), "model_auto_compact_token_limit = 120000\n")) {
			t.Errorf("codex, compact %d: profile\n%s", compact, prof)
		}
		inv, err = runtime.Build(cli.OpenCode, "/bin/cli", j)
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		for _, e := range inv.Env {
			if v, ok := strings.CutPrefix(e, "OPENCODE_CONFIG_CONTENT="); ok {
				json.Unmarshal([]byte(v), &cfg)
			}
		}
		c, _ := cfg["compaction"].(map[string]any)
		if (c != nil && c["auto"] == true) != (compact != 0) {
			t.Errorf("opencode, compact %d: config %v", compact, cfg)
		}
	}
}

// A coder's queue run is told a longer budget and gets a later backstop;
// the stall window is the same (0175).
func TestQueueBudgetAndTimeout(t *testing.T) {
	r := &Runner{}
	coder, reviewer := queueRun("r", "ta", RoleCoder), queueRun("r", "tb", RoleReviewer)
	if r.timeoutFor(coder) != DefaultQueueTimeout || r.timeoutFor(reviewer) != DefaultTimeout || r.timeoutFor(sampleRun()) != DefaultTimeout {
		t.Fatalf("timeouts %s %s", r.timeoutFor(coder), r.timeoutFor(reviewer))
	}
	r = &Runner{Timeout: 8 * time.Hour, QueueTimeout: 4 * time.Hour, QueueBudget: 90 * time.Minute}
	if r.timeoutFor(coder) != 8*time.Hour || r.LongestTimeout() != 8*time.Hour || r.queueBudget() != 90*time.Minute {
		t.Fatalf("timeout %s, longest %s, budget %s", r.timeoutFor(coder), r.LongestTimeout(), r.queueBudget())
	}
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	s.runOne(t, queueRun("run-1", "task-a", RoleCoder))
	var budget float64
	for _, q := range s.f.requests() {
		if strings.HasSuffix(q.Path, "/heartbeat") && strings.Contains(q.Path, "/runs/") {
			budget, _ = q.Body["budget_seconds"].(float64)
		}
	}
	args, _ := os.ReadFile(s.argsF)
	if !strings.Contains(string(args), "You have about 2 hours for this run, which works your queue of tasks (budget)") {
		t.Errorf("the coder's prompt does not give the queue budget")
	}
	if budget != 0 && budget != DefaultQueueBudget.Seconds() {
		t.Errorf("heartbeat budget %v", budget)
	}
}

// The coder's prompt says to go on with its queue: changes asked first,
// then the next ready task (list_tasks ready), claimed, in the same run;
// the reviewer's that its session spans its reviews; others neither.
func TestBuildPromptQueue(t *testing.T) {
	// Codex has no subagents: one task after another.
	cx := queueRun("r", "task-a", RoleCoder)
	cx.Agent.Runtime = cli.Codex
	p := BuildPrompt(cx, 0)
	for _, want := range []string{"## Your queue: one run and one session, task after task", "This run starts with this task, then works your queue",
		"list_tasks with room studio, assignee elliot, status open and ready true", "changes_requested comes first", "Claim it (claim_task)",
		"don't stop and don't wait for its review", "builds on top of that unreviewed commit", "wakes you again later, in this same session",
		"waits until that one is done"} {
		if !strings.Contains(p.User, want) {
			t.Errorf("Codex coder's prompt lacks %q", want)
		}
	}
	if strings.Contains(p.User, "in parallel where they allow") || strings.Contains(p.User, "Start with step 1") {
		t.Error("Codex coder's prompt has the parallel queue")
	}
	// Claude Code and OpenCode plan the queue and run independent ready
	// tasks as parallel subagents (0192).
	for rt, tool := range map[string]string{cli.Claude: "the Agent tool", cli.OpenCode: "the subagent tool"} {
		q := queueRun("r", "task-a", RoleCoder)
		q.Agent.Runtime = rt
		u := BuildPrompt(q, 0).User
		for _, want := range []string{"## Your queue: one run and one session, all your tasks, in parallel where they allow",
			"work out how to finish them all efficiently, and run some in parallel when that is possible",
			"Plan, before you claim or start anything, and again at every task boundary: list_tasks with room studio, assignee elliot, status open and ready true",
			"don't start on it alone; plan first", "this run starts with it and works your queue of tasks in this room",
			"list_tasks with room studio and assignee elliot gives the rest (waiting",
			"run in parallel as subagents with " + tool, fmt.Sprintf("at most %d at a time", MaxSubagents),
			"tasks that depend on each other run in order",
			"Claim each task (claim_task) when you start its subagent", "its own git worktree and branch",
			"not to call Agora's task tools", "report back in a few lines", "No file contents or diffs",
			"you, not the subagents, take its work in", "merge its branch into the integration branch one task at a time",
			"set that task's status, status note and next step", "start it in the same turn",
			"changes_requested: read the findings", "waits until that one is done",
			"no more such subagents at once than there are slots", "one assigned while this run works is in your next list_tasks"} {
			if !strings.Contains(u, want) {
				t.Errorf("%s coder's prompt lacks %q", rt, want)
			}
		}
		if strings.Contains(u, "task after task") {
			t.Errorf("%s coder's prompt still has the serial queue", rt)
		}
		// The request itself says to plan first (assignment, continue).
		if !strings.Contains(u, "Start with step 1 of \"Your queue\": list your tasks (list_tasks) before you claim this one") {
			t.Errorf("%s coder's assignment doesn't say to plan first", rt)
		}
		q.Reason = "continue"
		if u := BuildPrompt(q, 0).User; !strings.Contains(u, "Start with step 1 of \"Your queue\"") {
			t.Errorf("%s coder's continue doesn't say to plan first", rt)
		}
	}
	// At chat access there is no shell for worktrees: serial.
	ch := queueRun("r", "task-a", RoleCoder)
	ch.Agent.Access = AccessChat
	if u := BuildPrompt(ch, 0).User; strings.Contains(u, "in parallel where they allow") {
		t.Error("a chat-access coder got the parallel queue")
	}
	p = BuildPrompt(queueRun("r", "task-a", RoleCoder), 0)
	if strings.Contains(p.User, "This run is for this task only") {
		t.Error("coder's prompt still says the run is for one task only")
	}
	rv := BuildPrompt(queueRun("r", "task-a", RoleReviewer), 0)
	if !strings.Contains(rv.User, "kept across your reviews") || strings.Contains(rv.User, "## Your queue") {
		t.Errorf("reviewer's prompt:\n%s", rv.User)
	}
	other := BuildPrompt(queueRun("r", "task-a", ""), 0)
	if strings.Contains(other.User, "## Your queue") || strings.Contains(other.User, "across your reviews") {
		t.Errorf("another member's prompt has queue text")
	}
	// A coder's status wake checks the task's status first, then goes on.
	st := queueRun("r", "task-a", RoleCoder)
	st.Reason, st.Task.Status = "status", "changes_requested"
	if p := BuildPrompt(st, 0); !strings.Contains(p.User, "go on with your queue") {
		t.Errorf("coder's status wake lacks the queue:\n%s", p.User)
	}
}

// A run that finishes task A claims ready task B in the same run (0175):
// kolo's MCP sees the claim, the run's steps name B, and the queue session
// is saved as ending on B, resumed by the next task run.
func TestRunnerQueueClaimsNext(t *testing.T) {
	s := newSetup(t, cli.Claude, `cfg=""; prev=""
for a in "$@"; do [ "$prev" = --mcp-config ] && cfg="$a"; prev="$a"; done
url=$(sed -E 's/.*"url":"([^"]+)".*/\1/' "$cfg")
call() { curl -s -X POST "$url" -H "Authorization: Bearer $AGORA_RUN_TOKEN" -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"'$1'","arguments":'$2'}}' >> "$(dirname "$0")/calls.txt"; echo >> "$(dirname "$0")/calls.txt"; }
call update_task '{"task_id":"task-a","status":"needs_review","reviewer":"@dennis"}'
call list_tasks '{"room":"studio","assignee":"elliot","status":"open","ready":true}'
call claim_task '{"task_id":"task-b"}'
sleep 0.3
echo '{"type":"result","is_error":false,"result":"A and B are with their reviewer.","session_id":"sess-q"}'`)
	s.r.StepFlushEvery = 20 * time.Millisecond
	var mu sync.Mutex
	var seen []string
	s.f.extra = func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch {
		case r.Method == "PATCH" && r.URL.Path == "/api/v1/tasks/task-a":
			writeJSON(w, 200, map[string]any{"task": map[string]any{"id": "task-a", "status": "needs_review"}})
		case r.Method == "GET" && r.URL.Path == "/api/v1/tasks" && r.URL.Query().Get("ready") == "true":
			writeJSON(w, 200, map[string]any{"tasks": []any{map[string]any{"id": "task-b", "title": "Task B", "status": "open"}}})
		case r.Method == "POST" && r.URL.Path == "/api/v1/tasks/task-b/claim":
			writeJSON(w, 200, map[string]any{"task": map[string]any{"id": "task-b", "title": "Task B", "status": "claimed"}})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/steps"):
			mu.Lock()
			if b, err := json.Marshal(body); err == nil {
				seen = append(seen, "steps "+string(b))
			}
			mu.Unlock()
			writeJSON(w, 200, map[string]any{})
		default:
			return false
		}
		return true
	}
	run := queueRun("run-1", "task-a", RoleCoder)
	fin := s.runOne(t, run)
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	calls, _ := os.ReadFile(filepath.Join(s.bin, "calls.txt"))
	mu.Lock()
	all := strings.Join(seen, "\n")
	mu.Unlock()
	for _, want := range []string{"PATCH /api/v1/tasks/task-a", "GET /api/v1/tasks?", "ready=true", "POST /api/v1/tasks/task-b/claim"} {
		if !strings.Contains(all, want) {
			t.Errorf("Agora never saw %q:\n%s\ncalls:\n%s", want, all, calls)
		}
	}
	if !strings.Contains(all, "Next task of the queue: Task B (task-b)") {
		t.Errorf("no step names the next task:\n%s", all)
	}
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	if q, _ := st.Get("ag1", "queue:r1", cli.Claude); q.SessionID != "sess-q" || q.Task != "task-b" {
		t.Fatalf("queue session %+v", q)
	}
	// B's review comes back: its status wake resumes the queue session.
	next := queueRun("run-2", "task-b", RoleCoder)
	next.Reason, next.Task.Status = "status", "changes_requested"
	s.runOne(t, next)
	if args, _ := os.ReadFile(s.argsF); !strings.Contains(string(args), "--resume\nsess-q\n") {
		t.Fatal("B's review result did not resume the queue session")
	}
}
