package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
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
	growBytes = 4 << 30
	growFiles = 200_000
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
	if err := runGroup(cmd); err != nil {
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
// the owner named, as ref, and returns its commit. The file is an agent's: it is
// copied out of its reach and its head is checked. A repository made for it takes
// the commits first, so that nothing of a refused file, or of a git that was
// stopped, stays in the checkout. Only then does the checkout take them. git
// checks every object both times. Nothing else in the checkout changes.
func (r *Runner) readBundle(ctx context.Context, checkout, out, branch, ref string) (commit string, err error) {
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
	ctx, cancel := context.WithTimeout(ctx, bundleTime)
	defer cancel()
	pin, err := gitstatus.Pin(checkout)
	if err != nil {
		return "", err
	}
	if err := tryBundle(ctx, checkout, filepath.Join(mine, "try"), file, branch, commit, before, pin); err != nil {
		return "", err
	}
	if err := bringGit(ctx, checkout, pin, nil, nil, fetchBundle(file, branch, ref)...); err != nil {
		return "", err
	}
	got, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil || got != commit {
		return "", fmt.Errorf("%s is %q after the commits came over, not %s", ref, got, commit)
	}
	return commit, nil
}

func fetchBundle(file, branch, ref string) []string {
	return []string{"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "-c", "fetch.writeCommitGraph=false", "-c", "fetch.unpackLimit=1", "-c", "transfer.unpackLimit=1", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "pack.threads=2", "-c", "core.bigFileThreshold=8m", "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-maintenance", "--no-prune",
		file, "+refs/heads/" + branch + ":" + ref}
}

// tryBundle takes the commits in file into try, a new repository that borrows
// the checkout's objects, and checks how much each of them would check out.
func tryBundle(ctx context.Context, checkout, try, file, branch, commit string, before, pin []string) error {
	ask := func(args ...string) (string, error) {
		out := capped{max: 1 << 20}
		err := bringGit(ctx, checkout, pin, nil, &out, args...)
		return strings.TrimSpace(out.String()), err
	}
	format, err := ask("rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	common := ""
	for _, v := range pin {
		if d, ok := strings.CutPrefix(v, "GIT_COMMON_DIR="); ok {
			common = d
		}
	}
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
	env := []string{"GIT_DIR=" + try, "GIT_NO_LAZY_FETCH=1"}
	var refs strings.Builder
	for i, c := range before {
		fmt.Fprintf(&refs, "create refs/before/%d %s\n", i, c)
	}
	if err := bringGit(ctx, try, env, strings.NewReader(refs.String()), nil, "update-ref", "--stdin"); err != nil {
		return fmt.Errorf("the commits build on others that the checkout doesn't have: %w", err)
	}
	if err := bringGit(ctx, try, env, nil, nil, fetchBundle(file, branch, "refs/new")...); err != nil {
		return err
	}
	// The owner's own commits say how much is usual.
	own := before[:min(len(before), 4)]
	if h, err := ask("rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err == nil {
		own = append([]string{h}, own...)
	}
	limit, sizes := treeSize{files: growFiles, bytes: growBytes}, true
	for _, c := range own {
		var n treeSize
		if err := bringGit(ctx, try, env, nil, &n, lsTree(c, sizes)...); err != nil && sizes {
			// A checkout can leave out large files (git clone --filter).
			sizes, n = false, treeSize{}
			err = bringGit(ctx, try, env, nil, &n, lsTree(c, sizes)...)
			if err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		limit.files, limit.bytes = max(limit.files, n.files+growFiles), max(limit.bytes, n.bytes+growBytes)
	}
	trees := capped{max: 16 << 20}
	if err := bringGit(ctx, try, env, nil, &trees, "log", "--format=%T", commit, "--not", "--glob=refs/before/*"); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, t := range strings.Fields(trees.String()) {
		if seen[t] {
			continue
		}
		seen[t] = true
		n := treeSize{max: &limit}
		if err := bringGit(ctx, try, env, nil, &n, lsTree(t, sizes)...); n.over {
			return fmt.Errorf("a commit has far more in it than the checkout: over %d files or %d MB", limit.files, limit.bytes>>20)
		} else if err != nil {
			return err
		}
	}
	return nil
}

func lsTree(id string, sizes bool) []string {
	if sizes {
		return []string{"ls-tree", "-r", "-l", "-z", id}
	}
	return []string{"ls-tree", "-r", "-z", id}
}

// treeSize counts what git ls-tree -r -z lists, with -l its bytes too, and stops
// git at max.
type treeSize struct {
	files, bytes int64
	max          *treeSize
	over         bool
	head         []byte // the start of an entry, before the name
	name         bool
}

func (n *treeSize) Write(p []byte) (int, error) {
	for _, c := range p {
		switch {
		case c == 0:
			n.files++
			if f := strings.Fields(string(n.head)); len(f) == 4 {
				size, _ := strconv.ParseInt(f[3], 10, 64)
				if n.bytes += size; n.bytes < 0 {
					n.bytes = math.MaxInt64 / 2
				}
			}
			n.head, n.name = n.head[:0], false
			if n.max != nil && (n.files > n.max.files || n.bytes > n.max.bytes) {
				n.over = true
				return 0, errors.New("too much")
			}
		case n.name:
		case c == '\t':
			n.name = true
		case len(n.head) < 256:
			n.head = append(n.head, c)
		}
	}
	return len(p), nil
}

// bringGit runs git, outside the sandbox, on what came from an agent: with less
// memory for one object, and stopped with all that it started.
func bringGit(ctx context.Context, dir string, env []string, in io.Reader, out io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", append(ownGit(), args...)...)
	cmd.Dir, cmd.Stdin, cmd.Stdout = dir, in, out
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_ALLOC_LIMIT=512m"), env...)
	said := capped{max: 1 << 20}
	cmd.Stderr = &said
	if err := runGroup(cmd); err != nil {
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

// runGroup runs cmd and, when its context ends, stops its children too.
func runGroup(cmd *exec.Cmd) error {
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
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
