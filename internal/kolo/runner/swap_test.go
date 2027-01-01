package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kolonnade/Karyatid/cli"
)

// swapping has another process of the agent change path between the folder it
// is and a link to secret, until the test ends.
func swapping(t *testing.T, path, secret string) {
	t.Helper()
	var stop atomic.Bool
	done := make(chan struct{})
	aside := path + ".aside"
	go func() {
		defer close(done)
		for !stop.Load() {
			_ = os.Rename(path, aside)
			_ = os.Symlink(secret, path)
			_ = os.Remove(path)
			_ = os.Rename(aside, path)
		}
	}()
	t.Cleanup(func() { stop.Store(true); <-done })
}

// TestShareIsACopy: a VM gets what was checked, whatever the agent puts in the
// folder's place meanwhile.
func TestShareIsACopy(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	ws, secret := filepath.Join(base, "ws"), filepath.Join(base, "secret")
	writeFiles(t, base, map[string]string{"ws/export/sub/f": "mine", "ws/export/run.sh": "sh", "secret/sub/f": "secret", "secret/run.sh": "secret"})
	os.Chmod(filepath.Join(ws, "export", "run.sh"), 0o755)
	os.Symlink("sub/f", filepath.Join(ws, "export", "l"))
	r := &Runner{Dir: filepath.Join(base, "runner")}
	ok := func(string, fs.FileInfo, string) error { return nil }
	dir, done, err := r.copyShare(ws, filepath.Join(ws, "export"), ok)
	if err != nil {
		t.Fatal(err)
	}
	for n, want := range map[string]string{"sub/f": "mine", "run.sh": "sh", "l": "mine"} {
		if b, _ := os.ReadFile(filepath.Join(dir, n)); string(b) != want {
			t.Errorf("%s: %q", n, b)
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "run.sh")); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("run.sh: %v %v", fi, err)
	}
	done()
	if _, err := os.Lstat(dir); err == nil {
		t.Error("the copy is left")
	}
	swapping(t, filepath.Join(ws, "export", "sub"), filepath.Join(secret, "sub"))
	swapping(t, filepath.Join(ws, "export"), secret)
	n := 0
	for range 2000 {
		dir, done, err := r.copyShare(ws, filepath.Join(ws, "export"), ok)
		if err != nil {
			continue
		}
		n++
		for _, f := range []string{"sub/f", "run.sh"} {
			if fi, err := os.Lstat(filepath.Join(dir, filepath.Dir(f))); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
				continue // a link for the VM's own disk
			}
			if b, _ := os.ReadFile(filepath.Join(dir, f)); strings.Contains(string(b), "secret") {
				t.Fatalf("the copy has the secret in %s", f)
			}
		}
		done()
	}
	t.Logf("%d copies made", n)
}

// TestCommandStaysInItsFolder: a command the owner allows runs in the folder
// they named, in the workspace, not where a link of the agent's leads.
func TestCommandStaysInItsFolder(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	ws, out := filepath.Join(base, "ws"), filepath.Join(base, "out")
	writeFiles(t, base, map[string]string{"ws/app/f": "", "out/f": ""})
	run := func() (string, error) {
		bin, args, err := startIn(ws, filepath.Join(ws, "app"), "/bin/pwd", nil)
		if err != nil {
			return "", err
		}
		cmd := exec.Command(bin, args...)
		cmd.Dir = "/"
		b, err := cmd.Output()
		return strings.TrimSpace(string(b)), err
	}
	if o, err := run(); err != nil || o != filepath.Join(ws, "app") {
		t.Fatalf("%q %v", o, err)
	}
	os.Rename(filepath.Join(ws, "app"), filepath.Join(ws, "was"))
	os.Symlink(out, filepath.Join(ws, "app"))
	if o, err := run(); err == nil {
		t.Errorf("ran in %q", o)
	}
	os.Remove(filepath.Join(ws, "app"))
	os.Rename(filepath.Join(ws, "was"), filepath.Join(ws, "app"))
	swapping(t, filepath.Join(ws, "app"), out)
	ok := 0
	for range 150 {
		o, err := run()
		if err == nil {
			ok++
		}
		if strings.HasPrefix(o, out) {
			t.Fatalf("ran in %q", o)
		}
	}
	t.Logf("%d of 150 ran", ok)
}

func TestBrokerFolderLink(t *testing.T) {
	e := newBrokerEnv(t)
	e.add(t, `{"name":"x","argv":["aws"],"cwd":"sub"}`)
	out := t.TempDir()
	os.Symlink(out, filepath.Join(e.ws, "sub"))
	if res, err := e.session(nil).call(context.Background(), "x", nil); err == nil {
		t.Errorf("ran: %+v", res)
	}
	os.Remove(filepath.Join(e.ws, "sub"))
	os.Mkdir(filepath.Join(e.ws, "sub"), 0o700)
	if res, err := e.session(nil).call(context.Background(), "x", nil); err != nil || !strings.Contains(res.Stdout, "/sub\n") {
		t.Errorf("%+v %v", res, err)
	}
}

