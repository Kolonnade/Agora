package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/confine"

	"github.com/Kolonnade/Agora/internal/gitstatus"
)

// The runner starts git only in a checkout that the owner named: one that it
// finds in the workspace may be an agent's, and name programs (1.2.3).
func TestOwnerCheckout(t *testing.T) {
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	const url, remote = "https://github.com/acme/demo.git", "github.com/acme/demo"
	mk := func(name string) string {
		d := filepath.Join(ws, name)
		makeRepo(t, d, url)
		return d
	}
	own, brought := mk("proj"), mk("0")
	r := &Runner{Dir: t.TempDir(), Home: "/none", Workspace: ws, Logf: testLogf(t)}
	if d := r.OwnerCheckout("elliot", remote); d != "" {
		t.Errorf("took %s, which nobody named", d)
	}
	if d := r.CheckoutFor("elliot", remote); d != brought {
		t.Errorf("for reading in the sandbox: %q", d)
	}
	r.RepoPaths = map[string]string{remote: own}
	if d := r.OwnerCheckout("elliot", remote); d != own {
		t.Errorf("the named one: %q", d)
	}
	r.RepoPathsFor = map[string]map[string]string{"elliot": {remote: ws + "/none"}}
	if d := r.OwnerCheckout("elliot", remote); d != "" {
		t.Errorf("a wrong setting fell back to %q", d)
	}
	r.RepoPathsFor, r.RepoPaths = nil, nil
	run := &Run{TaskID: "t1", Agent: Agent{Handle: "elliot"}, Pipeline: &RunPipeline{Repo: &RunRepo{Remote: remote}}}
	if _, _, err := r.taskWorktree(context.Background(), run); err == nil || !strings.Contains(err.Error(), "--repo-path "+remote+"=") {
		t.Errorf("a task in a checkout nobody named: %v", err)
	}
}

// A status in the sandbox follows the owner's own git settings, wherever their
// files are: what the owner ignores isn't named in a room.
func TestCollectGitGlobalIgnore(t *testing.T) {
	outer, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Skip(err)
	}
	base, err := os.MkdirTemp(must(os.UserHomeDir()), ".kolo-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	base, _ = filepath.EvalSymlinks(base)
	home, repo := base+"/home", base+"/repo"
	for p, s := range map[string]string{
		home + "/.gitconfig":        "[core]\n\texcludesFile = ~/.gitignore_global\n[include]\n\tpath = more/extra\n[user]\n\tname = x\n\temail = x@x\n",
		home + "/more/extra":        "[core]\n\tattributesFile = ~/attrs\n",
		home + "/attrs":             "",
		home + "/.gitignore_global": "*.private\n",
	} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(s), 0o600)
	}
	makeRepo(t, repo, "https://github.com/acme/demo.git")
	os.WriteFile(repo+"/notes.private", []byte("x"), 0o600)
	os.WriteFile(repo+"/shown.txt", []byte("x"), 0o600)
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", "")
	os.Unsetenv("GIT_CONFIG_GLOBAL")
	s := CollectGit(context.Background(), outer, home, repo, gitstatus.Options{Timeout: 20e9})
	names := ""
	for _, f := range s.Files {
		names += f.Path + " "
	}
	if s.Unavailable != "" || !strings.Contains(names, "shown.txt") || strings.Contains(names, "private") {
		t.Errorf("%q, files %s", s.Unavailable, names)
	}
}

func must(s string, err error) string {
	if err != nil {
		panic(err)
	}
	return s
}

// A folder goes to a VM only by its name on the disk, which the deny list is
// asked about, and never from the owner's own sessions (1.2.3).
func TestShareOtherNames(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	ws := filepath.Join(base, "ws")
	for _, p := range []string{"secrets/a", ".aws/a", "ordner-ä/a", "ok/a"} {
		os.MkdirAll(filepath.Dir(filepath.Join(ws, p)), 0o755)
		os.WriteFile(filepath.Join(ws, p), []byte("HIDDEN"), 0o600)
	}
	r := &Runner{Dir: filepath.Join(base, "dir"), Home: base + "/home", Logf: testLogf(t)}
	g := &vmRun{g: &vmGate{r: r}, roots: []string{ws, "/tmp", realPath("/tmp")},
		names: func() (deny, base confine.Globs) {
			return confine.NewGlobs(confine.DenyPatterns(ws, r.Home, append(confine.DefaultWorkspaceDeny(), "**/ordner-ä/**"))), nil
		}}
	temp := confine.OwnerTemp(nil)[0]
	mine := false
	if _, err := os.Lstat(temp); err != nil {
		mine = os.Mkdir(temp, 0o700) == nil
	}
	in, err := os.MkdirTemp(temp, "kolo-test-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() {
		os.RemoveAll(in)
		if mine {
			os.Remove(temp)
		}
	})
	for _, p := range []string{"secrets", "SECRETS", "ſecrets", ".aws", ".awſ", "ordner-ä", "ordner-a\u0308", "ORDNER-Ä"} {
		if spec, done, err := g.share(filepath.Join(ws, p)); err == nil {
			done()
			t.Errorf("shared %s as %s", p, spec)
		}
	}
	if spec, done, err := g.share(in); err == nil {
		done()
		t.Errorf("shared the owner's session folder as %s", spec)
	}
	_, done, err := g.share(filepath.Join(ws, "ok"))
	if err != nil {
		t.Fatal(err)
	}
	done()
}
