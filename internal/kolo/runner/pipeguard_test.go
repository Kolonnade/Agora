package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/confine"

	"github.com/Kolonnade/Agora/internal/gitstatus"
)

// evilSub puts a repository with a program in its settings at dir/sub, and in
// dir's index as a submodule.
func evilSub(t *testing.T, dir, mark string) {
	t.Helper()
	sub := filepath.Join(dir, "sub")
	os.MkdirAll(sub, 0o755)
	gitT(t, sub, "init", "-q", "-b", "main")
	os.WriteFile(sub+"/f", []byte("one\n"), 0o644)
	gitT(t, sub, "add", "f")
	gitT(t, sub, "commit", "-qm", "x")
	gitT(t, sub, "config", "filter.x.clean", "touch "+mark+"; cat")
	os.WriteFile(sub+"/.git/info/attributes", []byte("* filter=x\n"), 0o644)
	os.WriteFile(sub+"/f", []byte("two\n"), 0o644)
	gitT(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+gitT(t, sub, "rev-parse", "HEAD")+",sub")
}

// A merge runs git in the owner's checkout only, and never in a submodule.
func TestAdvanceMainRunsNoProgram(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	ctx := context.Background()
	r := &Runner{Dir: tmp + "/runner", Home: tmp, Logf: testLogf(t)}
	setup := func(name string) (own, old, head string) {
		own = filepath.Join(tmp, name)
		makeRepo(t, own, "https://github.com/acme/demo.git")
		old = gitT(t, own, "rev-parse", "HEAD")
		gitT(t, own, "commit", "-q", "--allow-empty", "-m", "next")
		head = gitT(t, own, "rev-parse", "HEAD")
		gitT(t, own, "reset", "-q", "--hard", old)
		return own, old, head
	}
	mark := tmp + "/ran"
	ran := func(what string) {
		t.Helper()
		if _, err := os.Stat(mark); err == nil {
			t.Errorf("%s: a program ran", what)
			os.Remove(mark)
		}
	}

	own, old, head := setup("a")
	gitT(t, own, "worktree", "add", "-q", "--force", tmp+"/a-evil", "main")
	evilSub(t, tmp+"/a-evil", mark)
	os.Remove(mark)
	if err := r.advanceMain(ctx, own, "main", old, head); err != nil {
		t.Errorf("another worktree with main stopped the merge: %v", err)
	}
	ran("another worktree")
	if got := gitT(t, own, "rev-parse", "HEAD"); got != head {
		t.Errorf("the checkout is at %s", got)
	}

	own, old, head = setup("b")
	gitT(t, own, "switch", "-q", "--detach")
	gitT(t, own, "worktree", "add", "-q", tmp+"/b-evil", "main")
	evilSub(t, tmp+"/b-evil", mark)
	os.Remove(mark)
	if err := r.advanceMain(ctx, own, "main", old, head); err == nil || !strings.Contains(err.Error(), "b-evil") {
		t.Errorf("main only in another worktree: %v", err)
	}
	ran("only another worktree")

	own, old, head = setup("c")
	evilSub(t, own, mark)
	os.Remove(mark)
	_ = r.advanceMain(ctx, own, "main", old, head)
	ran("the checkout itself")
}

// A fetch doesn't follow a submodule into a repository that an agent brought.
func TestFetchLeavesSubmodules(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	ctx := context.Background()
	mark := tmp + "/ran"
	r := &Runner{Dir: tmp + "/runner", Home: tmp, Logf: testLogf(t)}
	lib, up, own := tmp+"/lib", tmp+"/up", tmp+"/own"
	makeRepo(t, lib, "https://github.com/acme/lib.git")
	makeRepo(t, up, "https://github.com/acme/demo.git")
	gitT(t, up, "-c", "protocol.file.allow=always", "submodule", "add", "-q", lib, "sub")
	gitT(t, up, "commit", "-qm", "sub")
	gitT(t, tmp, "clone", "-q", up, own)
	gitT(t, lib, "commit", "-q", "--allow-empty", "-m", "new")
	gitT(t, up+"/sub", "-c", "protocol.file.allow=always", "pull", "-q", "origin", "main")
	gitT(t, up, "commit", "-qam", "sub moved")
	// The agent's own repository where the submodule belongs.
	sub := own + "/sub"
	os.MkdirAll(sub, 0o755)
	gitT(t, sub, "init", "-q", "-b", "main")
	gitT(t, sub, "remote", "add", "origin", lib)
	gitT(t, sub, "config", "remote.origin.uploadpack", "touch "+mark+"; git-upload-pack")
	gitT(t, own, "config", "submodule.sub.url", lib)
	gitT(t, own, "config", "submodule.sub.active", "true")
	if _, err := r.fetchMoved(ctx, own, "origin", "main", "t1"); err != nil {
		t.Error(err)
	}
	fetchForWorktree = true
	defer func() { fetchForWorktree = false }()
	gitT(t, own, "update-ref", "refs/remotes/origin/main", "HEAD~0")
	run := sampleRun()
	run.Repo = &RunRepo{Remote: "github.com/acme/demo", Branch: "main"}
	work := tmp + "/work"
	os.MkdirAll(work, 0o755)
	if _, err := r.chatWorktree(ctx, run, own, work); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a program of the agent's repository ran")
	}
}

