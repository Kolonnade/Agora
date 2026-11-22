package issuesync

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func TestMain(m *testing.M) { tu.Main(m) }

func issueFile(n, title, status, desc string) string {
	return "# " + n + " — " + title + "\n\n| | |\n|---|---|\n| **Status** | " + status + " |\n| **Module** | web |\n| **First seen** | 2026-11-20 |\n\n## Description\n\n" + desc + "\n"
}

func TestParseAndResolve(t *testing.T) {
	b := []byte(issueFile("0007", "The login page loops", "in-progress", "It redirects forever."))
	is, err := Parse("0007", b)
	if err != nil || is.Title != "The login page loops" || is.Status != "in-progress" || !strings.HasPrefix(is.Body, "## Description\n\nIt redirects forever.") {
		t.Fatalf("%+v %v", is, err)
	}
	out, err := Resolve(b, "2026-11-21", "abc1234")
	if err != nil {
		t.Fatal(err)
	}
	want := "| **Status** | resolved |\n| **Module** | web |\n| **First seen** | 2026-11-20 |\n| **Closed** | 2026-11-21 |\n| **Commit** | abc1234 |\n\n## Description"
	if !strings.Contains(string(out), want) {
		t.Fatalf("resolved:\n%s", out)
	}
	// Again: rows are replaced, not added twice.
	out2, _ := Resolve(out, "2026-11-22", "def5678")
	if strings.Count(string(out2), "**Closed**") != 1 || !strings.Contains(string(out2), "| **Commit** | def5678 |") {
		t.Fatalf("resolved twice:\n%s", out2)
	}
	if _, err := Parse("1", []byte("no heading")); err == nil {
		t.Fatal("parsed a file with no heading")
	}
	if NumberOf("0018.md") != "0018" || NumberOf("Issues.md") != "" || NumberOf("0018.txt") != "" {
		t.Fatal("NumberOf")
	}
}

// The sync against a real Agora: one task per open issue; title and body
// edits in the file reach the task; a status set in the file moves the
// task; a change made only on the task is kept and noted once; a deleted
// task is not made again.
func TestSyncIssues(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	team := e.Team(brennan, core)
	_, key := e.Key(brennan, api.KeyRequest{Label: "sync", Preset: "agent"})
	c := client.New(e.URL, key)
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	dir := filepath.Join(repo, "issues")
	os.MkdirAll(dir, 0o700)
	write := func(n, title, status, desc string) {
		t.Helper()
		p := filepath.Join(dir, n+".md")
		if err := os.WriteFile(p, []byte(issueFile(n, title, status, desc)), 0o644); err != nil {
			t.Fatal(err)
		}
		// The file's change is newer than anything on the task so far.
		later := time.Now().Add(time.Minute)
		os.Chtimes(p, later, later)
	}
	write("0001", "First bug", "open", "One.")
	write("0002", "Second bug", "in-progress", "Two.")
	write("0003", "Old bug", "closed", "Three.")
	os.WriteFile(filepath.Join(dir, "Issues.md"), []byte("# guide"), 0o644)
	y := &Syncer{Client: c, Team: team.Slug, Repo: repo}
	ctx := context.Background()
	sync := func() Report {
		t.Helper()
		rep, err := y.Sync(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	tasks := func() map[string]store.Task {
		t.Helper()
		var out struct {
			Tasks []store.Task `json:"tasks"`
		}
		e.As(brennan).Do("GET", "/api/v1/tasks?team="+team.Slug, nil).Expect(t, http.StatusOK).JSON(t, &out)
		m := map[string]store.Task{}
		for _, k := range out.Tasks {
			if k.Issue != nil {
				m[*k.Issue] = k
			}
		}
		return m
	}
	if rep := sync(); rep.Created != 2 || rep.Updated != 0 {
		t.Fatalf("first sync %+v", rep)
	}
	ts := tasks()
	if len(ts) != 2 || ts["0001"].Title != "First bug" || !strings.Contains(ts["0002"].Body, "Two.") || ts["0003"].ID != "" {
		t.Fatalf("tasks %+v", ts)
	}
	if rep := sync(); rep.Created != 0 || rep.Updated != 0 || rep.Unchanged != 2 {
		t.Fatalf("idle sync %+v", rep)
	}

	// Title and body edits in the file reach the task.
	write("0001", "First bug, renamed", "open", "One, more detail.")
	if rep := sync(); rep.Updated != 1 {
		t.Fatalf("edit sync %+v", rep)
	}
	if k := tasks()["0001"]; k.Title != "First bug, renamed" || !strings.Contains(k.Body, "more detail") {
		t.Fatalf("after the edit %+v", k)
	}
	// wontfix in the file cancels the task.
	write("0002", "Second bug", "wontfix", "Two.")
	sync()
	if k := tasks()["0002"]; k.Status != "cancelled" {
		t.Fatalf("wontfix: %+v", k)
	}
	// A title changed only on the task is kept, and noted once.
	id := tasks()["0001"].ID
	e.As(brennan).Do("PATCH", "/api/v1/tasks/"+id, map[string]any{"title": "Renamed on the task"}).Expect(t, http.StatusOK)
	rep := sync()
	if k := tasks()["0001"]; k.Title != "Renamed on the task" || len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "is kept until the issue file changes") {
		t.Fatalf("task-only change: %+v %v", k, rep.Notes)
	}
	var notes int
	count := func() int {
		var n int
		e.Pool.QueryRow(ctx, `SELECT count(*) FROM messages WHERE body LIKE '**Issue sync:**%'`).Scan(&n)
		return n
	}
	notes = count()
	sync()
	if k := tasks()["0001"]; k.Title != "Renamed on the task" || count() != notes {
		t.Fatalf("second sync changed the kept title or noted again: %+v, %d notes (was %d)", k, count(), notes)
	}
	// The file changes later: it wins again.
	write("0001", "First bug, final", "open", "One, more detail.")
	sync()
	if k := tasks()["0001"]; k.Title != "First bug, final" {
		t.Fatalf("file newer: %+v", k)
	}
	// The pipeline's merge marks the issue resolved; the task is done
	// already, so the sync changes nothing.
	e.As(brennan).Do("PATCH", "/api/v1/tasks/"+id, map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	b, _ := os.ReadFile(filepath.Join(dir, "0001.md"))
	nb, _ := Resolve(b, "2026-11-21", "abc1234")
	os.WriteFile(filepath.Join(dir, "0001.md"), nb, 0o644)
	if rep := sync(); rep.Updated != 0 {
		t.Fatalf("resolved by the merge: %+v", rep)
	}
	// A deleted task is not made again; a new issue gets one.
	e.As(brennan).Do("DELETE", "/api/v1/tasks/"+tasks()["0002"].ID, nil).Expect(t, http.StatusOK)
	write("0002", "Second bug", "open", "Two, reopened.")
	write("0004", "New bug", "open", "Four.")
	rep = sync()
	if rep.Created != 1 || tasks()["0002"].ID != "" || tasks()["0004"].ID == "" {
		t.Fatalf("after delete: %+v %+v", rep, tasks())
	}
	// Dry run changes nothing.
	write("0005", "Dry bug", "open", "Five.")
	y.DryRun = true
	if rep := sync(); rep.Created != 1 || tasks()["0005"].ID != "" {
		t.Fatalf("dry run: %+v", rep)
	}
}
