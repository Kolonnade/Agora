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

// Two computers of one owner, each with a pipeline runner and its own
// checkout (0055), against a real Agora and real git: the task's worktree
// is made on mac, which runs its coder and builds it, pushing the built
// branch (--pipeline-push; origin's push URL is a shared bare repository).
// studio claims none of the task's work. The owner moves the task to
// studio, fetching from a remote of studio's checkout that points at the
// shared repository: studio's merge job makes the worktree from the fetched
// branch and merges it into studio's main, and the thread says where the
// worktree is. A second task moved to studio whose branch can't be fetched
// starts again from main there, and its coder is told.
func TestPipelineTwoComputers(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	b := e.As(brennan)
	for _, h := range []string{"elliot", "vera"} {
		b.Do("POST", "/api/v1/agents", map[string]any{"handle": h, "name": strings.ToUpper(h[:1]) + h[1:], "runtime": "claude"}).Expect(t, http.StatusCreated)
		b.Do("POST", "/api/v1/rooms/"+core.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	team := e.Team(brennan, core)
	e.LinkRepo(core.Slug, "github.com/acme/demo")
	b.Do("PATCH", "/api/v1/teams/"+team.Slug, map[string]any{"pipeline": true,
		"duties": map[string]string{"elliot": "coder", "vera": "reviewer"}}).Expect(t, http.StatusOK)

	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	ctrl := filepath.Join(tmp, "ctrl")
	os.MkdirAll(ctrl, 0o700)
	fake := script(t, tmp, "claude", `if [ "$1" = --version ]; then echo 2.0.0; exit 0; fi
pwd > "$FAKE_CTRL/pwd"
if [ -f "$FAKE_CTRL/step.sh" ]; then . "$FAKE_CTRL/step.sh" > "$FAKE_CTRL/step.out" 2>&1 || { echo step failed >&2; cat "$FAKE_CTRL/step.out" >&2; exit 1; }; fi
echo '{"type":"result","is_error":false,"result":"Done.","session_id":"sess-1"}'`)
	bare := filepath.Join(tmp, "shared.git")

	// computer makes one computer: its home, workspace, checkout and runner.
	computer := func(name string, first bool) (*Runner, string) {
		home, ws, dir := filepath.Join(tmp, name, "home"), filepath.Join(tmp, name, "ws"), filepath.Join(tmp, name, "runner")
		for _, d := range []string{home, ws, dir} {
			os.MkdirAll(d, 0o700)
		}
		approvals := filepath.Join(home, ".config", "kolo", "broker-approvals.json")
		var checkout string
		if first {
			checkout = pipelineRepo(t, ws, approvals)
			gitT(t, tmp, "init", "-q", "--bare", "--initial-branch=main", bare)
			gitT(t, checkout, "push", "-q", bare, "main")
		} else {
			gitT(t, ws, "clone", "-q", bare, "demo")
			checkout, _ = filepath.EvalSymlinks(filepath.Join(ws, "demo"))
			gitT(t, checkout, "remote", "set-url", "origin", "https://github.com/acme/demo.git")
			gitT(t, checkout, "remote", "add", "shared", bare)
			snap, err := ReadRepo(checkout)
			if err != nil {
				t.Fatal(err)
			}
			a, _ := LoadApprovals(approvals)
			a.Approve(snap)
			if err := SaveApprovals(approvals, a); err != nil {
				t.Fatal(err)
			}
		}
		// origin is GitHub for fetching (unreachable here); pushes go to
		// the shared repository.
		gitT(t, checkout, "config", "remote.origin.pushurl", bare)
		_, key := e.Key(brennan, api.KeyRequest{Label: name, Preset: "runner"})
		r := &Runner{Client: client.New(e.URL, key), Name: name, Hostname: name, Dir: dir, Home: home, Workspace: ws, RepoPaths: map[string]string{"github.com/acme/demo": filepath.Join(ws, "demo")},
			Detector: &detect.Detector{Bins: map[string]string{cli.Claude: fake}, Only: []string{cli.Claude}, Home: home},
			Environ:  []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "FAKE_CTRL=" + ctrl, "GIT_CONFIG_GLOBAL=/dev/null"},
			ExtraEnv: []string{"FAKE_CTRL", "GIT_CONFIG_GLOBAL"}, Timeout: time.Minute, ClaimWait: 0,
			Pipeline: true, PipelinePush: true, PipelineApprovals: approvals, Logf: testLogf(t)}
		st, err := LoadState(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		r.state, r.agentMu, r.inflight = st, map[string]*sync.Mutex{}, map[string]RunInfo{}
		if err := r.heartbeat(context.Background()); err != nil {
			t.Fatal(err)
		}
		return r, checkout
	}
	mac, _ := computer("mac", true)
	studio, studioCheckout := computer("studio", false)
	ctx := context.Background()

	var out struct {
		Task store.Task `json:"task"`
	}
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": core.Slug, "title": "Fix the value", "issue": "0001", "assignee": "@elliot"}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	task := out.Task
	get := func(id string) store.Task {
		b.Do("GET", "/api/v1/tasks/"+id, nil).Expect(t, http.StatusOK).JSON(t, &out)
		return out.Task
	}
	// The latest notice, before any line about the run's end (0060).
	lastNotice := func(task store.Task) string {
		var body string
		if err := e.Pool.QueryRow(ctx, `SELECT body FROM messages WHERE thread_id = $1 AND via_label <> $2 ORDER BY seq DESC LIMIT 1`,
			task.MessageID, store.RunEndLabel).Scan(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	// work runs an agent run with the fake CLI doing shell, then do with
	// the run's token.
	work := func(r *Runner, run *Run, shell string, do func(tok *tu.Client)) {
		t.Helper()
		os.WriteFile(filepath.Join(ctrl, "step.sh"), []byte("set -e\n"+shell), 0o600)
		if _, err := r.Execute(ctx, run); err != nil {
			t.Fatalf("%s's run: %v", run.Agent.Handle, err)
		}
		if do != nil {
			do(e.Bearer(run.Token))
		}
		if _, err := r.Client.JSON(ctx, "POST", "/api/v1/runner/runs/"+run.ID+"/finish", map[string]any{"status": "done"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(r *Runner) *Run {
		t.Helper()
		run, err := r.claim(ctx, []string{cli.Claude})
		if err != nil {
			t.Fatal(err)
		}
		return run
	}

	// mac runs elliot first: the task lives on mac.
	run := claim(mac)
	if run == nil || run.Agent.Handle != "elliot" || run.Pipeline == nil || run.Pipeline.Role != "coder" {
		t.Fatalf("mac's claim %+v", run)
	}
	work(mac, run, "printf 'good\\n' > value.txt\ngit add -A && git commit -q -m 'Fix the value'\n", func(tok *tu.Client) {
		tok.Do("POST", "/api/v1/tasks/"+task.ID+"/claim", nil).Expect(t, http.StatusOK)
		tok.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "needs_build"}).Expect(t, http.StatusOK)
	})
	if got := get(task.ID); got.PipelineRunner == nil || got.PipelineRunner.Name != "mac" {
		t.Fatalf("home %+v", got.PipelineRunner)
	}
	// studio takes none of it.
	if run := claim(studio); run != nil {
		t.Fatalf("studio claimed %s %+v", run.Kind, run.Job)
	}
	// studio's heartbeat lists the build waiting for mac.
	if err := studio.heartbeat(ctx); err != nil || !strings.Contains(studio.pinnedNote, "build waits for runner mac (online)") {
		t.Fatalf("studio's pinned note %q (%v)", studio.pinnedNote, err)
	}
	job := claim(mac)
	if job == nil || job.Kind != KindTaskJob || job.Job.Kind != "build" {
		t.Fatalf("mac's job %+v", job)
	}
	mac.runJob(ctx, job)
	if got := get(task.ID); got.Status != "in_review" {
		t.Fatalf("after the build %+v", got)
	}
	branch := "agora/" + task.ID[:8]
	if refs := gitT(t, bare, "for-each-ref", "--format=%(refname)", "refs/heads/agora"); refs != "refs/heads/"+branch {
		t.Fatalf("pushed branches %q", refs)
	}
	// vera's review run may go to either; studio takes it and approves.
	run = claim(studio)
	if run == nil || run.Agent.Handle != "vera" {
		t.Fatalf("studio's claim %+v", run)
	}

	// Move the task to studio, fetching from its "shared" remote.
	b.Do("POST", "/api/v1/tasks/"+task.ID+"/move-worktree", map[string]any{"runner": "studio", "remote": "shared"}).Expect(t, http.StatusOK)
	work(studio, run, "", func(tok *tu.Client) {
		tok.Do("PATCH", "/api/v1/tasks/"+task.ID, map[string]any{"status": "approved", "build": reviewBuild(t, tok, task.ID)}).Expect(t, http.StatusOK)
	})
	if job := claim(mac); job != nil {
		t.Fatalf("mac claimed after the move: %+v", job)
	}
	job = claim(studio)
	if job == nil || job.Kind != KindTaskJob || job.Job.Kind != "merge" || job.Job.Move == nil || job.Job.Move.Remote != "shared" {
		t.Fatalf("studio's job %+v", job)
	}
	studio.runJob(ctx, job)
	got := get(task.ID)
	if got.Status != "done" || got.PipelineRunner == nil || got.PipelineRunner.Name != "studio" || got.PipelineRunner.Moving {
		t.Fatalf("after the merge on studio %+v %+v", got, got.PipelineRunner)
	}
	if v, _ := os.ReadFile(filepath.Join(studioCheckout, "value.txt")); string(v) != "good\n" {
		t.Fatalf("studio's main has value %q", v)
	}
	if log := gitT(t, studioCheckout, "log", "--format=%s", "main"); !strings.Contains(log, "Fix the value") || !strings.Contains(log, "#0001 Resolve:") {
		t.Fatalf("studio's main:\n%s", log)
	}
	// The thread said where the worktree went (the merge notice is last).
	var notices []string
	rows, err := e.Pool.Query(ctx, `SELECT body FROM messages WHERE thread_id = $1 ORDER BY seq`, task.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		rows.Scan(&s)
		notices = append(notices, s)
	}
	all := strings.Join(notices, "\n---\n")
	if !strings.Contains(all, "**Worktree moved** from mac to **studio**") || !strings.Contains(all, "**Worktree on studio:** branch `"+branch+"` was fetched from `shared`") {
		t.Fatalf("thread:\n%s", all)
	}
	// The merged branch is removed from the shared repository.
	if refs := gitT(t, bare, "for-each-ref", "refs/heads/agora"); refs != "" {
		t.Fatalf("branches left: %q", refs)
	}

	// A second task, worked on mac but never built: moved to studio, its
	// branch can't be fetched, so it starts again from main there.
	b.Do("POST", "/api/v1/tasks", map[string]any{"room": core.Slug, "title": "Add other", "assignee": "@elliot"}).Expect(t, http.StatusCreated).JSON(t, &out)
	second := out.Task
	run = claim(mac)
	if run == nil || run.TaskID != second.ID {
		t.Fatalf("mac's claim %+v", run)
	}
	work(mac, run, "printf 'b\\n' > other.txt\ngit add -A && git commit -q -m 'Add other'\n", func(tok *tu.Client) {
		tok.Do("POST", "/api/v1/tasks/"+second.ID+"/claim", nil).Expect(t, http.StatusOK)
	})
	b.Do("POST", "/api/v1/tasks/"+second.ID+"/move-worktree", map[string]any{"runner": "studio", "remote": "shared"}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+core.Slug+"/messages", map[string]any{"body": "@elliot please go on", "thread_id": second.MessageID}).Expect(t, http.StatusCreated)
	if run := claim(mac); run != nil {
		t.Fatalf("mac claimed after the move: %+v", run)
	}
	run = claim(studio)
	if run == nil || run.TaskID != second.ID || run.Pipeline == nil || run.Pipeline.Move == nil {
		t.Fatalf("studio's claim %+v", run)
	}
	work(studio, run, "test ! -f other.txt\n", nil)
	if !strings.Contains(run.wtStart, "starts again from main") || !strings.Contains(run.wtStart, "could not be fetched") {
		t.Fatalf("coder's note %q", run.wtStart)
	}
	if n := lastNotice(second); !strings.Contains(n, "**Started again from main on studio:** branch `agora/"+second.ID[:8]+"` could not be fetched from `shared`") {
		t.Fatalf("thread: %q", n)
	}
	if pwd, _ := os.ReadFile(filepath.Join(ctrl, "pwd")); strings.TrimSpace(string(pwd)) != studio.WorktreePath("github.com/acme/demo", second.ID) {
		t.Fatalf("worked in %s", pwd)
	}
}
