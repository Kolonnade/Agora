package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestConfigSetURLKeepsKeyHome: the stored key is never sent to another
// server than the one it was stored for (0231).
func TestConfigSetURLKeepsKeyHome(t *testing.T) {
	home := kolotest.New()
	defer home.Close()
	var asked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	defer other.Close()
	ta := configured(t, home)
	cfg := filepath.Join(ta.dir, "config.json")
	before, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"config", "set", "--url", other.URL},
		{"config", "set", "--url", other.URL, "--no-verify"},
		{"config", "set", "--url", other.URL, "--dir", ta.dir, "--run", "true"},
	} {
		if code := ta.do(args...); code != exitUsage || !strings.Contains(ta.errb.String(), "--key -") || strings.Contains(ta.errb.String(), kolotest.Key) {
			t.Errorf("%v: %d %s", args, code, ta.errb)
		}
		if after, _ := os.ReadFile(cfg); string(after) != string(before) {
			t.Fatalf("%v changed the settings: %s", args, after)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the other server got %d request(s)", n)
	}
	// The same server, written differently, keeps its key.
	if code := ta.do("config", "set", "--url", home.URL+"/"); code != 0 || !strings.Contains(ta.out.String(), "@brennan/fizz") {
		t.Errorf("same server: %d %s %s", code, ta.out, ta.errb)
	}
	// With its own key, the other server is fine.
	if code := ta.do("config", "set", "--url", other.URL, "--key", kolotest.Key); code != 0 || asked.Load() == 0 {
		t.Errorf("with a key: %d %s", code, ta.errb)
	}
	// A key left in the store without settings has no known server.
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}
	n := asked.Load()
	if code := ta.do("config", "set", "--url", other.URL); code != exitUsage || asked.Load() != n {
		t.Errorf("key without a server: %d %s", code, ta.errb)
	}
}

func TestSameServer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"https://a.example", "https://A.example:443/x", true},
		{"https://a.example", "https://a.example.evil.example", false},
		{"https://a.example", "http://a.example", false},
		{"https://a.example", "https://a.example:8443", false},
		{"", "", false},
		{"", "https://a.example", false},
	} {
		if got := sameServer(c.a, c.b); got != c.want {
			t.Errorf("sameServer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// TestNoBlanketKoloPermission: what we tell people to paste never allows
// an agent all of kolo (0231).
func TestNoBlanketKoloPermission(t *testing.T) {
	bad := "Bash(kolo" + ":*)"
	for _, dir := range []string{"../../docs", "../../skills", "../../internal/discovery", "../../internal/web", "."} {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			// upgrading.md names the old example, to say it must go.
			if err != nil || d.IsDir() || strings.HasSuffix(p, "_test.go") || d.Name() == "upgrading.md" {
				return err
			}
			b, err := os.ReadFile(p)
			if err == nil && strings.Contains(string(b), bad) {
				t.Errorf("%s allows %s", p, bad)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
