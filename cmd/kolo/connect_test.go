package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Kolonnade/Klimax/secrets"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const connectKey = "agora_ConnectKey0123456789abcdefghijklmnopqrstu"

// fakeConnect is just enough of Agora's connect API: pending for `waits`
// polls, then the given final answer.
type fakeConnect struct {
	*httptest.Server
	mu     sync.Mutex
	waits  int
	final  int // status of the final answer
	body   map[string]any
	start  map[string]any
	polls  int
	authed bool // a request carried an Authorization header
}

func newFakeConnect(t *testing.T, waits, final int, body map[string]any) *fakeConnect {
	f := &fakeConnect{waits: waits, final: final, body: body}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "" {
			f.authed = true
		}
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/connect":
			f.start = in
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "dev-123", "user_code": "BCDF-GHJK",
				"verify_url": f.URL + "/connect?code=BCDF-GHJK", "interval": 0, "expires_in": 600})
		case "/api/v1/connect/poll":
			if in["device_code"] != "dev-123" {
				w.WriteHeader(http.StatusGone)
				return
			}
			f.polls++
			if f.polls <= f.waits {
				w.WriteHeader(http.StatusPreconditionRequired)
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending"})
				return
			}
			w.WriteHeader(f.final)
			_ = json.NewEncoder(w).Encode(f.body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func stubConnect(t *testing.T, rts []string) (opened *string, installed *string) {
	t.Helper()
	o, i := "", ""
	oldOpen, oldInstall, oldDetect, oldPoll := openBrowser, installService, detectRuntimes, minConnectPoll
	openBrowser = func(u string) error { o = u; return nil }
	installService = func(a *app, profile string) (string, error) { i = profile; return "test service", nil }
	detectRuntimes = func(context.Context) []string { return rts }
	oldSandbox := outerSandbox
	outerSandbox = func(context.Context) (string, error) { return "test", nil }
	t.Cleanup(func() { outerSandbox = oldSandbox })
	minConnectPoll = 5 * time.Millisecond
	t.Cleanup(func() {
		openBrowser, installService, detectRuntimes, minConnectPoll = oldOpen, oldInstall, oldDetect, oldPoll
	})
	return &o, &i
}

func TestConnectApproved(t *testing.T) {
	opened, installed := stubConnect(t, []string{"claude", "codex"})
	f := newFakeConnect(t, 2, http.StatusOK, map[string]any{"status": "approved", "key": connectKey, "label": "runner-mac",
		"member": map[string]any{"handle": "brennan", "name": "Brennan"}, "agents": []string{"claude"}})
	ta := newTestApp(t)
	home, _ := filepath.EvalSymlinks(t.TempDir()) // the workspace is stored resolved
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, "Developer"), 0o755); err != nil {
		t.Fatal(err)
	}
	ta.stdin = strings.NewReader("y\n") // share ~/Developer

	if code := ta.do("connect", f.URL); code != 0 {
		t.Fatalf("connect: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"Found: Claude Code, Codex", "BCDF-GHJK", f.URL + "/connect?code=BCDF-GHJK", "Approved by Brennan (@brennan)",
		`Saved profile "agora"`, "Agents work in " + filepath.Join(home, "Developer"), "starts at every login (test service)", "Your agents: @claude."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, connectKey) || strings.Contains(ta.errb.String(), connectKey) {
		t.Error("printed the key")
	}
	if *opened != f.URL+"/connect?code=BCDF-GHJK" || *installed != "agora" {
		t.Errorf("opened %q, installed %q", *opened, *installed)
	}
	if f.authed {
		t.Error("sent an Authorization header before having a key")
	}
	if rts, _ := f.start["runtimes"].([]any); len(rts) != 2 || f.start["hostname"] == "" {
		t.Errorf("start request %v", f.start)
	}

	// The profile is saved, is the default, and holds the key.
	file, err := ta.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	p := file.Profiles["agora"]
	if p == nil || p.URL != f.URL || file.Default != "agora" || p.Runner == nil || p.Runner.Workspace != filepath.Join(home, "Developer") {
		t.Fatalf("profile %+v default %q", p, file.Default)
	}
	if k, err := ta.store.Keys.Get("agora"); err != nil || k != connectKey {
		t.Fatalf("key %q %v", k, err)
	}
}

