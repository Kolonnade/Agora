package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProjectDir: a room's project folder (0128) is where a run starts and
// works, only inside the agent's workspace on this computer.
func TestProjectDir(t *testing.T) {
	home := t.TempDir()
	dev := filepath.Join(home, "Developer")
	proj := filepath.Join(dev, "brennanMKE", "Projects")
	outside := filepath.Join(home, "Secrets")
	for _, d := range []string{proj, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &Runner{Home: home}
	ws := &Workspace{Dir: dev, Shared: true}
	run := func(path, access string) *Run {
		return &Run{Room: Room{Slug: "daily-status", ProjectPath: path}, Agent: Agent{Handle: "darlene", Access: access}}
	}
	real := realPath(proj)

	if dir, why := r.projectDir(run("~/Developer/brennanMKE/Projects", "workspace"), ws); dir != real || why != "" {
		t.Fatalf("inside the workspace: %q %q", dir, why)
	}
	if dir, why := r.projectDir(run(proj, "full"), ws); dir != real || why != "" {
		t.Fatalf("absolute, full access: %q %q", dir, why)
	}
	for _, c := range []struct{ path, access, why string }{
		{"~/Secrets", "workspace", "outside"},
		{"~/Developer/nope", "workspace", "isn't"},
		{"~/Developer/brennanMKE/Projects", "chat", "chat access"},
		{"", "workspace", ""},
	} {
		dir, why := r.projectDir(run(c.path, c.access), ws)
		if dir != "" || !strings.Contains(why, c.why) {
			t.Errorf("%s (%s): got %q %q, want no folder and %q", c.path, c.access, dir, why, c.why)
		}
	}
	// No shared workspace: nothing to start in.
	if dir, _ := r.projectDir(run("~/Developer/brennanMKE/Projects", "workspace"), &Workspace{Dir: t.TempDir()}); dir != "" {
		t.Errorf("private workspace: %q", dir)
	}
	// A pipeline coder stays in its task worktree.
	rn := run("~/Developer/brennanMKE/Projects", "workspace")
	rn.worktree = filepath.Join(home, "wt")
	if dir, why := r.projectDir(rn, ws); dir != "" || why != "" {
		t.Errorf("worktree: %q %q", dir, why)
	}

	// The project folder is never frozen as an owner's checkout, and the
	// prompt says where the run is.
	ok := run("~/Developer/brennanMKE/Projects", "workspace")
	ok.projectDir, ok.startDir = real, real
	ok.repoDir = proj
	r.RepoPaths = map[string]string{"github.com/o/hub": proj}
	if got := r.ownerCheckouts(ok, ws); len(got) != 0 {
		t.Errorf("project folder frozen: %v", got)
	}
	if n := ok.repoNote(); !strings.Contains(n, "project folder") || !strings.Contains(n, "read and write") || strings.Contains(n, "read-only") {
		t.Errorf("note: %s", n)
	}
	if chatStartDir(ok, dev) != "" {
		t.Error("a project folder run started in a worktree too")
	}
}
