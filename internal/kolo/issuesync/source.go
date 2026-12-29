package issuesync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/gitstatus"
)

// Where the sync reads issues/ from (0051): the checkout's working copy
// (what kolo task issues has always read), or a git ref such as main or
// origin/main, so a sync that runs on its own sees what was committed and
// pushed, not whatever is half-edited in the working copy.
type source interface {
	// names lists the issue files (NNNN.md) in issues/, sorted.
	names(ctx context.Context) ([]string, error)
	read(ctx context.Context, name string) ([]byte, error)
	// modTime is when the file last changed (zero if unknown): the file's
	// mtime, or the time of the last commit on the ref that changed it.
	modTime(ctx context.Context, name string) time.Time
	// fingerprint changes whenever any issue file does.
	fingerprint(ctx context.Context) (string, error)
}

func (y *Syncer) source() (source, error) {
	if y.Ref == "" {
		return workTree{repo: y.Repo}, nil
	}
	if err := CheckRef(y.Ref); err != nil {
		return nil, err
	}
	return gitRef{repo: y.Repo, ref: y.Ref}, nil
}

// CheckRef refuses a ref git could read as an option or a revision range.
func CheckRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " \t\n:^~?*[\\") || strings.Contains(ref, "..") {
		return fmt.Errorf("issue sync: %q is not a branch or ref name", ref)
	}
	return nil
}

// maxIssue is the size of the largest issue file that is read.
const maxIssue = 16 << 20

type workTree struct{ repo string }

// open opens the issues folder. An agent can change the checkout: a link in
// the folder's place, which could lead to another project's issues, is refused.
func (w workTree) open() (*os.Root, error) {
	r, err := os.OpenRoot(w.repo)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	fi, err := r.Lstat("issues")
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("issue sync: %s is not a folder", filepath.Join(w.repo, "issues"))
	}
	d, err := r.OpenRoot("issues")
	if err != nil {
		return nil, err
	}
	if now, err := d.Stat("."); err != nil || !os.SameFile(fi, now) {
		d.Close()
		return nil, errors.New("issue sync: the issues folder was replaced")
	}
	return d, nil
}

// files are the issue files in the folder, sorted by name.
func (w workTree) files(d *os.Root) ([]fs.FileInfo, error) {
	f, err := d.Open(".")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ents, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var out []fs.FileInfo
	for _, e := range ents {
		if NumberOf(e.Name()) == "" {
			continue
		}
		if fi, err := d.Lstat(e.Name()); err == nil && fi.Mode().IsRegular() {
			out = append(out, fi)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, nil
}

func (w workTree) names(context.Context) ([]string, error) {
	d, err := w.open()
	if err != nil {
		return nil, err
	}
	defer d.Close()
	fs, err := w.files(d)
	var out []string
	for _, f := range fs {
		out = append(out, f.Name())
	}
	return out, err
}

func (w workTree) read(_ context.Context, name string) ([]byte, error) {
	d, err := w.open()
	if err != nil {
		return nil, err
	}
	defer d.Close()
	// No link here either, and no waiting for a pipe.
	f, err := d.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() || fi.Size() > maxIssue {
		return nil, fmt.Errorf("issue sync: %s is not a file, or too large", name)
	}
	return io.ReadAll(io.LimitReader(f, maxIssue))
}

func (w workTree) modTime(_ context.Context, name string) time.Time {
	d, err := w.open()
	if err != nil {
		return time.Time{}
	}
	defer d.Close()
	fi, err := d.Lstat(name)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

func (w workTree) fingerprint(context.Context) (string, error) {
	d, err := w.open()
	if err != nil {
		return "", err
	}
	defer d.Close()
	fs, err := w.files(d)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, f := range fs {
		fmt.Fprintf(h, "%s %d %d\n", f.Name(), f.Size(), f.ModTime().UnixNano())
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type gitRef struct{ repo, ref string }

func (g gitRef) names(ctx context.Context) ([]string, error) {
	out, err := Git(ctx, g.repo, "ls-tree", "-z", "--full-tree", g.ref, "--", "issues/")
	if err != nil {
		return nil, err
	}
	var ns []string
	for _, ent := range strings.Split(string(out), "\x00") {
		// <mode> SP <type> SP <object> TAB <path>
		meta, path, ok := strings.Cut(ent, "\t")
		if !ok || !strings.Contains(meta, " blob ") {
			continue
		}
		name := strings.TrimPrefix(path, "issues/")
		if name != path && NumberOf(name) != "" && !strings.Contains(name, "/") {
			ns = append(ns, name)
		}
	}
	sort.Strings(ns)
	return ns, nil
}

func (g gitRef) read(ctx context.Context, name string) ([]byte, error) {
	return Git(ctx, g.repo, "cat-file", "blob", g.ref+":issues/"+name)
}

func (g gitRef) modTime(ctx context.Context, name string) time.Time {
	out, err := Git(ctx, g.repo, "log", "-1", "--format=%ct", g.ref, "--", "issues/"+name)
	if err != nil {
		return time.Time{}
	}
	s, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(s, 0)
}

func (g gitRef) fingerprint(ctx context.Context) (string, error) {
	out, err := Git(ctx, g.repo, "rev-parse", "--verify", "--quiet", g.ref+":issues")
	if err != nil {
		return "", fmt.Errorf("%s has no issues/ folder at %s", g.repo, g.ref)
	}
	return strings.TrimSpace(string(out)), nil
}

// Git runs git in repo with hooks, fsmonitor and prompts off, and returns
// its output.
func Git(ctx context.Context, repo string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	pin, err := gitstatus.Pin(repo)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	full := append([]string{"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "safe.bareRepository=explicit"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = repo
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"), pin...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("git %s: %s", args[0], firstLine(msg))
	}
	return out, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
