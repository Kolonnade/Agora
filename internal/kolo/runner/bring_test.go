package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
)

type bringSetup struct {
	r                      *Runner
	outer, own, clone, tmp string
}

func newBring(t *testing.T) *bringSetup {
	t.Helper()
	outer, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Skip(err)
	}
	home := must(os.UserHomeDir())
	tmp, err := os.MkdirTemp(home, ".kolo-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	tmp, _ = filepath.EvalSymlinks(tmp)
	b := &bringSetup{outer: outer, own: tmp + "/own", clone: tmp + "/clone", tmp: tmp, r: &Runner{Dir: tmp + "/runner", Home: tmp + "/home", Logf: testLogf(t)}}
	os.MkdirAll(b.r.Dir, 0o700)
	os.MkdirAll(b.r.Home, 0o700)
	makeRepo(t, b.own, "https://github.com/acme/demo.git")
	gitT(t, tmp, "clone", "-q", "--no-hardlinks", b.own, b.clone)
	gitT(t, b.clone, "switch", "-qc", "agent/elliot/fix")
	os.WriteFile(b.clone+"/new.txt", []byte("new\n"), 0o644)
	gitT(t, b.clone, "add", "new.txt")
	gitT(t, b.clone, "commit", "-qm", "work")
	return b
}

func (b *bringSetup) out(t *testing.T) string {
	d := filepath.Join(b.tmp, "out", strings.ReplaceAll(t.Name(), "/", "_")+fmt.Sprint(len(must(readAll(b.tmp+"/out")))))
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func readAll(d string) (string, error) {
	es, _ := os.ReadDir(d)
	return strings.Repeat("x", len(es)), nil
}

func (b *bringSetup) state(t *testing.T) string {
	c, _ := os.ReadFile(b.own + "/.git/config")
	return gitT(t, b.own, "for-each-ref") + gitT(t, b.own, "status", "--porcelain") + string(c)
}

func TestBringCommits(t *testing.T) {
	b := newBring(t)
	ctx := context.Background()
	have := []string{strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))}
	// Every setting of the clone that git could follow to a program.
	mark := b.tmp + "/ran"
	for _, k := range []string{"core.fsmonitor", "core.sshCommand", "core.pager", "pager.bundle", "core.alternateRefsCommand", "uploadpack.packObjectsHook", "credential.helper", "gpg.program"} {
		gitT(t, b.clone, "config", k, "touch "+mark+"; false")
	}
	out := b.out(t)
	if err := makeBundle(ctx, b.outer, b.r.Home, b.clone, "agent/elliot/fix", out, have, nil); err != nil {
		t.Fatal(err)
	}
	ref := "refs/remotes/agents/elliot/fix"
	commit, err := b.r.readBundle(ctx, b.own, out, "agent/elliot/fix", ref, "")
	if err != nil {
		t.Fatal(err)
	}
	if commit != strings.TrimSpace(gitT(t, b.clone, "rev-parse", "HEAD")) || gitT(t, b.own, "show", ref+":new.txt") == "" {
		t.Errorf("%s %s", ref, commit)
	}
	if _, err := os.Stat(b.own + "/new.txt"); err == nil {
		t.Error("the checkout's files changed")
	}
	if s := gitT(t, b.own, "status", "--porcelain"); s != "" {
		t.Errorf("status %q", s)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a setting of the clone ran a program outside")
	}
	if es, _ := os.ReadDir(b.r.Dir); len(es) != 0 {
		t.Errorf("left %v", es)
	}
}

// A clone can't lead git, in the sandbox, to what the owner has elsewhere.
func TestBundleStaysInTheClone(t *testing.T) {
	b := newBring(t)
	priv := b.tmp + "/private"
	makeRepo(t, priv, "https://github.com/acme/private.git")
	gitT(t, priv, "commit", "-q", "--allow-empty", "-m", "private")
	head := strings.TrimSpace(gitT(t, priv, "rev-parse", "HEAD"))
	os.WriteFile(b.clone+"/.git/objects/info/alternates", []byte(priv+"/.git/objects\n"), 0o644)
	os.WriteFile(b.clone+"/.git/refs/heads/agent/elliot/steal", []byte(head+"\n"), 0o644)
	if err := makeBundle(context.Background(), b.outer, b.r.Home, b.clone, "agent/elliot/steal", b.out(t), nil, nil); err == nil {
		t.Error("another repository's commits were read")
	}
	// Without the sandbox git does read them, so the test shows the difference.
	if s := gitT(t, b.clone, "log", "-1", "--format=%s", "agent/elliot/steal"); strings.TrimSpace(s) != "private" {
		t.Errorf("outside: %q", s)
	}
}

