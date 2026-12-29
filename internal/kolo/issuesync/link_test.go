package issuesync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestLinkedIssues: a link in the place of the issues folder is not followed.
func TestLinkedIssues(t *testing.T) {
	tmp := t.TempDir()
	other, repo := filepath.Join(tmp, "other"), filepath.Join(tmp, "repo")
	for _, d := range []string{other + "/issues", repo + "/issues"} {
		os.MkdirAll(d, 0o755)
		os.WriteFile(d+"/0001.md", []byte("x"), 0o600)
	}
	w := workTree{repo: repo}
	ctx := context.Background()
	if ns, err := w.names(ctx); err != nil || len(ns) != 1 || w.modTime(ctx, ns[0]).IsZero() {
		t.Fatalf("%v %v", ns, err)
	}
	if b, err := w.read(ctx, "0001.md"); err != nil || string(b) != "x" {
		t.Fatalf("%q %v", b, err)
	}
	os.RemoveAll(repo + "/issues")
	for _, to := range []string{other + "/issues", "../other/issues"} {
		os.Symlink(to, repo+"/issues")
		if ns, err := w.names(ctx); err == nil {
			t.Errorf("%s: names %v", to, ns)
		}
		if b, err := w.read(ctx, "0001.md"); err == nil {
			t.Errorf("%s: read %q", to, b)
		}
		if _, err := w.fingerprint(ctx); err == nil || !w.modTime(ctx, "0001.md").IsZero() {
			t.Errorf("%s: followed", to)
		}
		os.Remove(repo + "/issues")
	}
}
