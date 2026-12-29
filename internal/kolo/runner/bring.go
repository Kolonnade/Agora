package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Karyatid/confine"

	"github.com/Kolonnade/Agora/internal/gitstatus"
)

// A clone that an agent works in can name programs for git to run, and lead git
// to the owner's other repositories. So no git outside the sandbox opens one: git in the sandbox writes
// the new commits of a branch into one file, a bundle, and git outside reads
// that file only.

const (
	bundleMax  = 1 << 30
	bundleTime = 5 * time.Minute
	// What a commit may have more than the owner's own: a small file can hold
	// commits that take any amount of space once they are checked out.
	growBytes   = 4 << 30
	growEntries = 200_000 // files and folders
	growMissing = 1000    // files that a partial checkout lacks, of any size
)

// The same commits, packed again by our git, take at most this much.
var repackMax int64 = 2 << 30

// makeBundle has git write the commits of branch that aren't in have, commits
// of the owner's checkout, to the file "commits" in out, a new folder. git runs
// in the outer sandbox: it reads the clone and objects, the folders of objects
// the clone shares, and writes only in out. errNoCommits: there are none.
func makeBundle(ctx context.Context, outer, home, clone, branch, out string, have, objects []string) error {
	if outer == "" {
		return errors.New("no sandbox to read an agent's clone in")
	}
	for _, h := range have {
		if !objectID.MatchString(h) {
			return fmt.Errorf("%.80q isn't a commit", h)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, bundleTime)
	defer cancel()
	args := []string{"--no-pager", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", "bundle", "create", "--quiet", filepath.Join(out, "commits"), "refs/heads/" + branch}
	if len(have) > 0 {
		args = append(append(args, "--not"), have...)
	}
	j := NewJail(confine.Jail{Home: home, RO: append([]string{clone}, objects...), RW: []string{out}, ProxyPort: 9})
	w, err := j.Wrap(outer, &confine.Command{Bin: git, Args: args, Dir: clone})
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, w.Bin, w.Args...)
	limitFiles(cmd, bundleMax)
	cmd.Dir = clone
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "HOME=" + out, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C"}
	if len(objects) > 0 {
		// A clone of a shallow checkout doesn't share its objects, and lacks have
		// once the owner's branch has moved.
		var q []string
		for _, o := range objects {
			q = append(q, `"`+strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(o)+`"`)
		}
		cmd.Env = append(cmd.Env, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+strings.Join(q, string(os.PathListSeparator)))
	}
	said := capped{max: 1 << 20}
	cmd.Stdout, cmd.Stderr = &said, &said
	inGroup(cmd)
	if err := cmd.Run(); err != nil {
		b := said.Bytes()
		if bytes.Contains(b, []byte("empty bundle")) {
			return errNoCommits
		}
		return fmt.Errorf("git bundle: %w: %.400s", err, b)
	}
	return nil
}

var errNoCommits = errors.New("no new commits")

var objectID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// readBundle reads branch from the file "commits" in out into checkout, which
// the owner named, as ref, and returns its commit. base is the owner's commit
// that the branch builds on, "" for the checkout's HEAD. The file is an agent's:
// it is copied out of its reach and its head is checked. A repository made for it
// takes the commits first, where git checks every object, and only if they pass
// does it write the branch to a new file for the checkout, so that nothing else in
// the agent's file comes along. Nothing else in the checkout changes.
func (r *Runner) readBundle(ctx context.Context, checkout, out, branch, ref, base string) (commit string, err error) {
	if !gitstatus.ValidBranch(branch) {
		return "", fmt.Errorf("%.80q isn't a branch name", branch)
	}
	dir, err := os.OpenRoot(out)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	in, size, err := openRegular(dir, "commits")
	if err != nil {
		return "", err
	}
	defer in.Close()
	if size > bundleMax {
		return "", fmt.Errorf("the commits take %d MB; kolo brings over at most %d", size>>20, bundleMax>>20)
	}
	sweepOld(r.Dir, ".commits-")
	mine, err := os.MkdirTemp(r.Dir, ".commits-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(mine)
	file := filepath.Join(mine, "commits")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(in, bundleMax+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > bundleMax {
		err = errors.New("the commits grew while they were read")
	}
	if err != nil {
		return "", err
	}
	commit, before, skip, err := bundleHead(file, "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	pin, err := gitstatus.Pin(checkout)
	if err != nil {
		return "", err
	}
	try := filepath.Join(mine, "try")
	first, cancel := context.WithTimeout(ctx, bundleTime)
	defer cancel()
	env, own, some, err := tryBundle(first, checkout, try, file, skip, commit, base, before, pin)
	if err != nil {
		return "", err
	}
	// More time: a git stopped in the checkout leaves a part of a file there.
	second, cancel2 := context.WithTimeout(ctx, bundleTime)
	defer cancel2()
	from, name := file, "refs/heads/"+branch
	switch {
	case !some:
		err = bringGit(second, checkout, pin, nil, nil, "update-ref", ref, commit)
	case partial(first, checkout, pin):
		// try lacks what the checkout lacks, so git can't write the branch there.
		err = bringGit(second, checkout, pin, nil, nil, fetchChecked(from, name, ref)...)
	default:
		from, name = filepath.Join(mine, "checked"), "refs/new"
		// Nor what an earlier build of the branch brought.
		if c, err := r.gitRun(first, checkout, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil && objectID.MatchString(c) {
			own = append(own, c)
		}
		args := []string{"-c", "pack.threads=2", "-c", "core.bigFileThreshold=8m", "bundle", "create", "--quiet", from, name, "--not"}
		cmd := bringCmd(first, try, env, append(args, own...)...)
		limitFiles(cmd, repackMax)
		err = runBring(first, cmd, "bundle")
		if err != nil && strings.Contains(err.Error(), "empty bundle") {
			err = bringGit(second, checkout, pin, nil, nil, "update-ref", ref, commit)
			break
		}
		if fi, serr := os.Stat(from); err == nil && (serr != nil || fi.Size() > repackMax) {
			err = errors.New("they take more")
		}
		if err != nil {
			return "", fmt.Errorf("packing the commits again, into at most %d MB: %w", repackMax>>20, err)
		}
		err = bringGit(second, checkout, pin, nil, nil, fetchChecked(from, name, ref)...)
	}
	if err != nil {
		return "", err
	}
	got, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil || got != commit {
		return "", fmt.Errorf("%s is %q after the commits came over, not %s", ref, got, commit)
	}
	return commit, nil
}

// partial says whether the checkout leaves out objects (git clone --filter).
func partial(ctx context.Context, checkout string, pin []string) bool {
	return bringGit(ctx, checkout, pin, nil, nil, "config", "--get-regexp", `^(extensions\.partialclone|remote\..*\.promisor)$`) == nil
}

func fetchChecked(from, name, ref string) []string {
	return []string{"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "-c", "fetch.writeCommitGraph=false", "-c", "fetch.unpackLimit=1", "-c", "transfer.unpackLimit=1", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "pack.threads=2", "-c", "core.bigFileThreshold=8m", "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-maintenance", "--no-prune",
		from, "+" + name + ":" + ref}
}

// tryBundle takes the commits in file, after its head of skip bytes, into try, a new repository that borrows
// the checkout's objects, and checks how much each of them would check out. Only
// the owner's commits say how much is usual and which commits are new: what the
// file says about itself is the agent's word. It returns the environment for git in
// try, the owner's commits, and whether there are some that they don't lead to.
func tryBundle(ctx context.Context, checkout, try, file string, skip int64, commit, base string, before, pin []string) (env, own []string, some bool, err error) {
	fail := func(err error) ([]string, []string, bool, error) { return nil, nil, false, err }
	ask := func(dir string, env []string, in string, args ...string) (string, error) {
		out := capped{max: 16 << 20}
		err := bringGit(ctx, dir, env, strings.NewReader(in), &out, args...)
		return strings.TrimSpace(out.String()), err
	}
	format, err := ask(checkout, pin, "", "rev-parse", "--show-object-format")
	if err != nil {
		return fail(err)
	}
	head, _ := ask(checkout, pin, "", "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if base == "" {
		base = head
	}
	for _, c := range []string{base, head} {
		if objectID.MatchString(c) {
			own = append(own, c)
		}
	}
	if len(before) > 0 {
		// git gets nothing from elsewhere for a commit that the agent named.
		env := append([]string{"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"}, pin...)
		strange := func(own []string) bool {
			s, err := ask(checkout, env, strings.Join(before, "\n")+"\n^"+strings.Join(own, "\n^")+"\n", "rev-list", "--max-count=1", "--stdin")
			return err != nil || s != "" || len(own) == 0
		}
		if strange(own) {
			// A branch of the owner's may have led to them until it was reset, as in a
			// shallow checkout that fetches anew.
			log, err := ask(checkout, env, "", "rev-list", "--no-walk", "--reflog")
			if err == nil && !strange(append(strings.Fields(log), own...)) {
				before = nil
			}
		}
		if len(before) > 0 && strange(own) {
			return fail(errors.New("the commits build on others that the checkout doesn't have"))
		}
	}
	common := gitstatus.CommonDir(pin)
	if common == "" || strings.ContainsAny(common, "\n") || common[0] == '"' {
		return fail(fmt.Errorf("%q can't be shared with another repository", common))
	}
	if err := bringGit(ctx, filepath.Dir(try), nil, nil, nil, "init", "--quiet", "--bare", "--template=", "--object-format="+format, try); err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(filepath.Join(try, "objects", "info"), 0o700); err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(try, "objects", "info", "alternates"), []byte(filepath.Join(common, "objects")+"\n"), 0o600); err != nil {
		return fail(err)
	}
	// A checkout without its whole history says where it ends.
	if b, err := os.ReadFile(filepath.Join(common, "shallow")); err == nil {
		if err := os.WriteFile(filepath.Join(try, "shallow"), b, 0o600); err != nil {
			return fail(err)
		}
	}
	env = []string{"GIT_DIR=" + try, "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"}
	pack, err := os.Open(file)
	if err != nil {
		return fail(err)
	}
	defer pack.Close()
	if _, err := pack.Seek(skip, io.SeekStart); err != nil {
		return fail(err)
	}
	// Not git fetch: before 2.46 it doesn't check what a bundle holds.
	if err := bringGit(ctx, try, env, pack, nil, "-c", "pack.threads=2", "-c", "core.bigFileThreshold=8m", "index-pack", "--stdin", "--fix-thin", "--fsck-objects"); err != nil {
		return fail(err)
	}
	if kind, err := ask(try, env, "", "cat-file", "-t", commit); err != nil || kind != "commit" {
		return fail(fmt.Errorf("the branch is a %q, not a commit", kind))
	}
	if err := bringGit(ctx, try, env, nil, nil, "update-ref", "refs/new", commit); err != nil {
		return fail(err)
	}
	sizes, err := newTreeSizes(ctx, try, env, len(commit)/2)
	if err != nil {
		return fail(err)
	}
	defer sizes.close()
	// Pairs of a commit and its tree.
	trees := func(args ...string) ([][2]string, error) {
		s, err := ask(try, env, "", append([]string{"rev-list", "--format=%T"}, args...)...)
		var l [][2]string
		f := strings.Fields(s)
		for i := 0; err == nil && i < len(f); i += 3 {
			if i+2 >= len(f) || f[i] != "commit" || !objectID.MatchString(f[i+1]) || !objectID.MatchString(f[i+2]) {
				return nil, errors.New("git rev-list gave an unexpected answer")
			}
			l = append(l, [2]string{f[i+1], f[i+2]})
		}
		return l, err
	}
	limit := treeSize{growEntries, growBytes, growMissing}
	if len(own) > 0 {
		l, err := trees(append([]string{"--no-walk"}, own...)...)
		if err != nil {
			return fail(err)
		}
		for _, c := range l {
			n, err := sizes.of(c[1], 0)
			if err != nil {
				return fail(err)
			}
			n = n.plus(treeSize{growEntries, growBytes, growMissing})
			limit = treeSize{max(limit.entries, n.entries), max(limit.bytes, n.bytes), max(limit.missing, n.missing)}
		}
	}
	news, err := trees(append([]string{commit, "--not"}, own...)...)
	if err != nil {
		return fail(err)
	}
	sizes.limit = &limit
	for _, c := range news {
		if _, err := sizes.of(c[1], 0); errors.Is(err, errTooMuch) {
			return fail(fmt.Errorf("the commit %s has far more in it than the checkout: over %d files and folders or %d MB", c[0], limit.entries, limit.bytes>>20))
		} else if err != nil {
			return fail(err)
		}
	}
	return env, own, len(news) > 0, nil
}

// bringGit runs git, outside the sandbox, on what came from an agent: with less
// memory for one object, and stopped with all that it started.
func bringGit(ctx context.Context, dir string, env []string, in io.Reader, out io.Writer, args ...string) error {
	cmd := bringCmd(ctx, dir, env, args...)
	cmd.Stdin, cmd.Stdout = in, out
	for len(args) > 1 && args[0] == "-c" {
		args = args[2:]
	}
	return runBring(ctx, cmd, args[0])
}

func runBring(ctx context.Context, cmd *exec.Cmd, what string) error {
	said := capped{max: 1 << 20}
	cmd.Stderr = &said
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("git %s: %w: %.400s", what, err, bytes.TrimSpace(said.Bytes()))
	}
	return nil
}

// limitFiles has cmd, not started yet, write no file longer than size, or twice
// that: the shell counts in blocks of 512 or 1024 bytes.
func limitFiles(cmd *exec.Cmd, size int64) {
	cmd.Args = append([]string{"/bin/sh", "-c", `ulimit -f "$0" && exec "$@"`, strconv.FormatInt(size/512+1, 10), cmd.Path}, cmd.Args[1:]...)
	cmd.Path = "/bin/sh"
}

// sweepOld removes the folders with this start in their names that a runner which
// was killed left in dir.
func sweepOld(dir, start string) {
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		if fi, err := e.Info(); err == nil && e.IsDir() && strings.HasPrefix(e.Name(), start) && time.Since(fi.ModTime()) > 24*time.Hour {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}

func bringCmd(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append(ownGit(), args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_ALLOC_LIMIT=512m"), env...)
	inGroup(cmd)
	return cmd
}

// inGroup has the end of cmd's context stop its children too.
func inGroup(cmd *exec.Cmd) {
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
}

// bundleHead checks the head of the bundle in file: one branch, ref, and
// nothing git would have to take from elsewhere. It returns its
// commit, those it builds on, and where the objects start.
func bundleHead(file, ref string) (commit string, before []string, size int64, err error) {
	f, err := os.Open(file)
	if err != nil {
		return "", nil, 0, err
	}
	defer f.Close()
	b := bufio.NewReader(io.LimitReader(f, 1<<20))
	for i := 0; ; i++ {
		l, err := b.ReadString('\n')
		if err != nil {
			return "", nil, 0, errors.New("the file with the commits is damaged")
		}
		size += int64(len(l))
		l = strings.TrimSuffix(l, "\n")
		switch id, name, _ := strings.Cut(l, " "); {
		case i == 0 && (l == "# v2 git bundle" || l == "# v3 git bundle"):
		case i == 0:
			return "", nil, 0, errors.New("the file isn't one with commits")
		case l == "":
			if commit == "" {
				return "", nil, 0, errors.New("the file holds no branch")
			}
			return commit, before, size, nil
		case l[0] == '@' && (l == "@object-format=sha1" || l == "@object-format=sha256"):
		case l[0] == '-' && objectID.MatchString(strings.SplitN(l[1:], " ", 2)[0]):
			before = append(before, strings.SplitN(l[1:], " ", 2)[0])
		case commit == "" && objectID.MatchString(id) && name == ref:
			commit = id
		default:
			return "", nil, 0, fmt.Errorf("the file with the commits has an unexpected line %.100q", l)
		}
	}
}
