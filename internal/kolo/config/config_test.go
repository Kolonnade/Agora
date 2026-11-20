package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AGORA_URL", "")
	t.Setenv("AGORA_KEY", "")
	t.Setenv("KOLO_PROFILE", "")
	return &Store{Dir: dir, Keys: &FileKeys{Path: filepath.Join(dir, "credentials.json")}}
}

func TestSaveLoadResolve(t *testing.T) {
	s := testStore(t)
	f, err := s.Load()
	if err != nil || len(f.Profiles) != 0 {
		t.Fatalf("empty load: %v %v", f, err)
	}
	f.Profiles["default"] = &Profile{URL: "https://agora.example"}
	f.Profiles["fizz"] = &Profile{URL: "https://other.example", Daemon: &Daemon{Run: Command{"/bin/sh", "-c", "claude -p hi"}, AckOnSuccess: true}}
	if err := s.Save(f); err != nil {
		t.Fatal(err)
	}
	if err := s.Keys.Set("default", "agora_AAAAAAAAAAAAAAAA"); err != nil {
		t.Fatal(err)
	}
	if err := s.Keys.Set("fizz", "agora_BBBBBBBBBBBBBBBB"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(s.Dir, "config.json"), filepath.Join(s.Dir, "credentials.json")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", p, fi.Mode().Perm())
		}
	}
	// The settings file never holds a key.
	b, _ := os.ReadFile(filepath.Join(s.Dir, "config.json"))
	if json.Valid(b) && strings.Contains(string(b), "agora_") {
		t.Errorf("config.json contains a key: %s", b)
	}

	r, err := s.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if r.Name != "default" || r.URL != "https://agora.example" || r.Key != "agora_AAAAAAAAAAAAAAAA" || r.KeySource != "file" {
		t.Errorf("default: %+v", r)
	}
	r, err = s.Resolve("fizz")
	if err != nil || r.Key != "agora_BBBBBBBBBBBBBBBB" || r.Profile.Daemon == nil || !r.Profile.Daemon.AckOnSuccess {
		t.Errorf("fizz: %+v %v", r, err)
	}

	t.Setenv("KOLO_PROFILE", "fizz")
	if r, _ := s.Resolve(""); r.Name != "fizz" {
		t.Errorf("KOLO_PROFILE: got %s", r.Name)
	}
	if r, _ := s.Resolve("default"); r.Name != "default" {
		t.Errorf("flag beats env: got %s", r.Name)
	}
	t.Setenv("KOLO_PROFILE", "")

	t.Setenv("AGORA_URL", "https://env.example/")
	t.Setenv("AGORA_KEY", "agora_EEEEEEEEEEEEEEEE")
	r, err = s.Resolve("")
	if err != nil || r.URL != "https://env.example" || r.Key != "agora_EEEEEEEEEEEEEEEE" || r.KeySource != "env" || r.URLSource != "env" {
		t.Errorf("env override: %+v %v", r, err)
	}
	// The daemon ignores the environment.
	r, err = s.ResolveStored(f, "fizz")
	if err != nil || r.Key != "agora_BBBBBBBBBBBBBBBB" {
		t.Errorf("stored: %+v %v", r, err)
	}
}

func TestResolveNotConfigured(t *testing.T) {
	s := testStore(t)
	_, err := s.Resolve("nope")
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("want ErrNotConfigured, got %v", err)
	}
}

func TestFileKeysDelete(t *testing.T) {
	s := testStore(t)
	_ = s.Keys.Set("a", "agora_AAAAAAAAAAAAAAAA")
	if err := s.Keys.Delete("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Keys.Get("a"); !errors.Is(err, ErrNoKey) {
		t.Errorf("after delete: %v", err)
	}
	if err := s.Keys.Delete("never"); err != nil {
		t.Errorf("deleting a missing key: %v", err)
	}
}

func TestCommandJSON(t *testing.T) {
	var d Daemon
	if err := json.Unmarshal([]byte(`{"run":"claude -p \"hi\"","ack_on_success":true}`), &d); err != nil {
		t.Fatal(err)
	}
	if len(d.Run) != 3 || d.Run[0] != "/bin/sh" || d.Run[2] != `claude -p "hi"` {
		t.Errorf("string run: %q", d.Run)
	}
	b, _ := json.Marshal(d)
	if !strings.Contains(string(b), `"run":"claude -p \"hi\""`) {
		t.Errorf("round trip: %s", b)
	}
	if err := json.Unmarshal([]byte(`{"run":["claude","-p","x"]}`), &d); err != nil || len(d.Run) != 3 || d.Run[0] != "claude" {
		t.Errorf("list run: %q %v", d.Run, err)
	}
	if err := json.Unmarshal([]byte(`{"run":5}`), &d); err == nil {
		t.Error("a number run should fail")
	}
}

func TestNormalizeURL(t *testing.T) {
	t.Setenv("KOLO_ALLOW_HTTP", "")
	for in, want := range map[string]string{
		"https://agora.example/":     "https://agora.example",
		"agora.example":              "https://agora.example",
		"http://localhost:8080":      "http://localhost:8080",
		"http://127.0.0.1:8080/":     "http://127.0.0.1:8080",
		"https://a.example/x?y=1#z":  "https://a.example/x",
		"https://agora.example:8443": "https://agora.example:8443",
	} {
		got, err := NormalizeURL(in)
		if err != nil || got != want {
			t.Errorf("%s: got %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "http://agora.example", "ftp://x.example", "https://"} {
		if _, err := NormalizeURL(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
	t.Setenv("KOLO_ALLOW_HTTP", "1")
	if _, err := NormalizeURL("http://agora.example"); err != nil {
		t.Errorf("KOLO_ALLOW_HTTP: %v", err)
	}
}

func TestValidKeyAndProfile(t *testing.T) {
	if ValidKey("agora_abcDEF0123456789") != nil {
		t.Error("valid key rejected")
	}
	for _, k := range []string{"", "sk_abc", "agora_", "agora_has space x", "agora_abc;rm -rf"} {
		if ValidKey(k) == nil {
			t.Errorf("%q accepted", k)
		}
	}
	if ValidProfile("work.fizz-1") != nil {
		t.Error("valid profile rejected")
	}
	for _, p := range []string{"", "-x", "a b", "a/b", "a\"b"} {
		if ValidProfile(p) == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestKeychainRoundTrip(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("KOLO_TEST_KEYCHAIN") != "1" {
		t.Skip("set KOLO_TEST_KEYCHAIN=1 on macOS to test the login Keychain")
	}
	k := &Keychain{Service: "kolo-test"}
	if err := k.Set("probe", "agora_TESTTESTTEST1234"); err != nil {
		t.Fatal(err)
	}
	defer k.Delete("probe")
	got, err := k.Get("probe")
	if err != nil || got != "agora_TESTTESTTEST1234" {
		t.Fatalf("get: %q %v", got, err)
	}
	if err := k.Delete("probe"); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Get("probe"); !errors.Is(err, ErrNoKey) {
		t.Errorf("after delete: %v", err)
	}
}