func TestReadBundleRefuses(t *testing.T) {
	b := newBring(t)
	ctx := context.Background()
	const branch = "agent/elliot/fix"
	good := b.tmp + "/good"
	gitT(t, b.clone, "bundle", "create", "-q", good, "origin/main.."+branch)
	gb, _ := os.ReadFile(good)
	raw := func(kind, body string) string {
		c := exec.Command("git", "hash-object", "-w", "--literally", "-t", kind, "--stdin")
		c.Dir, c.Stdin = b.clone, strings.NewReader(body)
		o, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v", o, err)
		}
		return strings.TrimSpace(string(o))
	}
	entry := func(mode, name, id string) string {
		var bin []byte
		for i := 0; i < len(id); i += 2 {
			var x byte
			fmt.Sscanf(id[i:i+2], "%02x", &x)
			bin = append(bin, x)
		}
		return mode + " " + name + "\x00" + string(bin)
	}
	blob := raw("blob", "x")
	commitOf := func(tree string) string {
		return raw("commit", "tree "+tree+"\nauthor x <x@x> 1 +0000\ncommitter x <x@x> 1 +0000\n\nx\n")
	}
	bundleOf := func(commit string) func(string) {
		return func(p string) {
			c := exec.Command("git", "update-ref", "refs/heads/"+branch, commit)
			c.Dir = b.clone
			c.Run()
			c = exec.Command("git", "bundle", "create", "-q", p, branch)
			c.Dir = b.clone
			if o, err := c.CombinedOutput(); err != nil {
				t.Errorf("no hostile bundle: %s", o)
			}
		}
	}
	write := func(s []byte) func(string) { return func(p string) { os.WriteFile(p, s, 0o600) } }
	headEnd := strings.Index(string(gb), "\n\n") + 2
	flip := append([]byte(nil), gb...)
	flip[headEnd+30] ^= 0xff
	modules := raw("blob", "[submodule \"x\"]\n\tpath = x\n\turl = -u./evil\n")
	first := b.own
	n := 0
	for name, put := range map[string]func(p string){
		"nothing":            func(string) {},
		"empty":              write(nil),
		"cut in the head":    write(gb[:60]),
		"cut in the objects": write(gb[:len(gb)-30]),
		"only a head":        write(gb[:headEnd]),
		"a changed byte":     write(flip),
		"not a bundle":       write([]byte("#!/bin/sh\necho hi\n")),
		"endless line":       write([]byte(strings.Repeat("a", 3<<20))),
		"two branches":       write([]byte(strings.Replace(string(gb), "\n\n", "\n"+strings.Repeat("a", 40)+" refs/heads/main\n\n", 1))),
		"another name":       write([]byte(strings.Replace(string(gb), "refs/heads/"+branch, "refs/heads/main", 1))),
		"a filter":           write([]byte(strings.Replace(string(gb), "# v2 git bundle\n", "# v3 git bundle\n@filter=blob:none\n", 1))),
		"missing before":     write([]byte(strings.Replace(string(gb), "\n-", "\n-"+strings.Repeat("b", 40)+" x\n-", 1))),
		"a link":             func(p string) { os.Symlink(good, p) },
		"a folder":           func(p string) { os.Mkdir(p, 0o700) },
		"a pipe":             func(p string) { syscall.Mkfifo(p, 0o600) },
		"too large": func(p string) {
			f, _ := os.Create(p)
			f.Write(gb)
			f.Truncate(bundleMax + 1)
			f.Close()
		},
		"a file named .git":    bundleOf(commitOf(raw("tree", entry("40000", ".git", raw("tree", entry("100644", "config", blob)))))),
		"a file named .GiT":    bundleOf(commitOf(raw("tree", entry("100644", ".GiT", blob)))),
		"a file named ..":      bundleOf(commitOf(raw("tree", entry("100644", "..", blob)))),
		"a path in a name":     bundleOf(commitOf(raw("tree", entry("100644", "a/b", blob)))),
		"a submodule's option": bundleOf(commitOf(raw("tree", entry("100644", ".gitmodules", modules)))),
		"a linked .gitmodules": bundleOf(commitOf(raw("tree", entry("120000", ".gitmodules", blob)))),
		"a blob for a commit":  write([]byte(strings.Replace(string(gb), strings.TrimSpace(gitT(t, b.clone, "rev-parse", branch))+" ", blob+" ", 1))),
	} {
		out := b.out(t)
		put(out + "/commits")
		n++
		b.own = fmt.Sprint(b.tmp, "/own", n)
		gitT(t, b.tmp, "clone", "-q", "--no-hardlinks", first, b.own)
		before := b.state(t) + objectFiles(t, b.own)
		if ref, err := b.r.readBundle(ctx, b.own, out, branch, "refs/remotes/agents/elliot/fix", ""); err == nil {
			t.Errorf("%s: took it as %s", name, ref)
		} else {
			t.Logf("%s: %.150v", name, err)
		}
		if s := b.state(t) + objectFiles(t, b.own); s != before {
			t.Errorf("%s: the checkout changed:\n%s\nbefore\n%s", name, s, before)
		}
		// The same branch again, without the objects: none may be there now.
		if strings.HasPrefix(name, "a file named") || strings.HasPrefix(name, "a submodule") || strings.HasPrefix(name, "a linked") {
			c, _ := os.ReadFile(out + "/commits")
			again := b.out(t)
			os.WriteFile(again+"/commits", c[:strings.Index(string(c), "\n\n")+2], 0o600)
			if ref, err := b.r.readBundle(ctx, b.own, again, branch, "refs/remotes/agents/elliot/fix", ""); err == nil {
				t.Errorf("%s: the second time it was taken as %s", name, ref)
			}
		}
		if o, err := exec.Command("git", "-C", b.own, "fsck", "--strict", "--no-dangling").CombinedOutput(); err != nil {
			t.Errorf("%s: fsck: %s", name, o)
		}
	}
	if es, _ := os.ReadDir(b.r.Dir); len(es) != 0 {
		t.Errorf("left %v", es)
	}
}

