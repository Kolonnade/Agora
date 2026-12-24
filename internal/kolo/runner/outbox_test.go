package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/cli"
)

func uploadedNames(s *setup) []string {
	var out []string
	for _, r := range s.f.requests() {
		if r.Method == "POST" && strings.HasSuffix(r.Path, "/assets") {
			n, _ := r.Body["filename"].(string)
			out = append(out, n)
		}
	}
	return out
}

// The agent can write in its scratch folder, so what it left at outbox,
// outbox/sent and outbox/blocked may be a symlink (0256). The runner acts
// outside the sandbox and must never follow one.
func TestOutboxLinksAreNotFollowed(t *testing.T) {
	done := `
echo '{"type":"result","is_error":false,"result":"Done.","session_id":"s"}'`
	t.Run("sent and blocked", func(t *testing.T) {
		out := t.TempDir()
		s := newSetup(t, cli.Claude, `mkdir -p outbox
ln -s "`+out+`" outbox/sent
ln -s "`+out+`" outbox/blocked
printf 'x' > outbox/tool.sh
printf 'x' > outbox/prod.env`+done)
		if fin := s.runOne(t, sampleRun()); fin["status"] != "done" {
			t.Fatalf("finish %v", fin)
		}
		if ents, _ := os.ReadDir(out); len(ents) != 0 {
			t.Errorf("the runner moved %v outside the scratch folder", ents)
		}
		work := filepath.Join(s.dir, "elliot", "studio", "outbox")
		for _, f := range []string{"sent/tool.sh", "blocked/prod.env"} {
			if _, err := os.Stat(filepath.Join(work, f)); err != nil {
				t.Errorf("%s: %v", f, err)
			}
		}
	})
	t.Run("outbox", func(t *testing.T) {
		out := t.TempDir()
		if err := os.WriteFile(filepath.Join(out, "private.txt"), []byte("mine"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(out, 0o755); err != nil {
			t.Fatal(err)
		}
		s := newSetup(t, cli.Claude, `rm -rf outbox; ln -s "`+out+`" outbox`+done)
		s.runOne(t, sampleRun())
		if n := uploadedNames(s); len(n) != 0 {
			t.Errorf("uploaded %v from outside the outbox", n)
		}
		run2 := sampleRun()
		run2.ID = "run-2"
		s.runOne(t, run2)
		if n := uploadedNames(s); len(n) != 0 {
			t.Errorf("the next run uploaded %v", n)
		}
		if _, err := os.Stat(filepath.Join(out, "private.txt")); err != nil {
			t.Error("the file was moved away")
		}
		if fi, _ := os.Stat(out); fi.Mode().Perm() != 0o755 {
			t.Errorf("the folder outside now has mode %v", fi.Mode().Perm())
		}
	})
}

// upload_file reads only from the run's folders. A folder in the agent's
// scratch that it replaced by a link must not make the link's target one.
func TestUploadRootsIgnoreTheAgentsLinks(t *testing.T) {
	work, ws, out := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "notes.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"outbox", "ag_1", "wt-main"} {
		if err := os.Symlink(out, filepath.Join(work, n)); err != nil {
			t.Fatal(err)
		}
	}
	run := &Run{ws: &Workspace{Dir: ws, Scratch: work, Outbox: filepath.Join(work, "outbox")},
		filesDir: filepath.Join(work, "ag_1"), startDir: filepath.Join(work, "wt-main")}
	for _, n := range []string{"outbox", "ag_1", "wt-main"} {
		if f, _, err := openUpload(filepath.Join(work, n, "notes.txt"), "", uploadRoots(run), nil); err == nil {
			f.Close()
			t.Errorf("%s: a file outside the run's folders was opened", n)
		}
	}
	// The run's own files still open, also through a link inside them.
	os.WriteFile(filepath.Join(ws, "a.txt"), []byte("a"), 0o600)
	os.Symlink("a.txt", filepath.Join(ws, "b.txt"))
	for _, n := range []string{"a.txt", "b.txt"} {
		f, size, err := openUpload(n, ws, uploadRoots(run), nil)
		if err != nil || size != 1 {
			t.Errorf("%s: %d %v", n, size, err)
			continue
		}
		f.Close()
	}
}

// generate_image saves through the folder's handle.
func TestSaveNewStaysInTheFolder(t *testing.T) {
	work, out := t.TempDir(), t.TempDir()
	if err := os.Symlink(out, filepath.Join(work, "outbox")); err != nil {
		t.Fatal(err)
	}
	ob, err := openOutbox(filepath.Join(work, "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	defer ob.Close()
	if n, err := saveNew(ob, "cat", ".png", []byte("x")); err != nil || n != "cat.png" {
		t.Fatal(n, err)
	}
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("written outside: %v", ents)
	}
	if n, err := saveNew(ob, "cat", ".png", []byte("y")); err != nil || n != "cat-v2.png" {
		t.Error(n, err)
	}
}

// A large text file with a secret is refused, a clean one sent whole.
func TestRedactedBodyLarge(t *testing.T) {
	big := strings.Repeat("some text\n", maxRedactSize/10+100)
	if _, n, _, err := redactedBody(strings.NewReader(big), int64(len(big))); err != nil || n != int64(len(big)) {
		t.Errorf("%d %v", n, err)
	}
	if _, _, _, err := redactedBody(strings.NewReader("AKIAIOSFODNN7EXAMPLE\n"+big), int64(len(big))); err == nil {
		t.Error("a large file with a key was accepted")
	}
}

// The Tart gateway's folder in the scratch folder is made anew.
func TestVMGateFolderIsNew(t *testing.T) {
	work, out := t.TempDir(), t.TempDir()
	bin := filepath.Join(work, ".kolo-vm-live-x")
	if err := os.Symlink(out, bin); err != nil {
		t.Fatal(err)
	}
	g, err := (&Runner{}).newVMGate(bin, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("written outside: %v", ents)
	}
	if fi, err := os.Lstat(filepath.Join(bin, "tart")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("no tart command: %v", err)
	}
}
