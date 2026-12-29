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
	"strings"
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
	cmd := exec.CommandContext(ctx, w.Bin, w.Args...)
	cmd.Dir, cmd.WaitDelay = clone, 5*time.Second
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin", "HOME=" + out, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C"}
	if b, err := cmd.CombinedOutput(); err != nil {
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
// copied out of its reach, its head is checked, and git checks every object, all
// in one pack (unpackLimit), so that none of a refused file stays. Nothing else
// in the checkout changes.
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
	if commit, err = bundleHead(file, "refs/heads/"+branch); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, bundleTime)
	defer cancel()
	if _, err := r.gitRun(ctx, checkout, "-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "-c", "fetch.writeCommitGraph=false", "-c", "fetch.unpackLimit=1", "-c", "transfer.unpackLimit=1", "-c", "gc.auto=0", "-c", "maintenance.auto=false",
		"-c", "pack.threads=2", "-c", "core.bigFileThreshold=8m", "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--no-auto-maintenance", "--no-prune",
		file, "+refs/heads/"+branch+":"+ref); err != nil {
		return "", err
	}
	got, err := r.gitRun(ctx, checkout, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil || got != commit {
		return "", fmt.Errorf("%s is %q after the commits came over, not %s", ref, got, commit)
	}
	return commit, nil
}

// bundleHead checks the head of the bundle in file: one branch, ref, and
// nothing git would have to take from elsewhere. It returns its commit.
func bundleHead(file, ref string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b := bufio.NewReader(io.LimitReader(f, 1<<20))
	commit := ""
	for i := 0; ; i++ {
		l, err := b.ReadString('\n')
		if err != nil {
			return "", errors.New("the file with the commits is damaged")
		}
		l = strings.TrimSuffix(l, "\n")
		switch id, name, _ := strings.Cut(l, " "); {
		case i == 0 && (l == "# v2 git bundle" || l == "# v3 git bundle"):
		case i == 0:
			return "", errors.New("the file isn't one with commits")
		case l == "":
			if commit == "" {
				return "", errors.New("the file holds no branch")
			}
			return commit, nil
		case l[0] == '@' && (l == "@object-format=sha1" || l == "@object-format=sha256"):
		case l[0] == '-' && objectID.MatchString(strings.SplitN(l[1:], " ", 2)[0]):
		case commit == "" && objectID.MatchString(id) && name == ref:
			commit = id
		default:
			return "", fmt.Errorf("the file with the commits has an unexpected line %.100q", l)
		}
	}
}
