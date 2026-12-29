package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/codexhome"
)

// Files in folders an agent can write in (0256).
//
// The agent works in a sandbox; the runner does not. A path the agent can
// change, such as its outbox, may have become a symlink since the runner
// last looked, also while the runner looks (a live process stays up). So
// the runner reaches these files through an os.Root, a handle on the
// folder that no link leads out of, opens them without following a link,
// and sends the bytes it checked, not whatever the path names later.

// outFile is a file to attach to a reply: name in dir.
type outFile struct {
	dir  *os.Root
	name string
	// outbox: it is moved to outbox/sent after the upload.
	outbox bool
}

// open opens the file for reading. A link, a folder or a FIFO is refused.
func (f outFile) open() (*os.File, int64, error) { return openRegular(f.dir, f.name) }

// hash is the SHA-256 of the file's bytes.
func (f outFile) hash() (sum [32]byte, err error) {
	h, _, err := f.open()
	if err != nil {
		return sum, err
	}
	defer h.Close()
	w := sha256.New()
	if _, err := io.Copy(w, h); err != nil {
		return sum, err
	}
	return [32]byte(w.Sum(nil)), nil
}

// uploadOut uploads f to room, with the secrets in a text file replaced; it
// reports the kinds replaced.
func uploadOut(ctx context.Context, c *client.Client, room string, f outFile) (*client.Asset, []string, error) {
	h, size, err := f.open()
	if err != nil {
		return nil, nil, err
	}
	defer h.Close()
	body, size, kinds, err := redactedBody(h, size)
	if err != nil {
		return nil, kinds, err
	}
	as, _, err := c.UploadFrom(ctx, room, body, size, f.name, "")
	return as, kinds, err
}

// openRegular opens the regular file name in dir, never through a link in
// its last part.
func openRegular(dir *os.Root, name string) (*os.File, int64, error) {
	h, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, 0, err
	}
	st, err := h.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", name)
	}
	if err != nil {
		h.Close()
		return nil, 0, err
	}
	return h, st.Size(), nil
}

// readIn reads the regular file name in dir (see openRegular), up to limit bytes.
func readIn(dir *os.Root, name string, limit int64) ([]byte, error) {
	h, size, err := openRegular(dir, name)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	if size > limit {
		return nil, fmt.Errorf("%s is too large", name)
	}
	return io.ReadAll(io.LimitReader(h, limit))
}

// readRegular is readIn for a file in the folder at path.
func readRegular(path, name string, limit int64) ([]byte, error) {
	r, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return readIn(r, name, limit)
}

// realDir makes name in dir a folder of its own, replacing a link or file
// the agent put there, and opens it.
func realDir(dir *os.Root, name string) (*os.Root, error) {
	fi, err := dir.Lstat(name)
	if err == nil && !fi.IsDir() {
		if err := dir.Remove(name); err != nil {
			return nil, err
		}
		err = os.ErrNotExist
	}
	if errors.Is(err, os.ErrNotExist) {
		err = dir.Mkdir(name, 0o700)
	}
	if err != nil {
		return nil, err
	}
	return dir.OpenRoot(name)
}

// openOutbox opens the outbox at path, making it if it is missing. Its
// parent is the agent's scratch folder, whose own name is in a folder no
// agent can write in.
func openOutbox(path string) (*os.Root, error) {
	w, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer w.Close()
	return realDir(w, filepath.Base(path))
}

// newDir makes path a new, empty folder, removing what was there, and opens
// it. path's parent is a folder whose own name no agent can change.
func newDir(path string) (*os.Root, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	p, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer p.Close()
	name := filepath.Base(path)
	if err := p.RemoveAll(name); err != nil {
		return nil, err
	}
	if err := p.Mkdir(name, 0o700); err != nil {
		return nil, err
	}
	return p.OpenRoot(name)
}

// listFiles lists the regular, non-hidden, non-empty files at the top of
// dir, those changed since the time given if it is not zero.
func listFiles(dir *os.Root, since time.Time) []string {
	d, err := dir.Open(".")
	if err != nil {
		return nil
	}
	defer d.Close()
	ents, _ := d.ReadDir(-1)
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".") || !e.Type().IsRegular() {
			continue
		}
		fi, err := dir.Lstat(e.Name())
		if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 ||
			!since.IsZero() && fi.ModTime().Before(since.Add(-time.Second)) {
			continue
		}
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

// codexImages opens the folder of the images Codex made in session. Codex
// keeps them in the agent's own mirror of CODEX_HOME, which the agent can
// change, so a link there is not followed.
func codexImages(mirror codexhome.Mirror, session string) (*os.Root, error) {
	h, err := os.OpenRoot(mirror.Dir)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	return h.OpenRoot(filepath.Join("generated_images", session))
}

// moveAside moves outbox files into outbox/<sub>.
func moveAside(files []outFile, sub string) {
	for _, f := range files {
		if !f.outbox {
			continue
		}
		d, err := realDir(f.dir, sub)
		if err != nil {
			continue
		}
		name := f.name
		if _, err := d.Lstat(name); err == nil {
			ext := filepath.Ext(name)
			name = strings.TrimSuffix(name, ext) + "-" + time.Now().UTC().Format("20060102-150405") + ext
		}
		d.Close()
		_ = f.dir.Rename(f.name, filepath.Join(sub, name))
	}
}

// maxRedactSize bounds the files scanned for secrets; larger text files are
// scanned up to this size and refused if a secret shows up.
const maxRedactSize = 16 << 20

// redactedBody is what to upload of an open file: its bytes, with the
// secrets in a text file replaced. The bytes are read once (up to
// maxRedactSize), so what was scanned is what is sent.
func redactedBody(h io.ReadSeeker, size int64) (io.ReadSeeker, int64, []string, error) {
	b, err := io.ReadAll(io.LimitReader(h, maxRedactSize+1))
	if err != nil {
		return nil, 0, nil, err
	}
	big := len(b) > maxRedactSize
	if big {
		b = b[:maxRedactSize]
	}
	var kinds []string
	if looksText(b) {
		var clean string
		if clean, kinds = Redact(string(b)); len(kinds) > 0 {
			if big {
				return nil, 0, kinds, fmt.Errorf("it holds what looks like a secret (%s) and is too large to replace it", strings.Join(kinds, ", "))
			}
			b = []byte(clean)
		}
	}
	if big {
		_, err := h.Seek(0, io.SeekStart)
		return h, size, nil, err
	}
	return bytes.NewReader(b), int64(len(b)), kinds, nil
}
