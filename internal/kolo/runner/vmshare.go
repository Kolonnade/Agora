package runner

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// What a VM gets of a folder an agent shares is a copy: tart opens the folder
// by its name, outside the sandbox, and until then the agent could have put a
// link to any of the owner's folders there.

const (
	shareMax = 100000
	// shareBytes is how much is copied when the disk can't clone.
	shareBytes = 4 << 30
)

// copyShare copies the folder at path, which is in root, to a new folder of
// kolo's own. allow is asked about each file and folder by its path. done
// removes the copy.
func (r *Runner) copyShare(root, path string, allow func(p string, d fs.FileInfo, link string) error) (dir string, done func(), err error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", nil, err
	}
	from, err := os.OpenRoot(root)
	if err != nil {
		return "", nil, err
	}
	defer from.Close()
	src, err := openFolder(from, rel)
	if err != nil {
		return "", nil, err
	}
	defer src.Close()
	in := filepath.Join(r.Dir, ".vm-shares")
	if err := os.MkdirAll(in, 0o700); err != nil {
		return "", nil, err
	}
	// What a crash left behind; a lease ends long before.
	if es, err := os.ReadDir(in); err == nil {
		for _, e := range es {
			if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 24*time.Hour {
				_ = os.RemoveAll(filepath.Join(in, e.Name()))
			}
		}
	}
	dir = filepath.Join(in, rand.Text())
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, err
	}
	done = func() { _ = os.RemoveAll(dir) }
	to, err := os.OpenRoot(dir)
	if err != nil {
		done()
		return "", nil, err
	}
	defer to.Close()
	c := &shareCopy{to: to, path: path, allow: allow, left: shareBytes}
	if err := c.folder(src, "."); err != nil {
		done()
		return "", nil, err
	}
	return dir, done, nil
}

// openFolder opens the folder rel in r, by one name after the other: a link in
// the place of any of them is refused, also one that leads to another folder in
// r, where what allow says about the names wouldn't count.
func openFolder(r *os.Root, rel string) (*os.Root, error) {
	d, err := r.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	for _, n := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		if n == "." {
			continue
		}
		fi, err := d.Lstat(n)
		if err == nil {
			// The deny list is asked about the name on the disk, and a Mac's
			// disk also opens it by others: in capitals, or another form of
			// the same letters.
			err = nameOnDisk(d, n)
		}
		if err == nil && !fi.IsDir() {
			err = fmt.Errorf("%s is not a folder", n)
		}
		var in *os.Root
		if err == nil {
			in, err = d.OpenRoot(n)
		}
		if err == nil {
			if now, serr := in.Stat("."); serr != nil || !os.SameFile(fi, now) {
				in.Close()
				err = fmt.Errorf("%s was replaced while it was opened", n)
			}
		}
		d.Close()
		if err != nil {
			return nil, err
		}
		d = in
	}
	return d, nil
}

// nameOnDisk checks that the folder d has an entry with exactly this name.
func nameOnDisk(d *os.Root, name string) error {
	if name == ".." {
		return errors.New("a path with .. can't be shared")
	}
	f, err := d.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		names, err := f.Readdirnames(1000)
		if slices.Contains(names, name) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%q is written differently on the disk; give the name as ls shows it", name)
		}
	}
}

type shareCopy struct {
	to    *os.Root
	path  string
	allow func(p string, d fs.FileInfo, link string) error
	n     int
	left  int64
}

// folder copies what is in src to rel. src was opened under the name that allow
// was asked about.
func (c *shareCopy) folder(src *os.Root, rel string) error {
	d, err := src.Open(".")
	if err != nil {
		return err
	}
	es, err := d.ReadDir(shareMax + 1)
	d.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	for _, e := range es {
		if c.n++; c.n > shareMax {
			return fmt.Errorf("more than %d files; share a smaller folder (an export of what the VM needs)", shareMax)
		}
		p := filepath.Join(rel, e.Name())
		fi, err := src.Lstat(e.Name())
		if err != nil {
			return err
		}
		link := ""
		if fi.Mode()&fs.ModeSymlink != 0 {
			if link, err = src.Readlink(e.Name()); err != nil {
				return err
			}
		}
		if err := c.allow(filepath.Join(c.path, p), fi, link); err != nil {
			return err
		}
		switch {
		case link != "":
			err = c.to.Symlink(link, p) // the VM follows it in its own disk
		case fi.IsDir():
			var in *os.Root
			if in, err = openFolder(src, e.Name()); err != nil {
				return err
			}
			if err = c.to.Mkdir(p, 0o700); err == nil {
				err = c.folder(in, p)
			}
			in.Close()
		case fi.Mode().IsRegular():
			err = c.file(src, e.Name(), p)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// file copies one regular file; the VM's user may read it.
func (c *shareCopy) file(src *os.Root, name, rel string) error {
	f, size, err := openRegular(src, name)
	if err != nil {
		return err
	}
	defer f.Close()
	mode := os.FileMode(0o600)
	if fi, err := f.Stat(); err == nil {
		mode = fi.Mode().Perm() | 0o600
	}
	if cloneFile(f, c.to, rel) == nil {
		return c.to.Chmod(rel, mode)
	}
	if c.left -= size; c.left < 0 {
		return errors.New("more than 4 GB to copy; share a smaller folder (an export of what the VM needs)")
	}
	out, err := c.to.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(f, size))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}