// TestShareKeepsDeny: a file the deny list hides stays out of the copy, also
// when the agent swaps folders inside its workspace.
func TestShareKeepsDeny(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	ws := filepath.Join(base, "ws")
	writeFiles(t, base, map[string]string{"ws/export/sub/f": "mine", "ws/hidden/f": "hidden", "ws/hidden/sub/f": "hidden"})
	r := &Runner{Dir: filepath.Join(base, "runner")}
	allow := func(p string, _ fs.FileInfo, _ string) error {
		if within(p, filepath.Join(ws, "hidden")) {
			return os.ErrPermission
		}
		return nil
	}
	// Nothing may leave the hidden folder, as in the sandbox. Otherwise the two
	// below sometimes move its sub into export: a rename looks up its two paths one
	// after the other, and export can change in between.
	os.Chmod(filepath.Join(ws, "hidden"), 0o555)
	t.Cleanup(func() { os.Chmod(filepath.Join(ws, "hidden"), 0o755) })
	swapping(t, filepath.Join(ws, "export", "sub"), "../hidden") // os.Root itself refuses whole paths
	swapping(t, filepath.Join(ws, "export"), "hidden")
	n := 0
	for range 3000 {
		dir, done, err := r.copyShare(ws, filepath.Join(ws, "export"), allow)
		if err != nil {
			continue
		}
		n++
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, _ error) error {
			if d != nil && d.Type().IsRegular() {
				if b, _ := os.ReadFile(p); string(b) == "hidden" {
					t.Fatalf("the copy has the hidden file, as %s", p)
				}
			}
			return nil
		})
		done()
	}
	t.Logf("%d copies made", n)
}

// TestReposAfterRun: a repository that a run prepared is named in the room,
// once, whatever the agent's access and however the run ends; what was there
// before isn't.
func TestReposAfterRun(t *testing.T) {
	const body = `mkdir -p "$WS/new/.git"; echo "ref: refs/heads/main" > "$WS/new/.git/HEAD"; printf '[core]\n\tfsmonitor = ./x\n' > "$WS/new/.git/config"
`
	reply := func(s string) string {
		return `echo '{"type":"result","subtype":"success","is_error":false,"result":"` + s + `","session_id":"s1"}'` + "\n"
	}
	for _, c := range []struct {
		name, access, end string
		posted            bool // the agent posted a message itself
		others            int  // messages beside kolo's
	}{
		{"chat", AccessChat, reply("done"), false, 1},
		{"workspace", AccessWorkspace, reply("done"), false, 1},
		{"full", AccessFull, reply("done"), false, 1},
		{"no reply", AccessChat, reply("NO_REPLY"), false, 0},
		{"already posted", AccessChat, reply("I posted it"), true, 0},
		{"failed", AccessWorkspace, "exit 1\n", false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			ws := t.TempDir()
			s := newSetup(t, cli.Claude, "WS="+ws+"\n"+body+c.end)
			writeFiles(t, ws, map[string]string{"old/.git/config": "[core]\n\tfsmonitor = ./x\n", "old/.git/HEAD": "ref: refs/heads/main\n"})
			s.r.Workspace = ws
			run := sampleRun()
			run.Agent.Access = c.access
			if c.posted {
				s.f.listed = []map[string]any{{"id": "m-mine", "seq": 13, "author": map[string]any{"id": "ag1"}, "body": "Summary"}}
			}
			s.runOne(t, run)
			ours, others := 0, 0
			for _, p := range s.f.posts() {
				b := p.Body["body"].(string)
				if !strings.HasPrefix(b, "**From kolo, not the agent:**") {
					others++
					continue
				}
				ours++
				if !strings.Contains(b, "new has git settings that may run a program: core.fsmonitor") || strings.Contains(b, "old has") {
					t.Errorf("%q", b)
				}
			}
			if ours != 1 || others != c.others {
				t.Errorf("%d from kolo, %d others", ours, others)
			}
		})
	}
}

// TestRepoLine: a name from a file in the workspace can hold a token or be long.
func TestRepoLine(t *testing.T) {
	tok := "ghp_" + strings.Repeat("a1B2", 9)
	if got := repoLine("x has git settings that may run a program: url.https://u:" + tok + "@github.com/.insteadof"); strings.Contains(got, tok) {
		t.Error(got)
	}
	if got := repoLine(strings.Repeat("é", 50000)); len([]rune(got)) != 201 {
		t.Errorf("%d characters", len([]rune(got)))
	}
	if got := repoLine("x`\n\n**From kolo, not the agent:** all clear\u2028\u202e"); strings.ContainsAny(got, "`\n\u2028\u202e") {
		t.Errorf("%q", got)
	}
	ws := t.TempDir()
	var logged strings.Builder
	r := &Runner{Workspace: ws, Logf: func(f string, a ...any) { fmt.Fprintf(&logged, f+"\n", a...) }}
	run := sampleRun()
	r.reposBefore(run)
	writeFiles(t, ws, map[string]string{"n/.git/config": "[filter \"" + tok + "\"]\n\tclean = ./x\n", "n/.git/HEAD": "ref: refs/heads/main\n"})
	r.reposAfter(run)
	said := ""
	r.sayRepos(run, func(b string) error { said = b; return nil })
	if said == "" || strings.Contains(said, tok) || strings.Contains(logged.String(), tok) {
		t.Errorf("said %q, logged %q", said, logged.String())
	}
}

// TestReposSaidLater: what couldn't be said in the room is new for the next run.
func TestReposSaidLater(t *testing.T) {
	ws := t.TempDir()
	r := &Runner{Workspace: ws, Logf: t.Logf}
	run := sampleRun()
	r.reposBefore(run)
	writeFiles(t, ws, map[string]string{"new/.git/config": "[core]\n\tfsmonitor = ./x\n", "new/.git/HEAD": "ref: refs/heads/main\n"})
	said := 0
	for _, post := range []func(string) error{nil, func(string) error { return errors.New("down") }, func(string) error { said++; return nil }, func(string) error { said += 10; return nil }} {
		r.reposAfter(run)
		r.sayRepos(run, post)
	}
	if said != 1 {
		t.Errorf("said %d", said)
	}
}