// The branch of a task comes from the coder's own commits: its worktree can't
// lead git to another repository of the owner's.
func TestFetchTaskStaysInTheWorktree(t *testing.T) {
	b := newBring(t)
	ctx := context.Background()
	priv := b.tmp + "/private"
	makeRepo(t, priv, "https://github.com/acme/private.git")
	gitT(t, priv, "commit", "-q", "--allow-empty", "-m", "private")
	secret := gitT(t, priv, "rev-parse", "HEAD")
	for _, outer := range []string{b.outer, ""} {
		b.r.Outer = outer
		mk := func(name string) (string, *TaskJob) {
			wt := b.tmp + "/" + name
			os.RemoveAll(wt)
			gitT(t, b.tmp, "clone", "-q", "--shared", b.own, wt)
			gitT(t, wt, "switch", "-qc", "agora/x")
			j := &TaskJob{Branch: "agora/x", Base: "main"}
			j.Task.ID = "11111111-" + name
			return wt, j
		}
		wt, j := mk("ok")
		if sha, err := b.r.fetchTask(ctx, b.own, wt, j); err != nil || sha != gitT(t, b.own, "rev-parse", "main") {
			t.Errorf("no commits yet: %q %v", sha, err)
		}
		gitT(t, wt, "commit", "-q", "--allow-empty", "-m", "work")
		if sha, err := b.r.fetchTask(ctx, b.own, wt, j); err != nil || sha != gitT(t, wt, "rev-parse", "HEAD") {
			t.Errorf("the coder's commit: %q %v", sha, err)
		}
		for name, evil := range map[string]func(wt string){
			"alternates": func(wt string) {
				f, _ := os.OpenFile(wt+"/.git/objects/info/alternates", os.O_APPEND|os.O_WRONLY, 0)
				f.WriteString(priv + "/.git/objects\n")
				f.Close()
				os.WriteFile(wt+"/.git/refs/heads/agora/x", []byte(secret+"\n"), 0o644)
			},
			"far down the list": func(wt string) {
				f, _ := os.OpenFile(wt+"/.git/objects/info/alternates", os.O_APPEND|os.O_WRONLY, 0)
				f.WriteString(strings.Repeat("\n", 70<<10) + priv + "/.git/objects\n")
				f.Close()
				os.WriteFile(wt+"/.git/refs/heads/agora/x", []byte(secret+"\n"), 0o644)
			},
			"links": func(wt string) {
				os.RemoveAll(wt + "/.git/objects")
				os.Symlink(priv+"/.git/objects", wt+"/.git/objects")
				os.Remove(wt + "/.git/refs/heads/agora/x")
				os.Symlink(priv+"/.git/refs/heads/main", wt+"/.git/refs/heads/agora/x")
			},
			"commondir": func(wt string) {
				os.WriteFile(wt+"/.git/commondir", []byte(priv+"/.git\n"), 0o644)
				os.WriteFile(wt+"/.git/HEAD", []byte("ref: refs/heads/main\n"), 0o644)
				gitT(t, priv, "branch", "-f", "agora/x", "main")
			},
		} {
			wt, j := mk("evil")
			evil(wt)
			sha, err := b.r.fetchTask(ctx, b.own, wt, j)
			if err == nil {
				t.Errorf("%s (sandbox %v): took %s", name, outer != "", sha)
			}
			if _, err := b.r.gitRun(ctx, b.own, "cat-file", "-e", secret); err == nil {
				t.Fatalf("%s (sandbox %v): the private commit is in the checkout", name, outer != "")
			}
		}
	}
}

// Without the sandbox, the status refuses a repository that takes objects or
// refs from elsewhere.
func TestStatusWithoutSandbox(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	repo, priv := tmp+"/repo", tmp+"/private"
	makeRepo(t, repo, "https://github.com/acme/demo.git")
	makeRepo(t, priv, "https://github.com/acme/private.git")
	if s := gitstatus.Collect(context.Background(), repo, gitstatus.Options{}); s.Unavailable != "" {
		t.Fatal(s.Unavailable)
	}
	alt := repo + "/.git/objects/info/alternates"
	os.WriteFile(alt, []byte(priv+"/.git/objects\n"), 0o644)
	if s := gitstatus.Collect(context.Background(), repo, gitstatus.Options{}); s.Unavailable == "" {
		t.Error("read objects of another repository")
	}
	os.Remove(alt)
	cfg, _ := os.ReadFile(repo + "/.git/config")
	os.WriteFile(repo+"/.git/config", []byte(strings.Replace(string(cfg), "repositoryformatversion = 0", "repositoryformatversion = 1", 1)+"[extensions]\n\trefStorage = files://"+priv+"/.git\n"), 0o644)
	if s := gitstatus.Collect(context.Background(), repo, gitstatus.Options{}); s.Unavailable == "" {
		t.Error("read refs of another repository")
	}
}