// Much data comes over, and a file that is far larger than what it takes.
func TestBringLargeFile(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 300 MB")
	}
	b := newBring(t)
	f, _ := os.Create(b.clone + "/zeros")
	f.Truncate(300 << 20)
	f.Close()
	gitT(t, b.clone, "add", "zeros")
	gitT(t, b.clone, "commit", "-qm", "large")
	out := b.out(t)
	if err := makeBundle(context.Background(), b.outer, b.r.Home, b.clone, "agent/elliot/fix", out, nil, nil); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(out + "/commits")
	if _, err := b.r.readBundle(context.Background(), b.own, out, "agent/elliot/fix", "refs/remotes/agents/elliot/fix", ""); err != nil {
		t.Fatal(err)
	}
	t.Logf("300 MB came over in %d KB", fi.Size()>>10)
}

// A small file can hold commits that fill the disk when they are checked out,
// or keep git busy. None of it reaches the checkout.
func TestReadBundleRefusesBombs(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	b := newBring(t)
	const branch = "agent/elliot/fix"
	hash := func(kind, body string) string {
		c := exec.Command("git", "hash-object", "-w", "--stdin", "-t", kind)
		c.Dir, c.Stdin = b.clone, strings.NewReader(body)
		return strings.TrimSpace(output(t, c))
	}
	mktree := func(lines string) string {
		c := exec.Command("git", "mktree")
		c.Dir, c.Stdin = b.clone, strings.NewReader(lines)
		return strings.TrimSpace(output(t, c))
	}
	repeat := func(n int, mode, kind, id string) string {
		var s strings.Builder
		for i := range n {
			fmt.Fprintf(&s, "%s %s %s\tf%04d\n", mode, kind, id, i)
		}
		return mktree(s.String())
	}
	nest := func(tree string, depth int) string {
		for range depth {
			tree = repeat(16, "040000", "tree", tree)
		}
		return tree
	}
	os.WriteFile(b.clone+"/zeros", make([]byte, 50<<20), 0o644)
	zeros := strings.TrimSpace(gitT(t, b.clone, "hash-object", "-w", "zeros"))
	commit := func(tree string, parent ...string) string {
		a := []string{"commit-tree", "-m", "x", tree}
		for _, p := range parent {
			a = append(a, "-p", p)
		}
		return strings.TrimSpace(gitT(t, b.clone, a...))
	}
	main := strings.TrimSpace(gitT(t, b.own, "rev-parse", "HEAD"))
	plain := strings.TrimSpace(gitT(t, b.clone, "rev-parse", "HEAD^{tree}"))
	many := nest(repeat(100, "100644", "blob", hash("blob", "x")), 8) // 429 billion files
	large := repeat(100, "100644", "blob", zeros)                     // 5 GB
	for name, c := range map[string]string{
		"files without end":   commit(many, main),
		"large files":         commit(large, main),
		"an earlier commit":   commit(plain, commit(many, main)),
		"a merge's other one": commit(plain, main, commit(large, main)),
	} {
		t.Run(name, func(t *testing.T) {
			gitT(t, b.clone, "update-ref", "refs/heads/"+branch, c)
			out := b.out(t)
			if err := makeBundle(context.Background(), b.outer, b.r.Home, b.clone, branch, out, []string{main}, nil); err != nil {
				t.Fatal(err)
			}
			fi, err := os.Stat(out + "/commits")
			if err != nil {
				t.Fatal(err)
			}
			before := b.state(t) + objectFiles(t, b.own)
			start := time.Now()
			if _, err := b.r.readBundle(context.Background(), b.own, out, branch, "refs/remotes/agents/elliot/fix", ""); err == nil || !strings.Contains(err.Error(), "far more") {
				t.Errorf("%v", err)
			}
			t.Logf("%d KB, refused after %s", fi.Size()>>10, time.Since(start).Round(time.Millisecond))
			if b.state(t)+objectFiles(t, b.own) != before {
				t.Error("the checkout changed")
			}
			if es, _ := os.ReadDir(b.r.Dir); len(es) != 0 {
				t.Errorf("left %v", es)
			}
		})
	}
}

