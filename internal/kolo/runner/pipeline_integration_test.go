package runner

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/detect"
)

// gitT runs git in dir for a test.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Owner", "GIT_AUTHOR_EMAIL=owner@example.com", "GIT_COMMITTER_NAME=Owner",
		"GIT_COMMITTER_EMAIL=owner@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// pipelineRepo makes the owner's checkout of github.com/acme/demo in ws:
// a verify script that fails when value.txt says "bad", an approved
// .agora/config.json, and issue 0001.
func pipelineRepo(t *testing.T, ws, approvals string) string {
	t.Helper()
	repo := filepath.Join(ws, "demo")
	os.MkdirAll(filepath.Join(repo, "scripts"), 0o755)
	os.MkdirAll(filepath.Join(repo, ".agora"), 0o755)
	os.MkdirAll(filepath.Join(repo, "issues"), 0o755)
	files := map[string]string{
		"value.txt":          "ok\n",
		"shared.txt":         "base\n",
		"scripts/verify.sh":  "#!/bin/sh\nset -e\nif grep -q bad value.txt; then echo 'FAIL: value.txt says bad'; exit 1; fi\necho 'verify: ok'\n",
		".agora/config.json": `{"scripts": {"verify": {"run": "scripts/verify.sh", "timeout": "30s"}}}`,
		"issues/0001.md":     "# 0001 — The value is wrong\n\n| | |\n|---|---|\n| **Status** | open |\n| **First seen** | 2026-11-20 |\n\n## Description\n\nFix value.txt.\n",
	}
	for p, b := range files {
		if err := os.WriteFile(filepath.Join(repo, p), []byte(b), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitT(t, repo, "init", "-q", "-b", "main")
	gitT(t, repo, "remote", "add", "origin", "https://github.com/acme/demo.git")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "Initial")
	real, _ := filepath.EvalSymlinks(repo)
	snap, err := ReadRepo(real)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := LoadApprovals(approvals)
	a.Approve(snap)
	if err := SaveApprovals(approvals, a); err != nil {
		t.Fatal(err)
	}
	return real
}

// act is what an agent does in one run: shell runs in the CLI (in its
// working directory), then calls with the run's token.
type act struct {
	shell string
	do    func(t *testing.T, tok *tu.Client, task string)
}

// reviewBuild is the build under review, as a reviewer names it.
func reviewBuild(t *testing.T, tok *tu.Client, task string) string {
	t.Helper()
	var out struct {
		Task struct {
			Build string `json:"review_build"`
		} `json:"task"`
	}
	tok.Do("GET", "/api/v1/tasks/"+task, nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Task.Build
}

func setStatus(status string, extra ...string) func(t *testing.T, tok *tu.Client, task string) {
	return func(t *testing.T, tok *tu.Client, task string) {
		t.Helper()
		body := map[string]any{"status": status}
		if len(extra) > 0 {
			body["note"] = extra[0]
		}
		if status == "approved" {
			body["build"] = reviewBuild(t, tok, task)
		}
		tok.Do("PATCH", "/api/v1/tasks/"+task, body).Expect(t, http.StatusOK)
	}
}

// The pipeline end to end, against a real Agora and real git, with a fake
// Claude Code (0018): two coders work two tasks in parallel, each in its
// own worktree; a failed build goes back to its coder; a review asks for
// changes; both are approved and merged into main one at a time, the
// second after a merge conflict its coder resolves; the issue is marked
// resolved in the merge, and the worktrees and branches are removed.
func TestPipelineEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "quinn", "vera"} {
		b.Do("POST", "/api/v1/agents", map[string]any{"handle": h, "name": strings.ToUpper(h[:1]) + h[1:], "runtime": "claude"}).Expect(t, http.StatusCreated)
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, core)
	e.LinkRepo(core.Slug, "github.com/acme/demo")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"pipeline": true,
		"duties": map[string]string{"elliot": "coder", "quinn": "coder", "vera": "reviewer"}}).Expect(t, http.StatusOK)
	_, rkey := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})

	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	home, ws, dir, ctrl := filepath.Join(tmp, "home"), filepath.Join(tmp, "ws"), filepath.Join(tmp, "runner"), filepath.Join(tmp, "ctrl")
	for _, d := range []string{home, ws, dir, ctrl} {
		os.MkdirAll(d, 0o700)
	}
	approvals := filepath.Join(home, ".config", "kolo", "broker-approvals.json")
	checkout := pipelineRepo(t, ws, approvals)
	// The fake CLI records where it ran and runs this run's step.
	fake := script(t, tmp, "claude", `if [ "$1" = --version ]; then echo 2.0.0; exit 0; fi
pwd > "$FAKE_CTRL/pwd"
if [ -f "$FAKE_CTRL/step.sh" ]; then . "$FAKE_CTRL/step.sh" > "$FAKE_CTRL/step.out" 2>&1 || { echo step failed >&2; cat "$FAKE_CTRL/step.out" >&2; exit 1; }; fi
echo '{"type":"result","is_error":false,"result":"Done.","session_id":"sess-1"}'`)
	r := &Runner{Client: client.New(e.URL, rkey), Name: "mac", Hostname: "mac", Dir: dir, Home: home, Workspace: ws, RepoPaths: map[string]string{"github.com/acme/demo": filepath.Join(ws, "demo")},
		Detector: &detect.Detector{Bins: map[string]string{cli.Claude: fake}, Only: []string{cli.Claude}, Home: home},
		Environ:  []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "FAKE_CTRL=" + ctrl, "GIT_CONFIG_GLOBAL=/dev/null"},
		ExtraEnv: []string{"FAKE_CTRL", "GIT_CONFIG_GLOBAL"}, Timeout: time.Minute, ClaimWait: 0,
		Pipeline: true, PipelineApprovals: approvals, Logf: testLogf(t)}
	st, err := LoadState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	r.state, r.agentMu, r.inflight = st, map[string]*sync.Mutex{}, map[string]RunInfo{}
	ctx := context.Background()
	if _, err := r.Client.JSON(ctx, "POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}, nil); err != nil {
		t.Fatal(err)
	}

	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": core.Slug, "title": "Fix the value", "issue": "0001", "assignee": "@elliot"}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	taskA := out.Task
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": core.Slug, "title": "Add other", "assignee": "@quinn"}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	taskB := out.Task

	commit := func(files map[string]string, msg string) string {
		var s strings.Builder
		for p, c := range files {
			s.WriteString("printf '" + c + "' > " + p + "\n")
		}
		s.WriteString("git add -A && git commit -q -m '" + msg + "'\n")
		return s.String()
	}
	resolve := `git fetch -q origin
if ! git rebase -q origin/main; then printf 'A\nB\n' > shared.txt; git add shared.txt; GIT_EDITOR=true git rebase --continue; fi
`
	claimIt := func(t *testing.T, tok *tu.Client, task string) {
		t.Helper()
		tok.Do("POST", "/api/v1/tasks/"+task+"/claim", nil).Expect(t, http.StatusOK)
		tok.Do("PATCH", "/api/v1/tasks/"+task, map[string]any{"status": "needs_build", "status_note": "Committed."}).Expect(t, http.StatusOK)
	}
	acts := map[string][]act{
		"elliot:" + taskA.ID: {
			{shell: commit(map[string]string{"value.txt": "bad\\n", "shared.txt": "A\\n"}, "Change the value"), do: claimIt},
			{shell: commit(map[string]string{"value.txt": "good\\n"}, "Fix the value"), do: setStatus("needs_build")},
			{shell: resolve, do: setStatus("needs_build")},
		},
		"quinn:" + taskB.ID: {
			{shell: commit(map[string]string{"other.txt": "b\\n", "shared.txt": "B\\n"}, "Add other"), do: claimIt},
			{shell: commit(map[string]string{"other.txt": "b2\\n"}, "Rename other"), do: setStatus("needs_build")},
			{shell: resolve, do: setStatus("needs_build")},
		},
		"vera:" + taskA.ID: {{do: setStatus("approved")}, {do: setStatus("approved")}},
		"vera:" + taskB.ID: {{do: setStatus("changes_requested", "Please change other.txt to b2.")}, {do: setStatus("approved")}, {do: setStatus("approved")}},
	}
	used := map[string]int{}
	wtOf := map[string]string{taskA.ID: r.WorktreePath("github.com/acme/demo", taskA.ID), taskB.ID: r.WorktreePath("github.com/acme/demo", taskB.ID)}
	jobs := map[string]int{}
	start := time.Now()
	for step := 0; ; step++ {
		if step > 60 {
			t.Fatal("the pipeline did not settle")
		}
		run, err := r.claim(ctx, []string{cli.Claude})
		if err != nil {
			t.Fatal(err)
		}
		if run == nil {
			break
		}
		if run.Kind == KindTaskJob {
			jobs[run.Job.Kind]++
			r.runJob(ctx, run)
			continue
		}
		key := run.Agent.Handle + ":" + run.TaskID
		i := used[key]
		if i >= len(acts[key]) {
			t.Fatalf("unexpected run %d for %s (reason %s, trigger %q)", i+1, key, run.Reason, run.Trigger.Body)
		}
		used[key]++
		a := acts[key][i]
		os.WriteFile(filepath.Join(ctrl, "step.sh"), []byte("set -e\n"+a.shell), 0o600)
		if _, err := r.Execute(ctx, run); err != nil {
			t.Fatalf("%s run %d: %v", key, i+1, err)
		}
		pwd, _ := os.ReadFile(filepath.Join(ctrl, "pwd"))
		if wt := wtOf[run.TaskID]; run.Agent.Handle != "vera" && strings.TrimSpace(string(pwd)) != wt {
			t.Fatalf("%s worked in %s, not its worktree %s", key, pwd, wt)
		} else if run.Agent.Handle == "vera" && strings.Contains(string(pwd), "worktrees") {
			t.Fatalf("the reviewer worked in a task worktree: %s", pwd)
		}
		a.do(t, e.Bearer(run.Token), run.TaskID)
		if _, err := r.Client.JSON(ctx, "POST", "/api/v1/runner/runs/"+run.ID+"/finish", map[string]any{"status": "done"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	elapsed := time.Since(start)

	get := func(id string) store.Task {
		b.Do("GET", "/api/v1/tasks/"+id, nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out.Task
	}
	a, bb := get(taskA.ID), get(taskB.ID)
	if a.Status != "done" || bb.Status != "done" || a.MergeCommit == "" || bb.MergeCommit == "" {
		t.Fatalf("not merged: A %+v\nB %+v", a, bb)
	}
	if a.BuildFailures != 1 || bb.ReviewRounds < 2 || a.ReviewRounds+bb.ReviewRounds != 3 {
		// A: one failed build; B: one review; and one more for whichever
		// lost the race: its next build conflicts with the main that has the other.
		t.Fatalf("rounds: A %d (builds failed %d), B %d", a.ReviewRounds, a.BuildFailures, bb.ReviewRounds)
	}
	if jobs["merge"] != 2 || jobs["build"] != 5 {
		t.Fatalf("jobs %v", jobs)
	}
	// main has both, merged one at a time with the conflict resolved, and
	// the issue resolved with the code commit, in the owner's checkout.
	log := gitT(t, checkout, "log", "--format=%s", "main")
	if !strings.Contains(log, "#0001 Resolve: The value is wrong") || !strings.Contains(log, "Fix the value") || !strings.Contains(log, "Rename other") {
		t.Fatalf("main:\n%s", log)
	}
	if got, _ := os.ReadFile(filepath.Join(checkout, "shared.txt")); string(got) != "A\nB\n" {
		t.Fatalf("shared.txt in the checkout: %q", got)
	}
	issue, _ := os.ReadFile(filepath.Join(checkout, "issues", "0001.md"))
	if !strings.Contains(string(issue), "| **Status** | resolved |") || !strings.Contains(string(issue), "| **Commit** | "+a.MergeCommit[:7]+" |") {
		t.Fatalf("issue:\n%s", issue)
	}
	if st := gitT(t, checkout, "status", "--porcelain"); st != "" {
		t.Fatalf("checkout not clean:\n%s", st)
	}
	// Worktrees, branches and build trees are gone.
	for _, wt := range wtOf {
		if _, err := os.Stat(wt); !os.IsNotExist(err) {
			t.Errorf("worktree %s left: %v", wt, err)
		}
	}
	if refs := gitT(t, checkout, "for-each-ref", "refs/agora"); refs != "" {
		t.Errorf("refs left: %s", refs)
	}
	if wts := gitT(t, checkout, "worktree", "list"); strings.Count(wts, "\n") != 0 {
		t.Errorf("worktrees left:\n%s", wts)
	}
	// Coders' commits carry the agent's name.
	if authors := gitT(t, checkout, "log", "--format=%an", "main"); !strings.Contains(authors, "Elliot (Agora)") || !strings.Contains(authors, "Quinn (Agora)") {
		t.Errorf("authors:\n%s", authors)
	}
	t.Logf("pipeline settled in %s: jobs %v, agent runs %v; A rounds %d, B rounds %d", elapsed.Round(time.Millisecond), jobs, used, a.ReviewRounds, bb.ReviewRounds)
	pipelineMetrics(t, e, team.Slug)
}

// pipelineMetrics runs scripts/pipeline-metrics.sql's queries over the
// test's database (psql's meta-commands left out) and logs the rows, so
// the experiment's metrics script is known to work against the schema.
func pipelineMetrics(t *testing.T, e *tu.Env, team string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "pipeline-metrics.sql"))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, `\`) {
			lines = append(lines, l)
		}
	}
	sql := strings.ReplaceAll(strings.Join(lines, "\n"), ":'team'", "'"+team+"'")
	for _, q := range strings.Split(sql, ";\n") {
		if strings.TrimSpace(stripComments(q)) == "" {
			continue
		}
		rows, err := e.Pool.Query(context.Background(), q)
		if err != nil {
			t.Fatalf("metrics query: %v\n%s", err, q)
		}
		n := 0
		for rows.Next() {
			v, _ := rows.Values()
			t.Logf("metrics: %v", v)
			n++
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("metrics query: %v\n%s", err, q)
		}
		rows.Close()
		if n == 0 {
			t.Errorf("metrics query returned no rows:\n%s", q)
		}
	}
}

func stripComments(q string) string {
	var out []string
	for _, l := range strings.Split(q, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "--") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
