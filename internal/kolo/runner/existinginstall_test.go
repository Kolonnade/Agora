//go:build unix

package runner

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Karyatid/confine"
)

// During an update the old kolo's worker finishes its runs beside the new
// one, so both must use flock on the same files (0040, 0199). This test
// takes each lock the way the old kolo did.
func TestLocksExcludeAnOlderKolo(t *testing.T) {
	flock := func(path string, dir bool) func() {
		t.Helper()
		mode := os.O_RDWR | os.O_CREATE
		if dir {
			mode = os.O_RDONLY
		}
		f, err := os.OpenFile(path, mode, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		return func() { f.Close() }
	}
	dir := t.TempDir()
	remote := "git.example/o/r"
	trees := filepath.Join(dir, "worktrees", repoID(remote))
	if err := os.MkdirAll(trees, 0o700); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Dir: dir}
	s := &State{Path: filepath.Join(dir, "state.json")}
	ix := &taskIndex{Path: filepath.Join(dir, "task-files.json")}
	status := filepath.Join(dir, "status.json")
	for lock, use := range map[string]func(){
		filepath.Join(dir, "state.json.lock"):      func() { _ = s.locked(func() error { return nil }) },
		filepath.Join(dir, "task-files.json.lock"): func() { ix.read() },
		filepath.Join(trees, ".merge.lock"):        func() { r.repoLock(remote)() },
		filepath.Join(dir, "status.json.lock"): func() {
			if unlock, err := HoldStatusLock(status); err != nil {
				t.Error(err)
			} else {
				unlock()
			}
		},
	} {
		release := flock(lock, false)
		done := make(chan struct{})
		go func() { use(); close(done) }()
		select {
		case <-done:
			t.Errorf("%s: did not wait for the older kolo", lock)
		case <-time.After(100 * time.Millisecond):
		}
		release()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: still locked", lock)
		}
	}

	// A folder an older worker's run holds is not removed.
	files := filepath.Join(dir, "task-1", "files")
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	release := flock(files, true)
	if removeTaskFolder(ix, filepath.Dir(files)) {
		t.Error("removed a folder in use")
	}
	release()
	if !removeTaskFolder(ix, filepath.Dir(files)) {
		t.Error("kept a free folder")
	}
}

// The sandbox closes kolo's configuration folder by its place in the home
// folder. It must be the folder config uses.
func TestSandboxHidesConfigFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("KOLO_KEYSTORE", "file")
	st, err := config.Open()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(&config.File{}); err != nil {
		t.Fatal(err)
	}
	if err := st.Keys.Set("work", "agora_AAAAAAAAAAAAAAAA"); err != nil {
		t.Fatal(err)
	}
	if err := config.MCPKeyStore(st.Dir).Set("mcp-mail", "example-key"); err != nil {
		t.Fatal(err)
	}
	hidden := func(p string) bool {
		for _, d := range AlwaysDeny() {
			if strings.HasPrefix(p, filepath.Join(home, d)+"/") {
				return true
			}
		}
		return false
	}
	n := 0
	err = filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
			if !hidden(p) {
				t.Errorf("%s is not in a folder the sandbox closes", p)
			}
		}
		return err
	})
	if err != nil || n != 3 {
		t.Errorf("%d files, want config.json, credentials.json and mcp-keys.json: %v", n, err)
	}
	// Wherever the folder is, the MCP servers' keys are hidden by path.
	r := &Runner{MCPKeysFile: config.MCPKeysFile(st.Dir)}
	j := &confine.Jail{}
	r.brokerJail(j, nil)
	if _, err := os.Stat(r.MCPKeysFile); err != nil || len(j.Hide) != 1 || j.Hide[0] != r.MCPKeysFile {
		t.Errorf("hides %q, not %s (%v)", j.Hide, r.MCPKeysFile, err)
	}
}
