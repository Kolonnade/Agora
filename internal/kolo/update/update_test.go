package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// server serves body as this platform's build, listed with listed as its sum.
func server(t *testing.T, body []byte, listed string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downloads/SHA256SUMS":
			w.Write([]byte(strings.Repeat("0", 64) + "  kolo-plan9-mips\n" + listed + "  " + Asset() + "\n"))
		case "/downloads/" + Asset():
			w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func exe(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "kolo")
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCurrent(t *testing.T) {
	p := exe(t, "same build")
	srv := server(t, []byte("same build"), sum([]byte("same build")))
	st, err := check(context.Background(), nil, srv.URL+"/", p)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Current() {
		t.Errorf("want current: %+v", st)
	}
}

func TestApply(t *testing.T) {
	p := exe(t, "old build")
	newer := []byte("new build")
	srv := server(t, newer, sum(newer))
	st, err := check(context.Background(), nil, srv.URL, p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Current() || st.URL != srv.URL+"/downloads/"+Asset() {
		t.Fatalf("status %+v", st)
	}
	if err := Apply(context.Background(), nil, st); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	fi, _ := os.Stat(p)
	if string(b) != "new build" || fi.Mode().Perm() != 0o755 {
		t.Errorf("installed %q mode %v", b, fi.Mode())
	}
	entries, _ := os.ReadDir(filepath.Dir(p))
	if len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

// A download that does not match the listed sum is not installed.
func TestApplyMismatch(t *testing.T) {
	p := exe(t, "old build")
	srv := server(t, []byte("tampered"), sum([]byte("new build")))
	st, err := check(context.Background(), nil, srv.URL, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background(), nil, st); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err %v", err)
	}
	b, _ := os.ReadFile(p)
	entries, _ := os.ReadDir(filepath.Dir(p))
	if string(b) != "old build" || len(entries) != 1 {
		t.Errorf("old kolo changed: %q, %v", b, entries)
	}
}

func TestNoDownloads(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := check(context.Background(), nil, srv.URL, exe(t, "x")); err == nil || !strings.Contains(err.Error(), "does not serve kolo downloads") {
		t.Errorf("err %v", err)
	}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("not-a-sum  " + Asset() + "\n"))
	}))
	defer srv2.Close()
	if _, err := check(context.Background(), nil, srv2.URL, exe(t, "x")); err == nil || !strings.Contains(err.Error(), "lists no build") {
		t.Errorf("err %v", err)
	}
}
