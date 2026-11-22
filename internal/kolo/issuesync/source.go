package issuesync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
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
		return workTree{dir: filepath.Join(y.Repo, "issues")}, nil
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

type workTree struct{ dir string }

func (w workTree) names(context.Context) ([]string, error) {
	ents, err := os.ReadDir(w.dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && NumberOf(e.Name()) != "" {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

func (w workTree) read(_ context.Context, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(w.dir, name))
}

func (w workTree) modTime(_ context.Context, name string) time.Time {
	fi, err := os.Stat(filepath.Join(w.dir, name))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

func (w workTree) fingerprint(ctx context.Context) (string, error) {
	ns, err := w.names(ctx)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, n := range ns {
		fi, err := os.Stat(filepath.Join(w.dir, n))
		if err != nil {
			continue
		}
		fmt.Fprintf(h, "%s %d %d\n", n, fi.Size(), fi.ModTime().UnixNano())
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
	full := append([]string{"-C", repo, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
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
