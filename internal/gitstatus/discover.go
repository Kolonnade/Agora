package gitstatus

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Remotes lists the normalized remotes of the checkout in dir, read from
// its git config file (no git process runs). A worktree's or submodule's
// .git file is followed to the repository it belongs to.
func Remotes(dir string) []string {
	cfg := configFile(dir)
	if cfg == "" {
		return nil
	}
	f, err := openFile(cfg)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	seen := map[string]bool{}
	inRemote := false
	sc := bufio.NewScanner(&limitedReader{f: f, n: 1 << 20})
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			inRemote = strings.HasPrefix(line, "[remote ")
			continue
		}
		if !inRemote {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "url") {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"`)
		if n, err := NormalizeRemote(v); err == nil && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// openFile opens a regular file. An agent may have put a pipe there, which
// would never end.
func openFile(p string) (*os.File, error) {
	return regular(os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0))
}

func regular(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("not a regular file")
	}
	return f, nil
}

// readFile is what such a file holds, up to 64 KB.
func readFile(p string) ([]byte, error) {
	f, err := openFile(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// readIn is readFile for a file in r.
func readIn(r *os.Root, name string) ([]byte, error) {
	f, err := regular(r.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

type limitedReader struct {
	f *os.File
	n int
}

func (l *limitedReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("config too large")
	}
	if len(p) > l.n {
		p = p[:l.n]
	}
	n, err := l.f.Read(p)
	l.n -= n
	return n, err
}

// configFile finds the git config for the checkout in dir ("" if dir is
// not a checkout).
func configFile(dir string) string {
	dotgit := filepath.Join(dir, ".git")
	fi, err := os.Lstat(dotgit)
	if err != nil {
		return ""
	}
	if fi.IsDir() {
		return filepath.Join(dotgit, "config")
	}
	if !fi.Mode().IsRegular() || fi.Size() > 4096 {
		return ""
	}
	b, err := readFile(dotgit)
	if err != nil {
		return ""
	}
	gd, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return ""
	}
	gd = strings.TrimSpace(gd)
	if !filepath.IsAbs(gd) {
		gd = filepath.Join(dir, gd)
	}
	if c, err := readFile(filepath.Join(gd, "commondir")); err == nil {
		cd := strings.TrimSpace(string(bytes.TrimSpace(c)))
		if !filepath.IsAbs(cd) {
			cd = filepath.Join(gd, cd)
		}
		return filepath.Join(cd, "config")
	}
	return filepath.Join(gd, "config")
}

// HasRemote reports whether the checkout in dir has remote among its
// remotes.
func HasRemote(dir, remote string) bool {
	for _, r := range Remotes(dir) {
		if r == remote {
			return true
		}
	}
	return false
}

// skipDirs are never searched for checkouts.
var skipDirs = map[string]bool{
	"node_modules": true, "vendor": true, ".build": true, "DerivedData": true, "Pods": true, "target": true,
	"dist": true, ".venv": true, "venv": true, "__pycache__": true, ".git": true, "Library": true,
}

// Find looks in each root, up to depth directories down, for checkouts
// with remote among their remotes, and returns them sorted (roots in
// order). It stops at a checkout (no nested repositories), skips hidden
// and build directories, and gives up after budget.
func Find(roots []string, remote string, depth int, budget time.Duration) []string {
	if depth <= 0 {
		depth = 3
	}
	if budget <= 0 {
		budget = time.Second
	}
	start := time.Now()
	var found []string
	seen := map[string]bool{}
	for _, root := range roots {
		if root == "" {
			continue
		}
		root = filepath.Clean(root)
		base := strings.Count(root, string(filepath.Separator))
		var here []string
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			if time.Since(start) > budget {
				return filepath.SkipAll
			}
			if p != root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
				if HasRemote(p, remote) && !seen[p] {
					seen[p] = true
					here = append(here, p)
				}
				return filepath.SkipDir
			}
			if strings.Count(p, string(filepath.Separator))-base >= depth {
				return filepath.SkipDir
			}
			return nil
		})
		sort.Strings(here)
		found = append(found, here...)
	}
	return found
}

// LoadSalt reads the secret that checkout ids are made with from
// dir/git-salt, creating it (0600) the first time.
func LoadSalt(dir string) ([]byte, error) {
	p := filepath.Join(dir, "git-salt")
	if b, err := os.ReadFile(p); err == nil && len(b) >= 16 {
		return b, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return nil, err
	}
	return b, nil
}

// CheckoutID names a checkout without revealing its path: an HMAC of the
// path under a secret that never leaves the machine.
func CheckoutID(salt []byte, dir string) string {
	m := hmac.New(sha256.New, salt)
	m.Write([]byte(filepath.Clean(dir)))
	return hex.EncodeToString(m.Sum(nil))[:16]
}
