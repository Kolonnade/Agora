// Package update replaces the running kolo with the build an Agora server
// serves at <server>/downloads/kolo-<os>-<arch>.
//
// The server lists the builds' SHA-256 sums at <server>/downloads/SHA256SUMS.
// kolo is out of date when the sum of its own executable differs from the
// listed one; no version strings are compared. A download is installed only
// when its sum matches the list, and it replaces the executable with a rename
// in the same folder, so a failed update leaves the old kolo in place.
package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// maxBinary bounds a download (kolo is about 15 MB).
const maxBinary = 200 << 20

// Asset is the download name for this OS and CPU, e.g. kolo-darwin-arm64.
func Asset() string { return "kolo-" + runtime.GOOS + "-" + runtime.GOARCH }

// Status is the result of Check.
type Status struct {
	// Exe is the running executable, with symlinks resolved.
	Exe string
	// Have is Exe's SHA-256 sum; Want is the server's for Asset.
	Have, Want string
	// URL is the download.
	URL string
}

// Current reports whether the running kolo is the server's build.
func (s *Status) Current() bool { return s.Have == s.Want }

// Executable is the running kolo's path, with symlinks resolved.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// Check compares the running executable with the server's build. base is
// the server URL; hc may be nil.
func Check(ctx context.Context, hc *http.Client, base string) (*Status, error) {
	exe, err := Executable()
	if err != nil {
		return nil, err
	}
	return check(ctx, hc, base, exe)
}

func check(ctx context.Context, hc *http.Client, base, exe string) (*Status, error) {
	base = strings.TrimSuffix(base, "/")
	want, err := listedSum(ctx, client(hc), base+"/downloads/SHA256SUMS", Asset())
	if err != nil {
		return nil, err
	}
	have, err := fileSum(exe)
	if err != nil {
		return nil, err
	}
	return &Status{Exe: exe, Have: have, Want: want, URL: base + "/downloads/" + Asset()}, nil
}

// Apply downloads s.URL, checks it against s.Want and puts it in place of
// s.Exe. It does nothing when s is current.
func Apply(ctx context.Context, hc *http.Client, s *Status) error {
	if s.Current() {
		return nil
	}
	dir := filepath.Dir(s.Exe)
	tmp, err := os.CreateTemp(dir, ".kolo-update-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("cannot write to %s (%v); run kolo update as the folder's owner (for /usr/local/bin: sudo kolo update), or install kolo into ~/.local/bin", dir, err)
		}
		return err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	if err := download(ctx, client(hc), s.URL, tmp, s.Want); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.Exe)
}

func client(hc *http.Client) *http.Client {
	if hc != nil {
		return hc
	}
	return http.DefaultClient
}

func get(ctx context.Context, hc *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%s: not found (this server does not serve kolo downloads)", url)
		}
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return resp, nil
}

// listedSum is name's sum in a SHA256SUMS file ("<hex>  <name>" lines).
func listedSum(ctx context.Context, hc *http.Client, url, name string) (string, error) {
	resp, err := get(ctx, hc, url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 1<<20))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			if b, err := hex.DecodeString(f[0]); err == nil && len(b) == sha256.Size {
				return strings.ToLower(f[0]), nil
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("%s lists no build for %s", url, name)
}

func download(ctx context.Context, hc *http.Client, url string, w io.Writer, want string) error {
	resp, err := get(ctx, hc, url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, maxBinary+1))
	if err != nil {
		return err
	}
	if n > maxBinary {
		return fmt.Errorf("%s: larger than %d bytes", url, maxBinary)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("%s: checksum mismatch (got %s, want %s); nothing was installed", url, got, want)
	}
	return nil
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
