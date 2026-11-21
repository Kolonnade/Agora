package taskfiles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sp(s string) *string { return &s }

func sample() Task {
	created := time.Date(2026, 11, 20, 14, 3, 0, 0, time.UTC)
	due := created.Add(48 * time.Hour)
	return Task{
		ID: "1a2b3c4d-0000-4000-8000-000000000001", TeamID: "9f9f9f9f-0000-4000-8000-000000000009", Team: "core",
		RoomID: "r", Room: "dev", MessageID: "m-1", Title: "Fix the | login  bug", Body: "Steps:\n\n1. sign in\n",
		Status: "claimed", Assignee: sp("alex/fizz"), ClaimedBy: sp("alex/fizz"), CreatedBy: "blake",
		DueAt: &due, CreatedAt: created, UpdatedAt: created.Add(time.Hour),
	}
}

func TestRenderAndParse(t *testing.T) {
	tk := sample()
	b := string(Render(tk))
	for _, want := range []string{
		"# 1a2b3c4d — Fix the | login bug\n",
		"| **Status** | claimed |", "| **Assignee** | @alex/fizz |", "| **Claimed by** | @alex/fizz |",
		"| **Team** | core |", "| **Room** | #dev |", "| **Created** | 2026-11-20 14:03 UTC |",
		"| **Updated** | 2026-11-20 15:03 UTC |", "| **Due** | 2026-11-22 14:03 UTC |", "| **Created by** | @blake |",
		"| **Task** | " + tk.ID + " |", "## Description\n\nSteps:\n\n1. sign in\n\n" + Marker + "\n",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	f, err := Parse([]byte(b))
	if err != nil {
		t.Fatal(err)
	}
	if f.ShortID != "1a2b3c4d" || f.Title != "Fix the | login bug" || f.TaskID() != tk.ID || !f.Mirrored ||
		f.Fields["status"] != "claimed" || f.Fields["claimed by"] != "@alex/fizz" || f.Body != "Steps:\n\n1. sign in" {
		t.Fatalf("parsed %+v", f)
	}
	// A claim time and a status note (0023) are rows when set.
	at := tk.UpdatedAt.Add(time.Minute)
	tk.ClaimedAt, tk.StatusNote, tk.StatusNoteAt, tk.StatusNoteBy = &tk.UpdatedAt, "Done: retry.\nNext: tests | docs.", &at, sp("fizz")
	b = string(Render(tk))
	for _, want := range []string{"| **Claimed** | 2026-11-20 15:03 UTC |", `| **Status note** | Done: retry. Next: tests \| docs. (@fizz, 2026-11-20 15:04 UTC) |`} {
		if !strings.Contains(b, want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	if f, _ = Parse([]byte(b)); !strings.HasPrefix(f.Fields["status note"], "Done: retry. Next: tests") {
		t.Fatalf("status note read back %q", f.Fields["status note"])
	}
	tk.ClaimedAt, tk.StatusNote, tk.StatusNoteAt, tk.StatusNoteBy = nil, "", nil, nil
	// Empty fields read back as "", and the placeholder body as "".
	tk.Assignee, tk.ClaimedBy, tk.DueAt, tk.Body = nil, nil, nil, ""
	f, _ = Parse(Render(tk))
	if f.Fields["assignee"] != "" || f.Fields["due"] != "" || f.Body != "" {
		t.Fatalf("empty fields %+v", f)
	}
	if !strings.Contains(string(Render(tk)), "| **Assignee** | — |") {
		t.Fatal("empty cell is not an em dash")
	}
	if _, err := Parse([]byte("no title")); err == nil {
		t.Fatal("parsed a file with no title")
	}
}

func TestMirror(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tasks")
	m := &Mirror{Root: root}
	a := sample()
	b := sample()
	b.ID, b.Team, b.TeamID, b.Title = "5e6f7a8b-0000-4000-8000-000000000002", "web", "8f8f8f8f-0000-4000-8000-000000000008", "Second"

	c, err := m.Sync([]Task{a, b})
	if err != nil || c.Written != 2 || c.Removed != 0 {
		t.Fatalf("first sync %v %v", c, err)
	}
	pa := filepath.Join(root, "core", "1a2b3c4d.md")
	if m.Path(a) != pa {
		t.Fatalf("path %s", m.Path(a))
	}
	if got, _ := os.ReadFile(pa); string(got) != string(Render(a)) {
		t.Fatalf("file %s", got)
	}
	// Unchanged tasks are not rewritten; a local edit is overwritten.
	if c, _ := m.Sync([]Task{a, b}); c.Unchanged != 2 || c.Written != 0 {
		t.Fatalf("second sync %v", c)
	}
	os.WriteFile(pa, []byte("# 1a2b3c4d — edited locally\n"), 0o644)
	if wrote, err := m.Put(a); !wrote || err != nil {
		t.Fatalf("put after edit %v %v", wrote, err)
	}
	// Files the mirror did not write are left alone.
	own := filepath.Join(root, "core", "notes.md")
	os.WriteFile(own, []byte("# my notes\n\n| **Task** | "+a.ID+" |\n"), 0o644)
	// A task that is gone is removed, and its emptied team folder too.
	if c, err := m.Sync([]Task{a}); err != nil || c.Removed != 1 {
		t.Fatalf("sync without b %v %v", c, err)
	}
	if _, err := os.Stat(filepath.Join(root, "web")); !os.IsNotExist(err) {
		t.Fatalf("empty team folder kept: %v", err)
	}
	if removed, err := m.Remove(a.ID); !removed || err != nil {
		t.Fatalf("remove %v %v", removed, err)
	}
	if _, err := os.Stat(pa); !os.IsNotExist(err) {
		t.Fatal("file not removed")
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatal("own notes removed")
	}
	if removed, _ := m.Remove(a.ID); removed {
		t.Fatal("removed twice")
	}
	// Bad ids and unsafe team names never make paths outside the root.
	if _, err := m.Put(Task{ID: "../../etc/passwd", Team: "x"}); err == nil {
		t.Fatal("bad id written")
	}
	bad := sample()
	bad.Team = "../escape"
	if p := m.Path(bad); filepath.Dir(p) != filepath.Join(root, "team-9f9f9f9f") {
		t.Fatalf("unsafe team path %s", p)
	}
}

func TestMirrorDoesNotFollowSymlinks(t *testing.T) {
	base := t.TempDir()
	outside := filepath.Join(base, "outside")
	os.MkdirAll(outside, 0o755)
	root := filepath.Join(base, "tasks")
	os.MkdirAll(root, 0o755)
	tk := sample()
	// A team folder that is a symlink is replaced by a real folder.
	os.Symlink(outside, filepath.Join(root, "core"))
	m := &Mirror{Root: root, Strict: true}
	if _, err := m.Put(tk); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		t.Fatalf("wrote through a symlinked folder: %v", es)
	}
	// A task file that is a symlink is replaced, not written through.
	target := filepath.Join(outside, "victim")
	os.WriteFile(target, []byte("keep"), 0o644)
	p := m.Path(tk)
	os.Remove(p)
	os.Symlink(target, p)
	if wrote, err := m.Put(tk); !wrote || err != nil {
		t.Fatalf("put over symlink %v %v", wrote, err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatal("wrote through a symlinked file")
	}
	// Strict: a symlinked root is replaced too.
	root2 := filepath.Join(base, "tasks2")
	os.Symlink(outside, root2)
	m2 := &Mirror{Root: root2, Strict: true}
	if _, err := m2.Put(tk); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(root2); fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("symlinked root kept")
	}
	if es, _ := os.ReadDir(outside); len(es) != 1 {
		t.Fatalf("wrote through a symlinked root: %v", es)
	}
}

func TestMirrorRemoveStale(t *testing.T) {
	m := &Mirror{Root: t.TempDir()}
	tk := Task{ID: "0b8f1c2e-1111-4222-8333-944455556666", Team: "alpha", Title: "Moving"}
	other := Task{ID: "7c8f1c2e-1111-4222-8333-944455557777", Team: "alpha", Title: "Staying"}
	for _, x := range []Task{tk, other} {
		if _, err := m.Put(x); err != nil {
			t.Fatal(err)
		}
	}
	mine := filepath.Join(m.Root, "beta", "notes.md")
	if err := os.MkdirAll(filepath.Dir(mine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if removed, err := m.RemoveStale(tk); err != nil || removed {
		t.Fatalf("nothing stale yet: %v %v", removed, err)
	}
	tk.Team = "beta"
	if _, err := m.Put(tk); err != nil {
		t.Fatal(err)
	}
	if removed, err := m.RemoveStale(tk); err != nil || !removed {
		t.Fatalf("stale copy: %v %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "alpha", FileName(tk))); !os.IsNotExist(err) {
		t.Fatalf("old copy still there: %v", err)
	}
	for _, p := range []string{m.Path(tk), m.Path(other), mine} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}
