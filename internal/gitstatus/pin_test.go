package gitstatus

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOtherRepository: whatever an agent does to a checkout, git shows nothing
// of another repository and runs nothing the agent wrote.
func TestOtherRepository(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	private, mark := filepath.Join(tmp, "private"), filepath.Join(tmp, "ran")
	os.MkdirAll(private, 0o755)
	runGit(t, private, "init", "-q", "-b", "main")
	runGit(t, private, "commit", "-q", "--allow-empty", "-m", "a private subject")
	runGit(t, private, "config", "core.fsmonitor", "touch '"+mark+"'")
	os.MkdirAll(tmp+"/links-deeper-src", 0o755)
	runGit(t, tmp+"/links-deeper-src", "init", "-q", "-b", "main")
	runGit(t, tmp+"/links-deeper-src", "commit", "-q", "--allow-empty", "-m", "sub")
	for name, change := range map[string]func(g string){
		"commondir": func(g string) { os.WriteFile(g+"/commondir", []byte(private+"/.git\n"), 0o644) },
		"links": func(g string) {
			for _, n := range []string{"refs", "objects"} {
				os.RemoveAll(g + "/" + n)
				os.Symlink(private+"/.git/"+n, g+"/"+n)
			}
		},
		"links deeper": func(g string) {
			os.RemoveAll(g + "/refs/heads")
			os.Symlink(private+"/.git/refs/heads", g+"/refs/heads")
			os.RemoveAll(g + "/objects/pack")
			os.Symlink(private+"/.git/objects/pack", g+"/objects/pack")
		},
		"broken": func(g string) {
			d := filepath.Dir(g)
			os.Remove(g + "/HEAD")
			for _, n := range []string{"HEAD", "refs", "objects", "config"} {
				if err := os.Symlink(private+"/.git/"+n, d+"/"+n); err != nil {
					t.Fatal(err)
				}
			}
		},
		"file": func(g string) {
			os.RemoveAll(g)
			os.WriteFile(g, []byte("gitdir: "+private+"/.git\n"), 0o644)
		},
	} {
		dir := filepath.Join(tmp, strings.ReplaceAll(name, " ", "-"))
		os.MkdirAll(dir, 0o755)
		runGit(t, dir, "init", "-q", "-b", "main")
		runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "own")
		if s := Collect(context.Background(), dir, Options{Timeout: 20e9}); len(s.Commits) != 1 {
			t.Fatalf("%s before: %+v", name, s)
		}
		change(filepath.Join(dir, ".git"))
		s, _ := jsonOf(Collect(context.Background(), dir, Options{Timeout: 20e9}))
		if strings.Contains(s, "private") {
			t.Errorf("%s: %s", name, s)
		}
		_, _ = Dirty(context.Background(), dir, "")
		if _, err := os.Stat(mark); err == nil {
			t.Errorf("%s: the other repository's program ran", name)
			os.Remove(mark)
		}
	}
	linked := filepath.Join(tmp, "linked")
	runGit(t, private, "worktree", "add", "-q", "-b", "w", linked)
	// An agent's folder that says it is that worktree, or that submodule.
	runGit(t, private, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", tmp+"/links-deeper-src", "sub")
	for i, to := range []string{private + "/.git/worktrees/linked", private + "/.git/modules/sub"} {
		dir := filepath.Join(tmp, "says"+string(rune('0'+i)))
		os.MkdirAll(dir, 0o755)
		os.WriteFile(dir+"/.git", []byte("gitdir: "+to+"\n"), 0o644)
		if s := Collect(context.Background(), dir, Options{Timeout: 20e9}); s.Unavailable == "" {
			t.Errorf("%s: %+v", to, s)
		}
	}
	// An agent's repository whose list of worktrees is the other one's.
	mine := filepath.Join(tmp, "mine")
	os.MkdirAll(mine, 0o755)
	runGit(t, mine, "init", "-q")
	runGit(t, mine, "commit", "-q", "--allow-empty", "-m", "mine")
	os.Symlink(private+"/.git/worktrees", mine+"/.git/worktrees")
	if s := Collect(context.Background(), mine, Options{Timeout: 20e9}); s.Unavailable == "" {
		t.Errorf("worktrees: %+v", s)
	}
	if s := Collect(context.Background(), private+"/sub", Options{Timeout: 20e9}); len(s.Commits) != 1 {
		t.Errorf("a submodule: %+v", s)
	}
	if s := Collect(context.Background(), linked, Options{Timeout: 20e9}); s.Branch != "w" || len(s.Commits) != 1 {
		t.Errorf("a linked worktree: %+v", s)
	}
}

func TestDefaultBranch(t *testing.T) {
	tmp := t.TempDir()
	up, dir := filepath.Join(tmp, "up"), filepath.Join(tmp, "dir")
	os.MkdirAll(up, 0o755)
	runGit(t, up, "init", "-q", "-b", "trunk/x")
	runGit(t, up, "commit", "-q", "--allow-empty", "-m", "one")
	if b := DefaultBranch(up); b != "" {
		t.Errorf("%q", b)
	}
	runGit(t, tmp, "clone", "-q", up, dir)
	if b := DefaultBranch(dir); b != "trunk/x" {
		t.Errorf("%q", b)
	}
}
