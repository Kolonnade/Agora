package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if c, err := b.bring(t, child, main); err == nil {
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
	if c, err := b.bring(t, child, main); err == nil {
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
