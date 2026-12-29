package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Klimax/filelock"
)

// Default limits on the room files a run downloads (kolo runner's
// --file-limit and --files-limit, in MB).
const (
	DefaultFileLimit  = 25 << 20
	DefaultFilesLimit = 100 << 20
)

// filesPrefix starts the name of every run's files directory.
const filesPrefix = "ag_"

// runFiles is a run's temporary directory for room files (0041):
// <scratch>/ag_XXXXXXXX, made like mktemp -d with mode 0700 inside the
// agent's private scratch directory for the room, so the agent's sandbox
// can use it and other agents' cannot. The runner downloads the trigger's
// attachments there before the CLI starts, the fetch_file tool saves more,
// and the directory is deleted when the run ends however it ends.
//
// The runner writes only through root, a handle on the directory opened
// when it was made: the agent can write in its scratch directory, so a
// path it swapped for a symlink would otherwise lead the runner's writes
// out of it.
type runFiles struct {
	Dir string

	root     *os.Root
	unlock   func()
	c        *client.Client
	fileMax  int64
	totalMax int64

	// task is set for a task's folder (0053), kept between its runs.
	task *taskState

	mu   sync.Mutex
	used int64
}

// errTooLarge is a file over the per-file limit or the run's.
type errTooLarge struct{ msg string }

func (e *errTooLarge) Error() string { return e.msg }

// newRunFiles makes the run's files directory in scratch and locks it, so
// a sweep by another worker of this runner leaves it alone while the run
// lasts.
func newRunFiles(scratch string, c *client.Client, fileMax, totalMax int64) (*runFiles, error) {
	// Through a handle on scratch: a link another run of the agent puts there
	// must not lead out of it.
	sr, err := os.OpenRoot(scratch)
	if err != nil {
		return nil, err
	}
	defer sr.Close()
	name := filesPrefix + rand.Text()
	dir := filepath.Join(scratch, name)
	if err := sr.Mkdir(name, 0o700); err != nil {
		return nil, err
	}
	unlock, ok, err := filelock.TryLockDir(dir)
	if err != nil || !ok {
		os.RemoveAll(dir)
		if err == nil {
			err = errors.New("the new files directory is locked")
		}
		return nil, err
	}
	root, err := sr.OpenRoot(name)
	if err != nil {
		unlock()
		os.RemoveAll(dir)
		return nil, err
	}
	if fileMax <= 0 {
		fileMax = DefaultFileLimit
	}
	if totalMax <= 0 {
		totalMax = DefaultFilesLimit
	}
	return &runFiles{Dir: dir, root: root, unlock: unlock, c: c, fileMax: fileMax, totalMax: totalMax}, nil
}

// Close deletes the directory and everything in it. RemoveAll never
// follows symlinks: if the agent put one where the directory was, only the
// link goes.
func (f *runFiles) Close() {
	if f == nil {
		return
	}
	f.root.Close()
	if f.task != nil {
		// A task's folder stays for its next run (0053).
		_ = f.task.ix.update(func(m map[string]*taskFolder) error {
			if e := m[f.task.key]; e != nil {
				e.LastUsed = time.Now().UTC()
			}
			return nil
		})
		f.unlock()
		return
	}
	_ = os.RemoveAll(f.Dir)
	f.unlock()
}

// sweepFiles removes the files directories that runs which crashed left in
// <dir>/<agent>/<room>/. A directory a run in progress holds (another
// worker's, during a reload) is locked and stays.
func sweepFiles(dir string, logf func(string, ...any)) {
	ms, _ := filepath.Glob(filepath.Join(dir, "*", "*", filesPrefix+"*"))
	n := 0
	for _, p := range ms {
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if !fi.IsDir() {
			// Not ours (an agent's symlink or file): remove the name only.
			if os.Remove(p) == nil {
				n++
			}
			continue
		}
		unlock, ok, err := filelock.TryLockDir(p)
		if err != nil || !ok {
			continue
		}
		if os.RemoveAll(p) == nil {
			n++
		}
		unlock()
	}
	if n > 0 && logf != nil {
		logf("removed %d files folder(s) left by runs that did not finish", n)
	}
}

// safeFileName makes a file name from a room safe to save: a plain base
// name without control characters or path separators, not hidden, at most
// 120 bytes (keeping the extension).
func safeFileName(s string) string {
	s = strings.ReplaceAll(s, "\\", "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20 || r == 0x7f || r == utf8.RuneError:
			return -1
		case r == ':' || r == '/' || r == '\\':
			return '_'
		}
		return r
	}, s)
	s = strings.TrimLeft(strings.TrimSpace(s), ".-")
	s = strings.TrimSpace(s)
	if s == "" {
		return "file"
	}
	const max = 120
	if len(s) > max {
		ext := filepath.Ext(s)
		if len(ext) > 16 {
			ext = ""
		}
		cut := max - len(ext)
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + ext
	}
	return s
}

