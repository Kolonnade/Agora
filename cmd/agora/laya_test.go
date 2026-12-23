package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeLaya answers the test question, if the key is right.
func fakeLaya(t *testing.T, key string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key != "" && r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"answers":{"test.request":{"type":"noul","noul":0.9}}}`)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestLayaCommand(t *testing.T) {
	open, keyed := fakeLaya(t, ""), fakeLaya(t, "s3cret")
	const before = "# mine\nBASE_URL=https://a.example\n#SYSTEM1_URL=http://x\nPORT=8090\n"
	path := filepath.Join(t.TempDir(), "agora.env")
	if err := os.WriteFile(path, []byte(before), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil { // whatever the umask
		t.Fatal(err)
	}
	restarts := 0
	run := func(typed string, args ...string) (string, error) {
		var out bytes.Buffer
		c := layaCmd{in: strings.NewReader(typed), out: &out, restart: func(p string, _ io.Writer) error {
			if restarts++; p != path {
				t.Errorf("restart for %s", p)
			}
			return nil
		}}
		err := c.run(append([]string{"-env", path}, args...))
		return out.String(), err
	}
	is := func(want string) {
		t.Helper()
		if b, _ := os.ReadFile(path); string(b) != want {
			t.Fatalf("settings:\n%s\nwant:\n%s", b, want)
		}
	}

	if out, err := run("", "list"); err != nil || !strings.Contains(out, "no Laya server") {
		t.Errorf("%v %s", err, out)
	}
	if _, err := run("wrong\n", "add", keyed); err == nil || !strings.Contains(err.Error(), "refused the key") {
		t.Errorf("wrong key: %v", err)
	}
	if _, err := run("a,b\n", "add", keyed); err == nil {
		t.Error("a key with a comma was accepted")
	}
	if _, err := run("", "add", "http://127.0.0.1:1"); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Errorf("nobody there: %v", err)
	}
	for _, bad := range []string{"http://a b", "http://a,b", "ftp://a", "http://u:p@a", "http://$(x)"} {
		if _, err := run("", "add", bad); err == nil {
			t.Errorf("address %q was accepted", bad)
		}
	}
	is(before)
	if restarts != 0 {
		t.Errorf("%d restarts with nothing changed", restarts)
	}

	// No scheme, and a server that needs no key.
	if out, err := run("", "add", strings.TrimPrefix(open, "http://")); err != nil || strings.Contains(out, "key") {
		t.Fatalf("%v %s", err, out)
	}
	is(before + "SYSTEM1_URL=" + open + "\n")
	out, err := run("s3cret\n", "add", keyed+"/")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "s3cret") {
		t.Error("the key was printed")
	}
	both := before + "SYSTEM1_URL=" + open + "," + keyed + "\nSYSTEM1_KEY=,s3cret\n"
	is(both)
	if _, err := run("s3cret\n", "add", keyed); err != nil { // again: replaced, not doubled
		t.Fatal(err)
	}
	is(both)
	if out, err := run(""); err != nil || strings.Count(out, "connected") != 2 {
		t.Errorf("%v %s", err, out)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	if _, err := run("", "remove", "http://other"); err == nil {
		t.Error("removed a server that isn't there")
	}
	if _, err := run("", "remove", open); err != nil {
		t.Fatal(err)
	}
	is(before + "SYSTEM1_URL=" + keyed + "\nSYSTEM1_KEY=s3cret\n")
	if _, err := run("", "remove", keyed); err != nil {
		t.Fatal(err)
	}
	is(before)
	if restarts != 5 {
		t.Errorf("%d restarts, want 5", restarts)
	}
	for _, args := range [][]string{{"add"}, {"nope"}, {"list", "x"}} {
		if _, err := run("", args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