// TestConnectPrivateFolders: without a yes, agents don't get ~/Developer.
func TestConnectPrivateFolders(t *testing.T) {
	for _, c := range []struct {
		in   string
		args []string
	}{{"\n", nil}, {"", nil}, {"n\n", nil}, {"", []string{"--yes"}}} {
		stubConnect(t, []string{"claude"})
		f := newFakeConnect(t, 0, http.StatusOK, map[string]any{"status": "approved", "key": connectKey, "label": "runner-x",
			"member": map[string]any{"handle": "mina"}})
		ta := newTestApp(t)
		home := t.TempDir()
		t.Setenv("HOME", home)
		os.Mkdir(filepath.Join(home, "Developer"), 0o755)
		ta.stdin = strings.NewReader(c.in)
		if code := ta.do(append([]string{"connect", f.URL, "--no-service", "--no-open"}, c.args...)...); code != 0 {
			t.Fatalf("connect: %d\n%s\n%s", code, ta.out, ta.errb)
		}
		file, _ := ta.store.Load()
		if p := file.Profiles["agora"]; p == nil || p.Runner != nil && p.Runner.Workspace != "" || !strings.Contains(ta.out.String(), "private folder of its own") {
			t.Errorf("%q %v: %+v\n%s", c.in, c.args, p, ta.out)
		}
	}
}

func TestConnectDenied(t *testing.T) {
	stubConnect(t, nil)
	f := newFakeConnect(t, 0, http.StatusForbidden, map[string]any{"status": "denied", "error": map[string]any{"message": "cancelled"}})
	ta := newTestApp(t)
	t.Setenv("HOME", t.TempDir())
	if code := ta.do("connect", f.URL, "--no-open", "--yes"); code != exitErr {
		t.Fatalf("connect: %d\n%s", code, ta.out)
	}
	if !strings.Contains(ta.errb.String(), "cancelled in the browser") || !strings.Contains(ta.out.String(), "No Claude Code, Codex or OpenCode found") {
		t.Errorf("out %s\nerr %s", ta.out, ta.errb)
	}
	if file, _ := ta.store.Load(); file != nil && file.Profiles["agora"] != nil {
		t.Error("saved a profile after a denial")
	}
}

