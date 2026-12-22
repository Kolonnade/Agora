package config

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Kolonnade/Klimax/secrets"
)

// testdata/kolo is a configuration folder written by kolo before it used
// Klimax (0199). These tests pin what an installed kolo's keys and settings
// depend on: change an expected value here and people lose them.

// installed copies testdata/kolo to $XDG_CONFIG_HOME/kolo.
func installed(t *testing.T) string {
	t.Helper()
	x := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", x)
	for _, k := range []string{"AGORA_URL", "AGORA_KEY", "KOLO_PROFILE"} {
		t.Setenv(k, "")
	}
	dir := filepath.Join(x, "kolo")
	if err := os.CopyFS(dir, os.DirFS(filepath.Join("testdata", "kolo"))); err != nil {
		t.Fatal(err)
	}
	return dir
}

func sameFile(t *testing.T, dir, name string) {
	t.Helper()
	want, err := os.ReadFile(filepath.Join("testdata", "kolo", name))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s: got\n%s\nwant\n%s", name, got, want)
	}
	if fi, err := os.Stat(p); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("%s: %v %v", name, fi, err)
	}
}

func TestExistingFiles(t *testing.T) {
	dir := installed(t)
	t.Setenv("KOLO_KEYSTORE", "file")
	st, err := Open()
	if err != nil || st.Dir != dir {
		t.Fatalf("%+v %v, want %s", st, err, dir)
	}
	f, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"": "agora_AAAAAAAAAAAAAAAA", "runner": "agora_BBBBBBBBBBBBBBBB"} {
		if r, err := st.Resolve(name); err != nil || r.Key != key || r.KeySource != "file" || r.URL != "https://agora.example" {
			t.Errorf("profile %q: %+v %v", name, r, err)
		}
	}
	mcp := MCPKeyStore(dir)
	if k, err := mcp.Get("mcp-mail"); err != nil || k != "example+/=~._-1" {
		t.Errorf("MCP key %q %v", k, err)
	}

	// Written again, the files are the same to the byte.
	for _, name := range []string{"config.json", "credentials.json", "mcp-keys.json"} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Save(f); err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"work": "agora_AAAAAAAAAAAAAAAA", "runner": "agora_BBBBBBBBBBBBBBBB"} {
		if err := st.Keys.Set(name, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := mcp.Set("mcp-mail", "example+/=~._-1"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.json", "credentials.json", "mcp-keys.json"} {
		sameFile(t, dir, name)
	}
}

// Files that hold null in place of a map load as empty and can be written.
func TestNullFiles(t *testing.T) {
	dir := installed(t)
	t.Setenv("KOLO_KEYSTORE", "file")
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"profiles": null}`), 0o600)
	os.WriteFile(filepath.Join(dir, "credentials.json"), []byte("null"), 0o600)
	st, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	if f, err := st.Load(); err != nil || f.Profiles == nil {
		t.Errorf("load: %+v %v", f, err)
	}
	if err := st.Keys.Set("work", "agora_AAAAAAAAAAAAAAAA"); err != nil {
		t.Error(err)
	}
}

// Which store KOLO_KEYSTORE picks, and the names in the Keychain. The
// Keychain itself is not touched.
func TestKeyStoreChoice(t *testing.T) {
	const dir = "/nowhere/kolo"
	mac := runtime.GOOS == "darwin"
	for env, keychain := range map[string]bool{"": mac, "file": false, "keychain": true, "vault": mac, "File": mac} {
		t.Setenv("KOLO_KEYSTORE", env)
		ks, err := keyStore(dir)
		if err != nil {
			t.Fatalf("%q: %v", env, err)
		}
		switch k := ks.(type) {
		case *secrets.Keychain:
			if !keychain || k.Service != "kolo" || k.Check == nil || k.Check("not a key") == nil {
				t.Errorf("%q: Keychain %q", env, k.Service)
			}
		case *secrets.File:
			if keychain || k.Path != dir+"/credentials.json" {
				t.Errorf("%q: file %q", env, k.Path)
			}
		default:
			t.Errorf("%q: %T", env, ks)
		}

		// MCP servers' keys: always the file, and on a Mac an older kolo's
		// Keychain items move to it.
		if m := MCPKeyStore(dir); m.Kind() != "file" {
			t.Errorf("%q: MCP keys in %s", env, m.Kind())
		}
		old, ok := oldMCPKeys().(*secrets.Keychain)
		if want := mac && env != "file"; ok != want {
			t.Errorf("%q: old MCP keys %v, want %v", env, ok, want)
		}
		if ok && (old.Service != "kolo-mcp" || old.Check == nil) {
			t.Errorf("%q: old MCP keys in %q", env, old.Service)
		}
	}
}

func TestDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for x, want := range map[string]string{"": home + "/.config/kolo", "relative": home + "/.config/kolo", "/x": "/x/kolo"} {
		t.Setenv("XDG_CONFIG_HOME", x)
		if d, err := Dir(); err != nil || d != want {
			t.Errorf("%q: %q %v, want %q", x, d, err, want)
		}
	}
}