// The ways the owner can keep the ignore file, and settings that name none.
func TestCollectGitIgnoreFiles(t *testing.T) {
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
	os.Unsetenv("GIT_CONFIG_GLOBAL")
	put := func(p, s string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, set := range map[string]func(home string){
		"a linked ignore file": func(home string) {
			put(home+"/dotfiles/ignore", "*.private\n")
			os.MkdirAll(home+"/.config/git", 0o755)
			os.Symlink(home+"/dotfiles/ignore", home+"/.config/git/ignore")
		},
		"XDG_CONFIG_HOME": func(home string) {
			t.Setenv("XDG_CONFIG_HOME", home+"/xdg")
			put(home+"/xdg/git/ignore", "*.private\n")
		},
		"a condition": func(home string) {
			put(home+"/.gitconfig", "[includeIf \"gitdir:"+home+"-repo/\"]\n\tpath = work\n")
			put(home+"/work", "[core]\n\texcludesFile = "+home+"/ignored\n")
			put(home+"/ignored", "*.private\n")
		},
	} {
		t.Setenv("XDG_CONFIG_HOME", "")
		os.Unsetenv("XDG_CONFIG_HOME")
		home := base + "/" + strings.ReplaceAll(name, " ", "-")
		repo := home + "-repo"
		os.MkdirAll(home, 0o755)
		makeRepo(t, repo, "https://github.com/acme/demo.git")
		put(repo+"/notes.private", "x")
		put(repo+"/shown.txt", "x")
		t.Setenv("HOME", home)
		set(home)
		s := CollectGit(context.Background(), outer, home, repo, gitstatus.Options{Timeout: 20e9})
		if s.Unavailable != "" || len(s.Files) != 1 || s.Files[0].Path != "shown.txt" {
			t.Errorf("%s: %q %v", name, s.Unavailable, s.Files)
		}
	}
	// A setting that names nothing, or a folder, opens nothing.
	home, repo := base+"/empty", base+"/a-condition-repo"
	put(home+"/.gitconfig", "[core]\n\texcludesFile =\n\tattributesFile = \"\"\n")
	put(home+"/private", "x")
	out := t.TempDir()
	if err := statusSettings(context.Background(), home, out, []string{"GIT_DIR=" + repo + "/.git"}); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(out); len(es) != 1 {
		t.Errorf("empty settings give %v", es)
	}
	put(home+"/.gitconfig", "[core]\n\texcludesFile = "+home+"\n")
	if err := statusSettings(context.Background(), home, t.TempDir(), []string{"GIT_DIR=" + repo + "/.git"}); err == nil {
		t.Error("a folder was taken for an ignore file")
	}
}

// What the deny list names doesn't go to a VM from other folders either.
func TestShareDenyOutsideWorkspace(t *testing.T) {
	base, _ := filepath.EvalSymlinks(t.TempDir())
	ws := &Workspace{Dir: base + "/ws", Scratch: base + "/scratch", Shared: true}
	for _, d := range []string{ws.Dir, ws.Scratch + "/x/.aws", ws.Scratch + "/ok"} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(ws.Scratch+"/x/.aws/config", []byte("HIDDEN"), 0o600)
	r := &Runner{Dir: base + "/dir", Home: base + "/home", Logf: testLogf(t), Environ: []string{"TMPDIR=" + base + "/tmp"}}
	ws.Deny = confine.DenyPatterns(ws.Dir, r.Home, confine.DefaultWorkspaceDeny())
	g := &vmGate{r: r}
	g.ctx, g.cancel = context.WithCancel(context.Background())
	defer g.cancel()
	g.Bind(nil, &Run{}, ws)
	for _, p := range []string{"/x", "/x/.aws"} {
		if spec, done, err := g.cur.share(ws.Scratch + p); err == nil {
			done()
			t.Errorf("shared %s as %s", p, spec)
		}
	}
	_, done, err := g.cur.share(ws.Scratch + "/ok")
	if err != nil {
		t.Fatal(err)
	}
	done()
}

// Another agent's checkout is the owner's too.
func TestOwnerCheckoutsOfOtherAgents(t *testing.T) {
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	os.Mkdir(ws+"/app", 0o755)
	r := &Runner{Home: "/none", RepoPathsFor: map[string]map[string]string{"elliot": {"github.com/acme/app": ws + "/app"}}}
	if got := r.ownerCheckouts(&Run{Agent: Agent{Handle: "miles"}}, &Workspace{Dir: ws, Shared: true}); !slices.Equal(got, []string{ws + "/app"}) {
		t.Errorf("got %v", got)
	}
}