func output(t *testing.T, c *exec.Cmd) string {
	t.Helper()
	o, err := c.Output()
	if err != nil {
		t.Fatalf("%v: %v", c.Args, err)
	}
	return string(o)
}

func objectFiles(t *testing.T, dir string) (all string) {
	filepath.WalkDir(dir+"/.git/objects", func(p string, _ os.DirEntry, _ error) error { all += p + "\n"; return nil })
	return all
}

// A git that runs too long is stopped with all it started, and leaves nothing
// in the checkout.
func TestBringStops(t *testing.T) {
	b := newBring(t)
	const branch = "agent/elliot/fix"
	out := b.out(t)
	if err := makeBundle(context.Background(), b.outer, b.r.Home, b.clone, branch, out, nil, nil); err != nil {
		t.Fatal(err)
	}
	before := b.state(t) + objectFiles(t, b.own)
	pids := b.tmp + "/pid"
	bin := b.tmp + "/bin"
	os.MkdirAll(bin, 0o755)
	git := must(exec.LookPath("git"))
	// This git has a child that would go on after it.
	os.WriteFile(bin+"/git", []byte("#!/bin/sh\ncase \" $* \" in *' fetch '*) sleep 300 & echo $! >"+pids+"; wait;; *) exec "+git+" \"$@\";; esac\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := b.r.readBundle(ctx, b.own, out, branch, "refs/remotes/agents/elliot/fix", ""); err == nil {
		t.Error("it was taken")
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("stopped after %s", d)
	}
	var pid int
	b2, _ := os.ReadFile(pids)
	fmt.Sscan(string(b2), &pid)
	time.Sleep(200 * time.Millisecond)
	if pid == 0 || syscall.Kill(pid, 0) == nil {
		t.Errorf("its child %d still runs", pid)
		syscall.Kill(pid, syscall.SIGKILL)
	}
	if b.state(t)+objectFiles(t, b.own) != before {
		t.Error("the checkout changed")
	}
	if es, _ := os.ReadDir(b.r.Dir); len(es) != 0 {
		t.Errorf("left %v", es)
	}
}

// A checkout with only the last commits, or in a linked worktree, takes them too.
func TestBringIntoOtherCheckouts(t *testing.T) {
	b := newBring(t)
	const branch = "agent/elliot/fix"
	for i := range 3 {
		gitT(t, b.own, "commit", "-q", "--allow-empty", "-m", fmt.Sprint(i))
	}
	gitT(t, b.tmp, "clone", "-q", "--depth=1", "file://"+b.own, b.tmp+"/shallow")
	gitT(t, b.own, "worktree", "add", "-q", "--detach", b.tmp+"/linked")
	for _, dir := range []string{b.tmp + "/shallow", b.tmp + "/linked"} {
		head := strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
		gitT(t, b.clone, "fetch", "-q", "origin")
		gitT(t, b.clone, "switch", "-qC", branch, head)
		gitT(t, b.clone, "commit", "-q", "--allow-empty", "-m", "work")
		out := b.out(t)
		if err := makeBundle(context.Background(), b.outer, b.r.Home, b.clone, branch, out, []string{head}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := b.r.readBundle(context.Background(), dir, out, branch, "refs/remotes/agents/elliot/fix", head); err != nil {
			t.Errorf("%s: %v", filepath.Base(dir), err)
		}
	}
}

func TestCapped(t *testing.T) {
	c := capped{max: 5}
	if n, err := c.Write([]byte("abc")); n != 3 || err != nil {
		t.Error(n, err)
	}
	if _, err := c.Write([]byte("defg")); err == nil || c.String() != "abcde" {
		t.Error(c.String(), err)
	}
	// As os/exec copies what a program writes.
	c = capped{max: 5}
	if _, err := io.Copy(&c, struct{ io.Reader }{strings.NewReader("abcdefgh")}); err == nil || c.String() != "abcde" {
		t.Error(c.String(), err)
	}
}
