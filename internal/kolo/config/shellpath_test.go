package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The folders of a terminal's PATH are saved and merged after the service's
// own PATH: relative, missing, temporary and world-writable folders are
// left out (0066).
func TestShellPath(t *testing.T) {
	home := t.TempDir()
	// t.TempDir is under the temp folder, which ShellPathDirs skips; use a
	// folder in the module instead.
	base, err := os.MkdirTemp(".", "shellpath-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	base, _ = filepath.Abs(base)
	oc := filepath.Join(base, ".opencode", "bin")
	ww := filepath.Join(base, "open")
	for _, d := range []string{oc, ww} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(ww, 0o777); err != nil {
		t.Fatal(err)
	}
	path := strings.Join([]string{"/usr/bin", oc, "relative/bin", filepath.Join(base, "missing"), ww, home, "/usr/bin"}, string(filepath.ListSeparator))
	got := ShellPathDirs(path)
	if want := []string{"/usr/bin", oc}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ShellPathDirs = %v, want %v", got, want)
	}

	dir := filepath.Join(base, "cfg")
	if err := SaveShellPath(dir, path); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, shellPathFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("saved file: %v %v", fi, err)
	}
	loaded := LoadShellPath(dir)
	if strings.Join(loaded, ",") != "/usr/bin,"+oc {
		t.Fatalf("LoadShellPath = %v", loaded)
	}
	merged := MergePath("/opt/svc:/usr/bin", loaded)
	if merged != "/opt/svc:/usr/bin:"+oc {
		t.Errorf("MergePath = %q", merged)
	}
	env := WithPath([]string{"HOME=/h", "PATH=/x"}, merged)
	if strings.Join(env, " ") != "HOME=/h PATH="+merged {
		t.Errorf("WithPath = %v", env)
	}
}
