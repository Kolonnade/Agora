package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/config"
)

// kolo config set --issues saves the daemon's issue syncs (0051): one per
// team (a second --issues for a team replaces it), with a ref and fetch,
// shown by config show and removed with --no-issues; a folder that is not
// a checkout, a bad ref or a bad interval is refused.
func TestConfigIssueSync(t *testing.T) {
	ta := newTestApp(t)
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	os.MkdirAll(filepath.Join(repo, "issues"), 0o700)
	other := t.TempDir()
	os.MkdirAll(filepath.Join(other, ".git"), 0o700) // no issues/ in the working copy

	if code := ta.do("config", "set", "--issues", "core="+repo); code != exitOK {
		t.Fatalf("exit %d: %s", code, ta.errb.String())
	}
	if code := ta.do("config", "set", "--issues", "ops="+other, "--issues-ref", "origin/main", "--issues-fetch", "--issues-every", "2m"); code != exitOK {
		t.Fatalf("exit %d: %s", code, ta.errb.String())
	}
	file, _ := ta.store.Load()
	d := file.Profiles["default"].Daemon
	want := []config.IssueSync{{Team: "core", Repo: repo}, {Team: "ops", Repo: other, Ref: "origin/main", Fetch: true}}
	if d == nil || !reflect.DeepEqual(d.Issues, want) || d.IssuesEvery != "2m" || !d.Serves() {
		t.Fatalf("saved %+v", d)
	}
	ta.do("config", "show")
	if out := ta.out.String(); !strings.Contains(out, "daemon: team core's tasks synced with "+repo+"/issues, every 2m") ||
		!strings.Contains(out, "team ops's tasks synced with "+other+"/issues at origin/main (fetched first)") {
		t.Errorf("show:\n%s", out)
	}
	for _, bad := range [][]string{
		{"--issues", "core"},                                 // no folder
		{"--issues", "core=" + t.TempDir()},                  // not a checkout
		{"--issues", "ops=" + other},                         // no issues/ in the working copy, and no ref
		{"--issues", "ops=" + other, "--issues-ref", "a..b"}, // a range
		{"--issues-ref", "main"},                             // without --issues
		{"--issues-every", "1s"},
	} {
		if code := ta.do(append([]string{"config", "set"}, bad...)...); code == exitOK {
			t.Errorf("%v accepted", bad)
		}
	}
	// Replacing core's, then removing ops'.
	if code := ta.do("config", "set", "--issues", "core="+repo, "--issues-ref", "main", "--no-issues", "ops"); code != exitOK {
		t.Fatal(ta.errb.String())
	}
	file, _ = ta.store.Load()
	if got := file.Profiles["default"].Daemon.Issues; !reflect.DeepEqual(got, []config.IssueSync{{Team: "core", Repo: repo, Ref: "main"}}) {
		t.Errorf("after replacing and removing: %+v", got)
	}
	// The last one gone: the daemon has nothing to do, which is refused.
	if code := ta.do("config", "set", "--no-issues", "core"); code == exitOK {
		t.Error("a daemon with nothing to do was saved")
	}
}
