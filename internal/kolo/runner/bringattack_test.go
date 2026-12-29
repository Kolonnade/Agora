package runner

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// gitIn runs git in dir with in as its input.
func gitIn(t *testing.T, dir, in string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@x"}, args...)...)
	c.Dir, c.Stdin = dir, strings.NewReader(in)
	return strings.TrimSpace(output(t, c))
}

const fixBranch = "agent/elliot/fix"

// bring takes the clone's branch at id over, as fetchTask does with base.
func (b *bringSetup) bring(t *testing.T, id, base string) (string, error) {
	t.Helper()
	os.WriteFile(b.clone+"/.git/refs/heads/"+fixBranch, []byte(id+"\n"), 0o644)
	out := b.out(t)
	if err := makeBundle(context.Background(), b.outer, b.r.Home, b.clone, fixBranch, out, []string{base}, nil); err != nil {
		t.Fatal(err)
	}
	return b.r.readBundle(context.Background(), b.own, out, fixBranch, "refs/agora/x", base)
}

// What a bundle says about itself is the agent's word: it can't raise the limit,
// and commits that the branch doesn't lead to don't come over.
func TestBundleCantHideCommits(t *testing.T) {
	b := newBring(t)
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	blob := gitIn(t, b.clone, strings.Repeat("x", 1<<20), "hash-object", "-w", "--stdin")
	var l strings.Builder
	for i := range 6000 { // 6 GB
		fmt.Fprintf(&l, "100644 blob %s\tf%d\n", blob, i)
	}
	big := gitIn(t, b.clone, "", "commit-tree", "-m", "big", "-p", main, gitIn(t, b.clone, l.String(), "mktree"))
	small := gitIn(t, b.clone, "", "commit-tree", "-m", "small", "-p", main, "HEAD^{tree}")
	child := gitIn(t, b.clone, "", "commit-tree", "-m", "child", "-p", big, gitIn(t, b.clone, l.String()+"100644 blob "+blob+"\tone more\n", "mktree"))
	before := b.state(t) + objectFiles(t, b.own)
	grafts := b.clone + "/.git/info/grafts"
	os.MkdirAll(filepath.Dir(grafts), 0o755)

	// The clone says that the big commit is one of main's: it isn't in the bundle's
	// commits then, but among those that it builds on.
	os.WriteFile(grafts, []byte(main+" "+big+"\n"), 0o644)
	if c, err := b.bring(t, child, main); err == nil || !strings.Contains(err.Error(), "build on others") {
		t.Errorf("a commit on one that the checkout doesn't have was taken: %s", c)
	} else {
		t.Log(err)
	}
	if s := b.state(t) + objectFiles(t, b.own); s != before {
		t.Error("the checkout changed")
	}

	// The clone gives the small commit the big one as a second parent.
	os.WriteFile(grafts, []byte(small+" "+main+" "+big+"\n"), 0o644)
	c, err := b.bring(t, small, main)
	if err != nil || c != small {
		t.Fatalf("%s %v", c, err)
	}
	if err := exec.Command("git", "-C", b.own, "cat-file", "-e", big).Run(); err == nil {
		t.Error("a commit that the branch doesn't lead to came along")
	}
	if err := exec.Command("git", "-C", b.own, "cat-file", "-e", small+"^{tree}").Run(); err != nil {
		t.Error("the branch isn't whole")
	}

	// The big commit is in the checkout, but none of the owner's branches lead to
	// it: it still doesn't say how much is usual.
	os.Remove(grafts)
	gitT(t, b.clone, "update-ref", "refs/heads/big", big)
	gitT(t, b.own, "fetch", "-q", b.clone, "refs/heads/big:refs/heads/big")
	gitT(t, b.own, "update-ref", "-d", "refs/heads/big")
	os.WriteFile(grafts, []byte(main+" "+big+"\n"), 0o644)
	if c, err := b.bring(t, child, main); err == nil || !strings.Contains(err.Error(), "build on others") {
		t.Errorf("a commit on one that no branch of the owner's has was taken: %s", c)
	} else {
		t.Log(err)
	}
}