// idPrefix is the start of an asset id, letters and digits only.
func idPrefix(id string) string {
	var b strings.Builder
	for _, r := range id {
		if b.Len() == 8 {
			break
		}
		if r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "file"
	}
	return b.String()
}

// localName is where an asset is saved: <id-prefix>-[<variant>-]<name>.
func localName(id, variant, filename string) string {
	n := idPrefix(id) + "-"
	if v := safeFileName(variant); variant != "" && v != "file" {
		n += v + "-"
	}
	return n + safeFileName(filename)
}

func mb(n int64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%d KB", (n+1023)>>10)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

// check says whether a file of size bytes (0: unknown) still fits.
func (f *runFiles) check(size int64) error {
	switch {
	case size > f.fileMax:
		return &errTooLarge{fmt.Sprintf("too large (%s; this runner downloads files up to %s)", mb(size), mb(f.fileMax))}
	case size > 0 && f.used+size > f.totalMax:
		return &errTooLarge{fmt.Sprintf("too large for what is left of this run's download limit (%s of %s used)", mb(f.used), mb(f.totalMax))}
	case f.used >= f.totalMax:
		return &errTooLarge{fmt.Sprintf("this run's download limit (%s) is used up", mb(f.totalMax))}
	}
	return nil
}

// Saved is a file saved into a run's files directory.
type Saved struct {
	Path        string `json:"path"`
	AssetID     string `json:"asset_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Variant     string `json:"variant,omitempty"`
}

// Save downloads an asset (the original, or one image variant) into the
// directory with the run token and returns where it is. a is the asset's
// metadata (its filename and size). The file is written to a fresh name,
// mode 0600 (never executable), and then renamed into place.
func (f *runFiles) Save(ctx context.Context, a client.Asset, variant string) (*Saved, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// A task's folder may have it from an earlier run (0053).
	if s := f.reuse(a, variant); s != nil {
		return s, nil
	}
	known := int64(0)
	if variant == "" {
		known = a.Size
	}
	if err := f.check(known); err != nil {
		return nil, err
	}
	body, _, ctype, err := f.c.Download(ctx, a.ID, variant)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmp := ".download-" + hex.EncodeToString(rnd[:])
	out, err := f.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	limit := min(f.fileMax, f.totalMax-f.used)
	n, err := io.Copy(out, io.LimitReader(body, limit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = f.check(n)
		if err == nil {
			err = &errTooLarge{fmt.Sprintf("too large (over %s)", mb(limit))}
		}
	}
	if err != nil {
		_ = f.root.Remove(tmp)
		return nil, err
	}
	name := localName(a.ID, variant, a.Filename)
	// Rename replaces whatever has the name, a symlink included, without
	// following it.
	if err := f.root.Rename(tmp, name); err != nil {
		_ = f.root.Remove(tmp)
		return nil, err
	}
	f.used += n
	s := &Saved{Path: filepath.Join(f.Dir, name), AssetID: a.ID, Filename: a.Filename, ContentType: orStr(ctype, a.ContentType), Size: n, Variant: variant}
	f.recorded(s)
	return s, nil
}

// Prefetch downloads the originals of a message's attachments before the
// CLI starts. It returns, per asset id, the local path or why the file was
// not downloaded ("not downloaded: …").
func (f *runFiles) Prefetch(ctx context.Context, atts []client.Asset, logf func(string, ...any)) map[string]string {
	if len(atts) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out := map[string]string{}
	if f.task != nil {
		// The trigger's files are never evicted to make room.
		f.mu.Lock()
		f.task.keep = map[string]bool{}
		for _, a := range atts {
			f.task.keep[localName(a.ID, "", a.Filename)] = true
		}
		f.mu.Unlock()
	}
	for _, a := range atts {
		if a.ID == "" {
			continue
		}
		if a.Status != "" && a.Status != "ready" {
			out[a.ID] = "not downloaded: the upload is not finished (" + a.Status + ")"
			continue
		}
		s, err := f.Save(ctx, a, "")
		if err != nil {
			var big *errTooLarge
			if errors.As(err, &big) {
				out[a.ID] = "not downloaded: " + big.msg
			} else {
				out[a.ID] = "not downloaded (" + truncate(oneLine(err.Error()), 120) + "); try fetch_file"
				if logf != nil {
					logf("downloading %s: %v", a.ID, err)
				}
			}
			continue
		}
		out[a.ID] = s.Path
	}
	return out
}
