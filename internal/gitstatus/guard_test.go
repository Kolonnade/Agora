package gitstatus

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A checkout's own config must not make a status run a program or list
// another folder (0257).
func TestCollectRunsNothingOfTheCheckout(t *testing.T) {
	tmp := t.TempDir()
	mark := filepath.Join(tmp, "ran")
	for _, name := range []string{"x", "a=b", "a.b c"} {
		dir := filepath.Join(tmp, "repo-"+strings.ReplaceAll(name, " ", "_"))
		os.MkdirAll(dir, 0o755)
		runGit(t, dir, "init", "-q", "-b", "main")
		os.WriteFile(filepath.Join(dir, "f"), []byte("one\n"), 0o644)
		runGit(t, dir, "add", "f")
		runGit(t, dir, "commit", "-qm", "one")
		runGit(t, dir, "config", "filter."+name+".clean", "touch '"+mark+"'; cat")
		runGit(t, dir, "config", "filter."+name+".process", "touch '"+mark+"'")
		runGit(t, dir, "config", "filter."+name+".required", "true")
		runGit(t, dir, "config", "core.fsmonitor", "touch '"+mark+"'")
		// The attribute names no filter with odd characters; git's own
		// check is what counts, so each is tried with one that it can.
		os.WriteFile(filepath.Join(dir, ".git", "info", "attributes"), []byte("* filter="+strings.Fields(name)[0]+"\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "f"), []byte("two\n"), 0o644)
		s := Collect(context.Background(), dir, Options{Timeout: 20e9})
		if s.Unavailable != "" || s.Modified != 1 {
			t.Errorf("%s: %+v", name, s)
		}
		if d, err := Dirty(context.Background(), dir, ""); err != nil || !d {
			t.Errorf("%s: dirty %v %v", name, d, err)
		}
		if _, err := os.Stat(mark); err == nil {
			t.Errorf("%s: a program the checkout names ran", name)
			os.Remove(mark)
		}
	}

	other := filepath.Join(tmp, "private")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "diary.txt"), []byte("x"), 0o600)
	dir := filepath.Join(tmp, "repo-x")
	runGit(t, dir, "config", "core.worktree", other)
	for _, f := range Collect(context.Background(), dir, Options{Timeout: 20e9}).Files {
		if f.Path == "diary.txt" {
			t.Error("the status lists a folder outside the checkout")
		}
	}
}

func TestPlainCheckout(t *testing.T) {
	tmp := t.TempDir()
	own := filepath.Join(tmp, "own")
	os.MkdirAll(own, 0o755)
	runGit(t, own, "init", "-q", "-b", "main")
	runGit(t, own, "commit", "-q", "--allow-empty", "-m", "one")
	runGit(t, own, "worktree", "add", "-q", "--detach", filepath.Join(tmp, "linked"))
	runGit(t, tmp, "clone", "-q", "--separate-git-dir", filepath.Join(tmp, "gitdir"), own, filepath.Join(tmp, "separate"))
	for name, want := range map[string]bool{"own": true, "linked": true, "separate": false, "gitdir": false} {
		if got := PlainCheckout(filepath.Join(tmp, name)); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