// Folders take space too, and a branch is a commit.
func TestReadBundleRefusesShapes(t *testing.T) {
	b := newBring(t)
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	blob := gitIn(t, b.clone, "x", "hash-object", "-w", "--stdin")
	tree := gitIn(t, b.clone, "100644 blob "+blob+"\tf\n", "mktree")
	for range 400 {
		tree = gitIn(t, b.clone, "040000 tree "+tree+"\td\n", "mktree")
	}
	var l strings.Builder
	for i := range 600 { // 240,600 folders with 600 files
		fmt.Fprintf(&l, "040000 tree %s\td%d\n", tree, i)
	}
	folders := gitIn(t, b.clone, l.String(), "mktree")
	gitT(t, b.clone, "tag", "-a", "-m", "x", "v1", main)
	before := b.state(t) + objectFiles(t, b.own)
	for name, c := range map[string]struct{ id, why string }{
		"folders":       {gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", main, folders), "far more"},
		"a tag":         {strings.TrimSpace(gitT(t, b.clone, "rev-parse", "v1")), `a "tag"`},
		"a folder":      {folders, ""},
		"a file":        {blob, ""},
		"a nested one ": {gitIn(t, b.clone, "", "commit-tree", "-m", "y", "-p", gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", main, folders), "HEAD^{tree}"), "far more"},
	} {
		os.WriteFile(b.clone+"/.git/refs/heads/"+fixBranch, []byte(c.id+"\n"), 0o644)
		out := b.out(t)
		// Without the sandbox: git may not write such a bundle for makeBundle.
		o, err := exec.Command("git", "-C", b.clone, "bundle", "create", "-q", out+"/commits", "refs/heads/"+fixBranch).CombinedOutput()
		if err != nil {
			t.Logf("%s: git makes no such file: %.100s", name, o)
			continue
		}
		start := time.Now()
		if _, err := b.r.readBundle(context.Background(), b.own, out, fixBranch, "refs/agora/x", main); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		} else {
			t.Logf("%s, %s: %.120v", name, time.Since(start).Round(time.Millisecond), err)
		}
		if s := b.state(t) + objectFiles(t, b.own); s != before {
			t.Errorf("%s: the checkout changed", name)
		}
	}
}

// An owner's settings for git log neither run a program on an agent's commit nor
// stop it from coming over.
func TestBringSignedCommit(t *testing.T) {
	b := newBring(t)
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	mark := b.tmp + "/gpg-ran"
	os.WriteFile(b.tmp+"/gpg", []byte("#!/bin/sh\ntouch "+mark+"\necho gpg: hello\n"), 0o755)
	os.WriteFile(b.tmp+"/gitconfig", []byte("[log]\n\tshowSignature = true\n[gpg]\n\tprogram = "+b.tmp+"/gpg\n[user]\n\tname = x\n\temail = x@x\n"), 0o644)
	t.Setenv("GIT_CONFIG_GLOBAL", b.tmp+"/gitconfig")
	tree := strings.TrimSpace(gitT(t, b.clone, "rev-parse", "HEAD^{tree}"))
	signed := gitIn(t, b.clone, "tree "+tree+"\nparent "+main+"\nauthor x <x@x> 1 +0000\ncommitter x <x@x> 1 +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n xx\n -----END PGP SIGNATURE-----\n\nsigned\n",
		"hash-object", "-w", "-t", "commit", "--stdin")
	if c, err := b.bring(t, signed, main); err != nil || c != signed {
		t.Errorf("%s %v", c, err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("the owner's gpg ran")
	}
	exec.Command("git", "-C", b.own, "log", "-1", signed).Run()
	if _, err := os.Stat(mark); err != nil {
		t.Error("the test's setting doesn't run gpg at all")
	}
}

// A task's worktree from every kind of checkout, made and fetched as for a task.
func TestTaskFromOtherCheckouts(t *testing.T) {
	b := newBring(t)
	b.r.Outer = b.outer
	file := "file://" + b.own
	gitT(t, b.own, "config", "uploadpack.allowFilter", "true")
	gitT(t, b.own, "commit", "-q", "--allow-empty", "-m", "more")
	gitT(t, b.own, "worktree", "add", "-q", "-b", "side", b.tmp+"/linked")
	gitT(t, b.tmp, "clone", "-q", "--depth=1", file, "shallow")
	gitT(t, b.tmp, "clone", "-q", "--filter=blob:none", file, "noblobs")
	gitT(t, b.tmp, "clone", "-q", "--shared", b.own, "borrows")
	for _, name := range []string{"own", "linked", "shallow", "noblobs", "borrows"} {
		ctx, checkout, wt := context.Background(), b.tmp+"/"+name, b.tmp+"/wt/"+name
		base := "main"
		if name == "linked" || name == "own" {
			gitT(t, checkout, "update-ref", "refs/remotes/origin/main", "HEAD")
		}
		_, err := b.r.makeWorktree(ctx, wt, checkout, "t-"+name, fixBranch, base, nil, "Elliot", "elliot", false)
		if name == "borrows" {
			if err == nil || !strings.Contains(err.Error(), "borrows objects") {
				t.Errorf("borrows: %v", err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		os.WriteFile(wt+"/work.txt", []byte(name), 0o644)
		gitT(t, wt, "add", "work.txt")
		gitT(t, wt, "commit", "-qm", "work")
		j := &TaskJob{Branch: fixBranch, Base: base}
		j.Task.ID = "t-" + name
		// The owner's main moves on meanwhile.
		gitT(t, checkout, "-c", "user.name=x", "-c", "user.email=x@x", "commit", "-q", "--allow-empty", "-m", "moved")
		if name == "linked" {
			gitT(t, checkout, "update-ref", "refs/heads/main", "HEAD")
		}
		c, err := b.r.fetchTask(ctx, checkout, wt, j)
		if err != nil || c != strings.TrimSpace(gitT(t, wt, "rev-parse", "HEAD")) {
			t.Errorf("%s: %s %v", name, c, err)
		}
	}
}

// What git had checked out when it was stopped goes.
func TestScratchTreeLeavesNothing(t *testing.T) {
	b := newBring(t)
	bin := b.tmp + "/bin"
	os.MkdirAll(bin, 0o755)
	git := must(exec.LookPath("git"))
	os.WriteFile(bin+"/git", []byte("#!/bin/sh\ncase \" $* \" in *' worktree add '*) for d; do case $d in */.build-*) mkdir -p $d; echo x >$d/half;; esac; done; exit 1;; *) exec "+git+" \"$@\";; esac\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	j := &TaskJob{Branch: fixBranch}
	j.Task.ID = "t1"
	j.Repo = &RunRepo{Remote: "github.com/acme/demo"}
	if _, _, err := b.r.scratchTree(context.Background(), b.own, j, "build", "HEAD"); err == nil {
		t.Fatal("it worked")
	}
	filepath.WalkDir(b.r.Dir, func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			t.Errorf("left %s", p)
		}
		return nil
	})
}

// Many commits in a repository with many files don't take long.
func TestBringManyCommits(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	b := newBring(t)
	var in strings.Builder
	in.WriteString("blob\nmark :1\ndata 1\nx\n")
	commit := func(n int) {
		fmt.Fprintf(&in, "commit refs/heads/many\ncommitter x <x@x> %d +0000\ndata 1\nx\n", n+1)
	}
	commit(0)
	for i := range 50_000 {
		fmt.Fprintf(&in, "M 100644 :1 d%d/f%d\n", i/100, i)
	}
	for n := range 2000 {
		commit(n + 1)
		fmt.Fprintf(&in, "M 100644 inline d%d/f%d\ndata %d\n%d\n", n%500, n, len(fmt.Sprint(n)), n)
	}
	gitIn(t, b.clone, in.String(), "fast-import", "--quiet")
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	start := time.Now()
	if _, err := b.bring(t, strings.TrimSpace(gitT(t, b.clone, "rev-parse", "many")), main); err != nil {
		t.Error(err)
	}
	d := time.Since(start)
	t.Logf("2,001 commits of 50,000 files took %s", d.Round(time.Millisecond))
	if d > time.Minute {
		t.Error("too long")
	}
}

// Git takes 40755 and 240000 for a folder too, and what is in it counts.
func TestBringFolderModes(t *testing.T) {
	b := newBring(t)
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	blob := gitIn(t, b.clone, strings.Repeat("x", 1<<20), "hash-object", "-w", "--stdin")
	var l strings.Builder
	for i := range 6000 { // 6 GB
		fmt.Fprintf(&l, "100644 blob %s\tf%d\n", blob, i)
	}
	id, _ := hex.DecodeString(gitIn(t, b.clone, l.String(), "mktree"))
	for _, mode := range []string{"40000", "40755", "240000"} {
		tree := gitIn(t, b.clone, mode+" d\x00"+string(id), "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
		c := gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", main, tree)
		if _, err := b.bring(t, c, main); err == nil || !strings.Contains(err.Error(), "far more") {
			t.Errorf("%s: %v", mode, err)
		}
	}
}

// Large files that differ little take little space in an agent's file, and git
// may write them out whole.
func TestBringGrowsNoFurther(t *testing.T) {
	b := newBring(t)
	defer func(n int64) { repackMax = n }(repackMax)
	repackMax = 20 << 20
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	for k, v := range map[string]string{"core.bigFileThreshold": "1g", "pack.depth": "1", "pack.window": "20"} {
		gitT(t, b.clone, "config", k, v)
	}
	big := make([]byte, 9<<20)
	rand.New(rand.NewSource(1)).Read(big)
	add := func(b2 []byte) string { return gitIn(t, b.clone, string(b2), "hash-object", "-w", "--stdin") }
	// All are kept as what differs from one file, which the branch doesn't lead to.
	first := add(append(slices.Clone(big), make([]byte, 5000)...))
	hidden := gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", main, gitIn(t, b.clone, "100644 blob "+first+"\tbig\n", "mktree"))
	id := main
	for i := range 8 {
		big[i*1000]++
		id = gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", id, gitIn(t, b.clone, "100644 blob "+add(big)+"\tbig\n", "mktree"))
	}
	gitT(t, b.clone, "update-ref", "refs/heads/hidden", hidden)
	gitT(t, b.clone, "update-ref", "refs/heads/keep", id)
	gitT(t, b.clone, "repack", "-adfq")
	os.MkdirAll(b.clone+"/.git/info", 0o755)
	os.WriteFile(b.clone+"/.git/info/grafts", []byte(id+" "+strings.TrimSpace(gitT(t, b.clone, "rev-parse", id+"^"))+" "+hidden+"\n"), 0o644)
	before := b.state(t) + objectFiles(t, b.own)
	// Some shells count in blocks of twice the size, and let git write 72 MB with
	// a limit of 40.
	for _, mb := range []int64{20, 40} {
		repackMax = mb << 20
		if _, err := b.bring(t, id, main); err == nil {
			t.Errorf("72 MB came over with a limit of %d", mb)
		}
	}
	if s := b.state(t) + objectFiles(t, b.own); s != before {
		t.Error("the checkout changed")
	}
	repackMax = 200 << 20
	if c, err := b.bring(t, id, main); err != nil || c != id {
		t.Errorf("within the limit: %s %v", c, err)
	}
}

// A checkout that lacks objects gets none for an agent, and a commit can't use
// what is missing without end.
func TestBringPartialCheckout(t *testing.T) {
	b := newBring(t)
	gitT(t, b.own, "config", "uploadpack.allowFilter", "true")
	gitT(t, b.own, "config", "uploadpack.allowAnySHA1InWant", "true")
	os.WriteFile(b.own+"/old", []byte(strings.Repeat("old", 1000)), 0o644)
	gitT(t, b.own, "add", "old")
	gitT(t, b.own, "commit", "-qm", "old")
	old := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD:old"))
	gitT(t, b.own, "rm", "-q", "old")
	gitT(t, b.own, "commit", "-qm", "no old")
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	gitT(t, b.tmp, "clone", "-q", "--single-branch", "--filter=blob:none", "file://"+b.own, "partial")
	secret := gitIn(t, b.own, "", "commit-tree", "-m", "another branch", "-p", main, "HEAD^{tree}")
	gitT(t, b.own, "update-ref", "refs/heads/other", secret)
	gitT(t, b.clone, "fetch", "-q", b.own, "main", "other")
	origin := b.own
	b.own = b.tmp + "/partial"
	has := func(id string) bool {
		c := exec.Command("git", "-C", b.own, "cat-file", "-e", id)
		c.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
		return c.Run() == nil
	}

	child := gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", secret, "HEAD^{tree}")
	gitT(t, b.clone, "update-ref", "refs/heads/"+fixBranch, child)
	out := b.out(t)
	gitT(t, b.clone, "bundle", "create", "-q", out+"/commits", "refs/heads/"+fixBranch, "--not", secret)
	if _, err := b.r.readBundle(context.Background(), b.own, out, fixBranch, "refs/agora/x", main); err == nil {
		t.Error("a commit on one that the checkout doesn't have was taken")
	}
	if has(secret) {
		t.Error("git fetched a commit that the agent named")
	}

	var l strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&l, "100644 blob %s\tf%d\n", old, i)
	}
	if has(old) {
		t.Fatal("the checkout isn't partial")
	}
	many := gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", main, gitIn(t, b.clone, l.String(), "mktree"))
	// The file itself isn't in it.
	po := exec.Command("git", "-C", b.clone, "pack-objects", "--stdout", "-q")
	po.Stdin = strings.NewReader(many + "\n" + strings.TrimSpace(gitT(t, b.clone, "rev-parse", many+"^{tree}")) + "\n")
	pack, _ := po.Output()
	out = b.out(t)
	os.WriteFile(out+"/commits", []byte("# v2 git bundle\n-"+main+" x\n"+many+" refs/heads/"+fixBranch+"\n\n"+string(pack)), 0o644)
	if _, err := b.r.readBundle(context.Background(), b.own, out, fixBranch, "refs/agora/x", main); err == nil || !strings.Contains(err.Error(), "far more") {
		t.Errorf("a missing file 5,000 times: %v", err)
	}
	one := gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", main, gitIn(t, b.clone, "100644 blob "+old+"\told\n", "mktree"))
	if c, err := b.bring(t, one, main); err != nil || c != one {
		t.Errorf("a file that came back: %s %v (origin %s)", c, err, origin)
	}
}

// An owner's git replace doesn't hide the commit that a branch builds on.
func TestBringReplaced(t *testing.T) {
	b := newBring(t)
	old := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	for range 2 {
		gitT(t, b.own, "commit", "-q", "--allow-empty", "-m", "more")
	}
	gitT(t, b.own, "replace", "--graft", "HEAD") // as if history began here
	work := gitIn(t, b.clone, "", "commit-tree", "-m", "x", "-p", old, "HEAD^{tree}")
	gitT(t, b.clone, "fetch", "-q", b.own, "main")
	if c, err := b.bring(t, work, strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))); err != nil || c != work {
		t.Errorf("%s %v", c, err)
	}
}

func TestSweepOld(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{".task-old", ".task-new", "other-old"} {
		os.MkdirAll(d+"/"+n+"/x", 0o700)
		if strings.HasSuffix(n, "old") {
			was := time.Now().Add(-25 * time.Hour)
			os.Chtimes(d+"/"+n, was, was)
		}
	}
	sweepOld(d, ".task-")
	var left []string
	es, _ := os.ReadDir(d)
	for _, e := range es {
		left = append(left, e.Name())
	}
	if s := strings.Join(left, " "); s != ".task-new other-old" {
		t.Error(s)
	}
}

// A run in a task's worktree may read the objects of the checkout it is from,
// also when that is a linked worktree itself.
func TestRunJailOpensObjects(t *testing.T) {
	b := newBring(t)
	b.r.Client = client.New("https://agora.example", "")
	gitT(t, b.own, "worktree", "add", "-q", "-b", "side", b.tmp+"/linked")
	for _, checkout := range []string{b.own, b.tmp + "/linked"} {
		b.r.RepoPaths = map[string]string{"github.com/acme/demo": checkout}
		run := &Run{Agent: Agent{ID: "a1", Handle: "elliot", Access: "workspace"}, worktree: b.tmp + "/wt",
			Pipeline: &RunPipeline{Repo: &RunRepo{Remote: "github.com/acme/demo"}}}
		if j := b.r.runJail(run, "claude", &Workspace{Dir: b.tmp + "/wt", Scratch: b.tmp + "/wt"}, b.tmp, "", ""); !slices.Contains(j.RO, b.own+"/.git/objects") {
			t.Errorf("%s: %v", checkout, j.RO)
		}
	}
}

// A turn gets its VM access without waiting for the list of closed names, which
// takes long to make.
func TestVMGateBindIsQuick(t *testing.T) {
	ws := &Workspace{Dir: t.TempDir(), Shared: true, Deny: []string{"/nothing"}}
	g := &vmGate{r: &Runner{Dir: t.TempDir(), Logf: testLogf(t)}}
	g.ctx, g.cancel = context.WithCancel(context.Background())
	defer g.cancel()
	g.Bind(nil, &Run{}, ws)
	ws.Deny = []string{ws.Dir + "/**/late"} // seen only by a list made after Bind
	if deny, _ := g.cur.names(); !deny.Match(ws.Dir + "/x/late") {
		t.Error("Bind made the list")
	}
}

// A shallow checkout that fetches anew no longer has the commit that the task
// began at in its branches, only in its log.
func TestTaskFromShallowFetchedAnew(t *testing.T) {
	b := newBring(t)
	b.r.Outer = b.outer
	gitT(t, b.own, "commit", "-q", "--allow-empty", "-m", "more")
	gitT(t, b.tmp, "clone", "-q", "--depth=1", "file://"+b.own, "shallow")
	ctx, checkout, wt := context.Background(), b.tmp+"/shallow", b.tmp+"/wt/x"
	if _, err := b.r.makeWorktree(ctx, wt, checkout, "t-1", fixBranch, "main", nil, "Elliot", "elliot", false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(wt+"/work.txt", []byte("x"), 0o644)
	gitT(t, wt, "add", "work.txt")
	gitT(t, wt, "commit", "-qm", "work")
	gitT(t, b.own, "commit", "-q", "--allow-empty", "-m", "moved")
	gitT(t, checkout, "fetch", "-q", "--depth=1", "origin", "main")
	gitT(t, checkout, "reset", "-q", "--hard", "origin/main")
	j := &TaskJob{Branch: fixBranch, Base: "main"}
	j.Task.ID = "t-1"
	if c, err := b.r.fetchTask(ctx, checkout, wt, j); err != nil || c != strings.TrimSpace(gitT(t, wt, "rev-parse", "HEAD")) {
		t.Errorf("%s %v", c, err)
	}
}

// Another build of a branch adds only what is new since the last one.
func TestBringAgainAddsLittle(t *testing.T) {
	b := newBring(t)
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	big := make([]byte, 5<<20)
	rand.New(rand.NewSource(1)).Read(big)
	tree := gitIn(t, b.clone, "100644 blob "+gitIn(t, b.clone, string(big), "hash-object", "-w", "--stdin")+"\tbig\n", "mktree")
	first := gitIn(t, b.clone, "", "commit-tree", "-m", "1", "-p", main, tree)
	second := gitIn(t, b.clone, "", "commit-tree", "-m", "2", "-p", first, tree)
	// A new one, the same again, and back to the first.
	for _, c := range []string{first, second, second, first} {
		if got, err := b.bring(t, c, main); err != nil || got != c || strings.TrimSpace(gitT(t, b.own, "rev-parse", "refs/agora/x")) != c {
			t.Fatalf("%s: %s %v", c, got, err)
		}
	}
	var size int64
	filepath.WalkDir(b.own+"/.git/objects", func(_ string, d os.DirEntry, _ error) error {
		if fi, err := d.Info(); err == nil && !d.IsDir() {
			size += fi.Size()
		}
		return nil
	})
	if size > 6<<20 {
		t.Errorf("a file of 5 MB takes %d MB after four builds", size>>20)
	}
}

// Measuring stops as soon as the folders it is in have too much between them.
func TestTreeSizesStopEarly(t *testing.T) {
	b := newBring(t)
	blob := gitIn(t, b.clone, "x", "hash-object", "-w", "--stdin")
	// Reading on would find a file in a folder's place.
	in := "040000 tree " + blob + "\ta\n"
	for range 3 {
		var l strings.Builder
		l.WriteString(in)
		for i := range 5 {
			fmt.Fprintf(&l, "100644 blob %s\tf%d\n", blob, i)
		}
		mk := exec.Command("git", "-C", b.clone, "mktree", "--missing")
		mk.Stdin = strings.NewReader(l.String())
		out, err := mk.Output()
		if err != nil {
			raw, _ := hex.DecodeString(blob)
			out = []byte(gitIn(t, b.clone, "40000 a\x00"+string(raw), "hash-object", "-w", "-t", "tree", "--literally", "--stdin"))
		}
		in = "040000 tree " + strings.TrimSpace(string(out)) + "\ta\n"
	}
	id := strings.Fields(in)[2]
	for limit, want := range map[int64]bool{10: true, 1000: false} {
		s, err := newTreeSizes(context.Background(), b.clone, nil, len(id)/2)
		if err != nil {
			t.Fatal(err)
		}
		s.limit = &treeSize{entries: limit, bytes: 1 << 30}
		if _, err := s.of(id, 0); err == nil || errors.Is(err, errTooMuch) != want {
			t.Errorf("limit %d: %v", limit, err)
		}
		s.close()
	}
}