func TestConnectNoServiceNoWorkspace(t *testing.T) {
	_, installed := stubConnect(t, []string{"opencode"})
	f := newFakeConnect(t, 0, http.StatusOK, map[string]any{"status": "approved", "key": connectKey, "label": "runner-x",
		"member": map[string]any{"handle": "mina"}})
	ta := newTestApp(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.Mkdir(filepath.Join(home, "Developer"), 0o755)
	if code := ta.do("--profile", "work", "connect", f.URL, "--no-service", "--no-workspace", "--no-open"); code != 0 {
		t.Fatalf("connect: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	if *installed != "" || !strings.Contains(ta.out.String(), "kolo --profile work runner") || strings.Contains(ta.out.String(), "Agents work in") {
		t.Errorf("installed %q\n%s", *installed, ta.out)
	}
	file, _ := ta.store.Load()
	if p := file.Profiles["work"]; p == nil || (p.Runner != nil && p.Runner.Workspace != "") {
		t.Fatalf("profile %+v", p)
	}
	// Connecting again keeps that, without asking.
	ta.stdin = strings.NewReader("\n")
	if code := ta.do("--profile", "work", "connect", f.URL, "--no-service", "--no-open"); code != 0 {
		t.Fatalf("connect again: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	file, _ = ta.store.Load()
	if p := file.Profiles["work"]; p.Runner == nil || p.Runner.Workspace != "" {
		t.Errorf("connecting again opened %+v", p.Runner)
	}
	if code := ta.do("connect"); code != exitUsage {
		t.Errorf("no URL: %d", code)
	}
}

// A computer with no AI app (0213): connect offers to install OpenCode, and a
// new person is sent on to the setup agent's page.
func TestConnectInstallsOpenCode(t *testing.T) {
	for _, c := range []struct {
		name, stdin  string
		tty, fail    bool
		ran          bool
		want, wantNo string
	}{
		{name: "yes", stdin: "\n", tty: true, ran: true, want: "Found: OpenCode", wantNo: "install it later"},
		{name: "no", stdin: "n\n", tty: true, want: "You can install it later with:  curl -fsSL https://opencode.ai/install | bash", wantNo: "Found:"},
		{name: "fails", stdin: "y\n", tty: true, fail: true, ran: true, want: "You can install it later", wantNo: "Found:"},
		{name: "no terminal", want: "You can install it later", wantNo: "Run it now?"},
	} {
		t.Run(c.name, func(t *testing.T) {
			stubConnect(t, nil)
			oldRun, oldAsk := runInstaller, canAsk
			t.Cleanup(func() { runInstaller, canAsk = oldRun, oldAsk })
			ran := false
			canAsk = func(*app) bool { return c.tty }
			runInstaller = func(_ *app, name string, args ...string) error {
				ran = true
				if name != "sh" || args[1] != openCodeInstall {
					t.Errorf("ran %s %q", name, args)
				}
				if c.fail {
					return errors.New("exit status 1")
				}
				detectRuntimes = func(context.Context) []string { return []string{"opencode"} }
				return nil
			}
			f := newFakeConnect(t, 0, http.StatusOK, map[string]any{"status": "approved", "key": connectKey, "label": "runner-pi",
				"member": map[string]any{"handle": "ada", "name": "Ada"}, "agents": []string{}, "setup_url": "http://agora.test/agents/new/setup"})
			ta := newTestApp(t)
			t.Setenv("HOME", t.TempDir())
			ta.stdin = strings.NewReader(c.stdin)
			if code := ta.do("connect", f.URL, "--no-open"); code != 0 {
				t.Fatalf("connect: %d\n%s\n%s", code, ta.out, ta.errb)
			}
			out := ta.out.String()
			if ran != c.ran || !strings.Contains(out, c.want) || strings.Contains(out, c.wantNo) ||
				!strings.Contains(out, "Next, create your setup agent") || !strings.Contains(out, "http://agora.test/agents/new/setup") {
				t.Errorf("ran %v:\n%s\n%s", ran, out, ta.errb)
			}
		})
	}
}

// The command that gets the agents' sandbox working (0214): bubblewrap, and on
// Ubuntu 24.04 its own rule that lets bubblewrap work.
func TestSandboxCommand(t *testing.T) {
	const rule = "/etc/apparmor.d/bwrap-userns-restrict"
	for _, c := range []struct {
		name                     string
		installed, blocked, root bool
		have                     string
		want                     []string // parts, in order; none for ""
	}{
		{name: "debian", have: "apt-get", want: []string{"sudo apt-get -o DPkg::Lock::Timeout=600 install -y bubblewrap"}},
		{name: "ubuntu", have: "apt-get", blocked: true, want: []string{"install -y bubblewrap apparmor-profiles && sudo install -m 0644 ", " && sudo apparmor_parser -r " + rule}},
		{name: "ubuntu with bubblewrap", have: "apt-get", blocked: true, installed: true, want: []string{"apparmor-profiles", rule}},
		{name: "fedora as root", have: "dnf", root: true, want: []string{"dnf install -y bubblewrap"}},
		{name: "installed", have: "apt-get", installed: true},
		{name: "unknown", have: "nix"},
	} {
		got := sandboxCommand(c.installed, c.blocked, c.root, func(n string) bool { return n == c.have })
		if (got == "") != (len(c.want) == 0) || c.root && strings.Contains(got, "sudo") {
			t.Errorf("%s: %q", c.name, got)
		}
		rest := got
		for _, w := range c.want {
			i := strings.Index(rest, w)
			if i < 0 {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
				break
			}
			rest = rest[i+len(w):]
		}
	}
}

type keychainKeys struct{ *secrets.File }

func (keychainKeys) Kind() string { return "keychain" }

// Over SSH macOS keeps the Keychain locked (0214): connect has it unlocked
// before it asks for an approval, whose key it otherwise couldn't save.
func TestConnectLockedKeychain(t *testing.T) {
	for _, c := range []struct {
		name          string
		tty, unlocks  bool
		asks, connect bool
	}{
		{name: "unlocked", tty: true, unlocks: true, asks: true, connect: true},
		{name: "wrong password", tty: true, asks: true},
		{name: "no terminal"},
	} {
		t.Run(c.name, func(t *testing.T) {
			stubConnect(t, []string{"claude"})
			oldRun, oldAsk, oldLocked := runInstaller, canAsk, keychainLocked
			t.Cleanup(func() { runInstaller, canAsk, keychainLocked = oldRun, oldAsk, oldLocked })
			locked, asked := true, false
			keychainLocked = func(context.Context) bool { return locked }
			canAsk = func(*app) bool { return c.tty }
			runInstaller = func(_ *app, name string, args ...string) error {
				asked = true
				if name != "/usr/bin/security" || len(args) != 1 || args[0] != "unlock-keychain" {
					t.Errorf("ran %s %q", name, args)
				}
				locked = !c.unlocks
				return nil
			}
			f := newFakeConnect(t, 0, http.StatusOK, map[string]any{"status": "approved", "key": connectKey, "label": "runner-mac",
				"member": map[string]any{"handle": "ada", "name": "Ada"}, "agents": []string{}})
			ta := newTestApp(t)
			t.Setenv("HOME", t.TempDir())
			ta.store.Keys = keychainKeys{ta.store.Keys.(*secrets.File)}
			code := ta.do("connect", f.URL, "--no-open", "--no-workspace")
			if asked != c.asks || (code == 0) != c.connect || (f.start != nil) != c.connect {
				t.Errorf("exit %d, asked %v, started %v\n%s\n%s", code, asked, f.start, ta.out, ta.errb)
			}
			if !c.connect && !strings.Contains(ta.errb.String(), "security unlock-keychain") {
				t.Errorf("no advice: %s", ta.errb)
			}
		})
	}
}
