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
)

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
	// The limit is in blocks of 512 or 1024 bytes, as the shell has it.
	cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", `ulimit -f "$0" && exec "$@"`, strconv.Itoa(bundleMax/512 + 1), w.Bin}, w.Args...)...)
	cmd.Dir = clone
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "HOME=" + out, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C"}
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
// takes the commits first, and only if they pass there does the checkout take the
// branch, from that repository, so that nothing else in the file comes along. git
// checks every object. Nothing else in the checkout changes.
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
	commit, before, err := bundleHead(file, "refs/heads/"+branch)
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
	if err := tryBundle(first, checkout, try, file, branch, commit, base, before, pin); err != nil {
		return "", err
	}
	from, name := try, "refs/new"
	if partial(first, checkout, pin) {
		// try lacks what the checkout lacks, so git can't read a branch from it.
		from, name = file, "refs/heads/"+branch
	}
	// More time than the first took: a git stopped here leaves a part of a file.
	second, cancel2 := context.WithTimeout(ctx, 2*bundleTime)
	defer cancel2()
	if err := bringGit(second, checkout, pin, nil, nil, fetchChecked(from, name, ref)...); err != nil {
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

// tryBundle takes the commits in file into try, a new repository that borrows
// the checkout's objects, and checks how much each of them would check out. Only
// the owner's commits say how much is usual and which commits are new: what the
// file says about itself is the agent's word.
func tryBundle(ctx context.Context, checkout, try, file, branch, commit, base string, before, pin []string) error {
	ask := func(dir string, env []string, in string, args ...string) (string, error) {
		out := capped{max: 16 << 20}
		err := bringGit(ctx, dir, env, strings.NewReader(in), &out, args...)
		return strings.TrimSpace(out.String()), err
	}
	format, err := ask(checkout, pin, "", "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	head, _ := ask(checkout, pin, "", "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if base == "" {
		base = head
	}
	var own []string // the owner's commits
	for _, c := range []string{base, head} {
		if objectID.MatchString(c) {
			own = append(own, c)
		}
	}
	if len(before) > 0 {
		strange, err := ask(checkout, pin, strings.Join(before, "\n")+"\n^"+strings.Join(own, "\n^")+"\n", "rev-list", "--max-count=1", "--stdin")
		if err != nil || strange != "" || len(own) == 0 {
			return errors.New("the commits build on others that the checkout doesn't have")
		}
	}
	common := gitstatus.CommonDir(pin)
	if common == "" || strings.ContainsAny(common, "\n") || common[0] == '"' {
		return fmt.Errorf("%q can't be shared with another repository", common)
	}
	if err := bringGit(ctx, filepath.Dir(try), nil, nil, nil, "init", "--quiet", "--bare", "--template=", "--object-format="+format, try); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(try, "objects", "info"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(try, "objects", "info", "alternates"), []byte(filepath.Join(common, "objects")+"\n"), 0o600); err != nil {
		return err
	}
	// A checkout without its whole history says where it ends.
	if b, err := os.ReadFile(filepath.Join(common, "shallow")); err == nil {
		if err := os.WriteFile(filepath.Join(try, "shallow"), b, 0o600); err != nil {
			return err
		}
	}
	env := []string{"GIT_DIR=" + try, "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"}
	for i, c := range own {
		if err := bringGit(ctx, try, env, nil, nil, "update-ref", "refs/own/"+strconv.Itoa(i), c); err != nil {
			return err
		}
	}
	if err := bringGit(ctx, try, env, nil, nil, fetchChecked(file, "refs/heads/"+branch, "refs/new")...); err != nil {
		return err
	}
	if kind, err := ask(try, env, "", "cat-file", "-t", commit); err != nil || kind != "commit" {
		return fmt.Errorf("the branch is a %q, not a commit", kind)
	}
	sizes, err := newTreeSizes(ctx, try, env, len(commit)/2)
	if err != nil {
		return err
	}
	defer sizes.close()
	limit := treeSize{growEntries, growBytes}
	for _, c := range own {
		n, err := sizes.of(c+"^{tree}", 0)
		if err != nil {
			return err
		}
		limit.entries, limit.bytes = max(limit.entries, n.entries+growEntries), max(limit.bytes, n.bytes+growBytes)
	}
	news, err := ask(try, env, "", "rev-list", commit, "--not", "--glob=refs/own/*")
	if err != nil {
		return err
	}
	for _, c := range strings.Fields(news) {
		n, err := sizes.of(c+"^{tree}", 0)
		if err != nil {
			return err
		}
		if n.entries > limit.entries || n.bytes > limit.bytes {
			return fmt.Errorf("the commit %s has far more in it than the checkout: over %d files and folders or %d MB", c, limit.entries, limit.bytes>>20)
		}
	}
	return nil
}

// bringGit runs git, outside the sandbox, on what came from an agent: with less
// memory for one object, and stopped with all that it started.
func bringGit(ctx context.Context, dir string, env []string, in io.Reader, out io.Writer, args ...string) error {
	cmd := bringCmd(ctx, dir, env, args...)
	said := capped{max: 1 << 20}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, &said
	if err := cmd.Run(); err != nil {
		for len(args) > 1 && args[0] == "-c" {
			args = args[2:]
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("git %s: %w: %.400s", args[0], err, bytes.TrimSpace(said.Bytes()))
	}
	return nil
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
// commit, and those it builds on.
func bundleHead(file, ref string) (commit string, before []string, err error) {
	f, err := os.Open(file)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	b := bufio.NewReader(io.LimitReader(f, 1<<20))
	for i := 0; ; i++ {
		l, err := b.ReadString('\n')
		if err != nil {
			return "", nil, errors.New("the file with the commits is damaged")
		}
		l = strings.TrimSuffix(l, "\n")
		switch id, name, _ := strings.Cut(l, " "); {
		case i == 0 && (l == "# v2 git bundle" || l == "# v3 git bundle"):
		case i == 0:
			return "", nil, errors.New("the file isn't one with commits")
		case l == "":
			if commit == "" {
				return "", nil, errors.New("the file holds no branch")
			}
			return commit, before, nil
		case l[0] == '@' && (l == "@object-format=sha1" || l == "@object-format=sha256"):
		case l[0] == '-' && objectID.MatchString(strings.SplitN(l[1:], " ", 2)[0]):
			before = append(before, strings.SplitN(l[1:], " ", 2)[0])
		case commit == "" && objectID.MatchString(id) && name == ref:
			commit = id
		default:
			return "", nil, fmt.Errorf("the file with the commits has an unexpected line %.100q", l)
		}
	}
}
