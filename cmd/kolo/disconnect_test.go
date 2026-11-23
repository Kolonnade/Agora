package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

// Everything here runs against a fake home directory, a fake service
// manager (no launchctl or systemctl runs), fake runner processes (no
// signal is sent) and a fake Agora: never this computer's real runner.

// fakeRunnerSide plays the runner parents: their status, and what they do
// on SIGUSR2 and SIGTERM.
type fakeRunnerSide struct {
	mu      sync.Mutex
	parents []runner.ParentStatus
	signals []string
	// finishAfter: polls after the first SIGUSR2 before runs finish by
	// themselves (-1: never).
	finishAfter int
	polls       int
	stopped     []runner.RunInfo
}

func (f *fakeRunnerSide) list() ([]runner.ParentStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.parents {
		p := &f.parents[i]
		if p.Stopping && f.finishAfter >= 0 {
			f.polls++
			if f.polls > f.finishAfter {
				p.Workers = nil
			}
		}
	}
	return slices.Clone(f.parents), nil
}

func (f *fakeRunnerSide) signal(pid int, sig os.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, sig.String())
	for i := range f.parents {
		p := &f.parents[i]
		if p.Pid != pid {
			continue
		}
		switch sig {
		case syscall.SIGUSR2:
			if p.Stopping {
				for _, w := range p.Workers {
					f.stopped = append(f.stopped, w.Runs...)
				}
				p.Workers = nil
			}
			p.Stopping = true
		case syscall.SIGTERM:
			f.parents = slices.Delete(f.parents, i, i+1)
		}
		return nil
	}
	return syscall.ESRCH
}

// fakeServices records launchctl and systemctl calls. A service is loaded
// until it is booted out or stopped.
type fakeServices2 struct {
	mu     sync.Mutex
	calls  []string
	loaded bool
	runner *fakeRunnerSide
}

func (f *fakeServices2) run(name string, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	switch {
	case strings.Contains(line, " print "), strings.Contains(line, "is-enabled"), strings.Contains(line, "is-active"):
		if !f.loaded {
			return syscall.ENOENT
		}
	case strings.Contains(line, "bootout"), strings.HasSuffix(line, "stop kolo-runner.service"):
		f.loaded = false
		// The service manager stops the parent it runs.
		f.runner.mu.Lock()
		f.runner.parents = nil
		f.runner.mu.Unlock()
	}
	return nil
}

// fakeRunnerAgora is Agora's runner endpoints for one runner key.
type fakeRunnerAgora struct {
	mu      sync.Mutex
	revoked bool
	removed bool
	calls   []string
}

func (f *fakeRunnerAgora) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	js := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("Authorization") != "Bearer "+kolotest.Key || f.revoked {
		js(401, map[string]any{"error": map[string]string{"code": "unauthorized", "message": "invalid key"}})
		return
	}
	res := map[string]any{"key_id": "k1", "key_label": "runner-mbp", "name": "mbp", "removed": !f.removed, "runner_key": true,
		"key_revoked": true, "unpinned": []string{"elliot"}, "tasks": []any{}}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/runner/self":
		js(200, res)
	case "DELETE /api/v1/runner/self":
		f.removed, f.revoked = true, true
		js(200, res)
	default:
		http.NotFound(w, r)
	}
}

type disconnectFixture struct {
	ta    *testApp
	home  string
	rs    *fakeRunnerSide
	svc   *fakeServices2
	agora *fakeRunnerAgora
	url   string
	dir   string // the runner directory
}

func newDisconnectFixture(t *testing.T, goos string) *disconnectFixture {
	t.Helper()
	x := &disconnectFixture{home: t.TempDir(), agora: &fakeRunnerAgora{}}
	t.Setenv("HOME", x.home)
	t.Setenv("XDG_CONFIG_HOME", "")
	srv := httptest.NewServer(x.agora)
	t.Cleanup(srv.Close)
	x.url = srv.URL
	x.ta = newTestApp(t)
	file := &config.File{Default: "agora", Profiles: map[string]*config.Profile{"agora": {URL: srv.URL}, "me": {URL: srv.URL}}}
	if err := x.ta.store.Save(file); err != nil {
		t.Fatal(err)
	}
	x.ta.store.Keys.Set("agora", kolotest.Key)
	x.ta.store.Keys.Set("me", "agora_PersonKey0123456789")

	x.rs = &fakeRunnerSide{parents: []runner.ParentStatus{{Pid: 4242, Name: "mbp", Profile: "agora", Stoppable: true,
		Workers: []runner.WorkerStatus{{Pid: 4243, State: runner.WorkerActive, Runs: []runner.RunInfo{{ID: "run-1234567890", Agent: "elliot", Room: "dev"}}}}}}}
	x.svc = &fakeServices2{loaded: true, runner: x.rs}
	oldOps, oldParents, oldSignal, oldPoll, oldWait := newServiceOps, runnerParents, signalPid, disconnectPoll, disconnectStopWait
	t.Cleanup(func() {
		newServiceOps, runnerParents, signalPid, disconnectPoll, disconnectStopWait = oldOps, oldParents, oldSignal, oldPoll, oldWait
	})
	newServiceOps = func() serviceOps { return serviceOps{goos: goos, home: x.home, uid: 501, run: x.svc.run} }
	runnerParents = x.rs.list
	signalPid = x.rs.signal
	disconnectPoll, disconnectStopWait = 5*time.Millisecond, 2*time.Second

	// What kolo connect installed, and things kolo didn't.
	kind, _, file2 := runnerServiceFile(goos, x.home)
	os.MkdirAll(filepath.Dir(file2), 0o755)
	if kind == "launchd" {
		os.WriteFile(file2, []byte(`<plist><dict><key>ProgramArguments</key><array>
    <string>/home/me/.local/bin/kolo</string>
    <string>--profile</string>
    <string>agora</string>
    <string>runner</string>
  </array></dict></plist>`), 0o644)
		os.WriteFile(filepath.Join(filepath.Dir(file2), "dev.kolonnade.kolo.plist"), []byte("daemon"), 0o644)
		os.WriteFile(filepath.Join(filepath.Dir(file2), "com.example.other.plist"), []byte("other"), 0o644)
	} else {
		os.WriteFile(file2, []byte("[Service]\nExecStart=/home/me/.local/bin/kolo --profile agora runner\nExecReload=/bin/kill -HUP $MAINPID\n"), 0o644)
		os.WriteFile(filepath.Join(filepath.Dir(file2), "kolo.service"), []byte("daemon"), 0o644)
	}
	x.dir = filepath.Join(x.home, ".local", "share", "agora-runner")
	os.MkdirAll(filepath.Join(x.dir, "elliot", "dev"), 0o700)
	os.WriteFile(filepath.Join(x.dir, "state.json"), []byte("{}"), 0o600)
	os.MkdirAll(filepath.Join(x.home, ".claude"), 0o700)
	os.WriteFile(filepath.Join(x.home, ".claude", "settings.json"), []byte("{}"), 0o600)
	return x
}

func (x *disconnectFixture) profiles(t *testing.T) []string {
	t.Helper()
	f, err := x.ta.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for n := range f.Profiles {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// macOS: the run in progress finishes, then the LaunchAgent goes, the key
// is revoked, the profile deleted; the rest stays.
func TestDisconnectMacDrains(t *testing.T) {
	x := newDisconnectFixture(t, "darwin")
	x.rs.finishAfter = 3
	_, _, plist := runnerServiceFile("darwin", x.home)
	keep := snapshot(t, filepath.Join(x.home, ".claude"), x.dir)

	if code := x.ta.do("runner", "disconnect", "--yes"); code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, x.ta.out, x.ta.errb)
	}
	out := x.ta.out.String()
	for _, want := range []string{
		"stop kolo runner mbp (pid 4242): it claims nothing more, and its 1 run(s) in progress may finish for up to 10m",
		"the LaunchAgent dev.kolonnade.kolo.runner (~/Library/LaunchAgents/dev.kolonnade.kolo.runner.plist)",
		"forget the runner mbp", `revoke its runner key "runner-mbp"`, "unpin @elliot",
		"Waiting up to 10m for 1 run(s) in progress to finish:", "run run-1234  @elliot in #dev", "Every run finished.",
		"Removed the LaunchAgent", `Revoked the runner key "runner-mbp".`, "Deleted profile agora",
		"Kept the runner directory ~/.local/share/agora-runner", "Disconnected.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if !slices.Equal(x.rs.signals, []string{"user defined signal 2"}) || len(x.rs.stopped) != 0 {
		t.Errorf("signals %v, stopped %v", x.rs.signals, x.rs.stopped)
	}
	if !slices.Contains(x.svc.calls, "launchctl bootout gui/501/dev.kolonnade.kolo.runner") {
		t.Errorf("calls %v", x.svc.calls)
	}
	if exists(plist) || !exists(filepath.Join(filepath.Dir(plist), "dev.kolonnade.kolo.plist")) || !exists(filepath.Join(filepath.Dir(plist), "com.example.other.plist")) {
		t.Error("the wrong LaunchAgents were removed or kept")
	}
	if !slices.Equal(x.agora.calls, []string{"GET /api/v1/runner/self", "DELETE /api/v1/runner/self"}) {
		t.Errorf("Agora calls %v", x.agora.calls)
	}
	if got := x.profiles(t); !slices.Equal(got, []string{"me"}) {
		t.Errorf("profiles %v", got)
	}
	if _, err := x.ta.store.Keys.Get("agora"); err == nil {
		t.Error("the runner key is still stored")
	}
	if k, _ := x.ta.store.Keys.Get("me"); k == "" {
		t.Error("another profile's key was removed")
	}
	if after := snapshot(t, filepath.Join(x.home, ".claude"), x.dir); len(after) != len(keep) {
		t.Errorf("files outside kolo's changed: %v -> %v", keep, after)
	}

	// Again: everything is already gone.
	if code := x.ta.do("--profile", "agora", "runner", "disconnect", "--yes"); code != exitOK {
		t.Fatalf("second: exit %d %s", code, x.ta.errb)
	}
	if out := x.ta.out.String(); !strings.Contains(out, `Nothing to do for profile "agora"`) || !strings.Contains(out, "no runner service for this profile is installed") ||
		!strings.Contains(out, "no profile agora is saved here") {
		t.Errorf("second run:\n%s", out)
	}
}

// Linux: --now stops the run at once; --purge deletes the runner
// directory, listing the worktree with uncommitted work.
func TestDisconnectLinuxNowPurge(t *testing.T) {
	x := newDisconnectFixture(t, "linux")
	x.rs.finishAfter = -1
	_, _, unit := runnerServiceFile("linux", x.home)
	wt := filepath.Join(x.dir, "elliot", "dev")
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /x\n"), 0o644)
	old := gitDirty
	t.Cleanup(func() { gitDirty = old })
	gitDirty = func(d string) bool { return d == wt }

	if code := x.ta.do("disconnect", "--now", "--purge", "--yes"); code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, x.ta.out, x.ta.errb)
	}
	out := x.ta.out.String()
	for _, want := range []string{"its 1 run(s) in progress are stopped at once (--now)", "the systemd user unit kolo-runner.service (~/.config/systemd/user/kolo-runner.service)",
		"these agent worktrees have uncommitted work, which is lost: ~/.local/share/agora-runner/elliot/dev",
		"Stopping these runs now (--now", "run run-1234  @elliot in #dev", "Deleted ~/.local/share/agora-runner."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if !slices.Equal(x.rs.signals, []string{"user defined signal 2", "user defined signal 2"}) || len(x.rs.stopped) != 1 {
		t.Errorf("signals %v stopped %v", x.rs.signals, x.rs.stopped)
	}
	want := []string{"systemctl --user disable kolo-runner.service", "systemctl --user daemon-reload", "systemctl --user stop kolo-runner.service"}
	var got []string
	for _, c := range x.svc.calls {
		if slices.Contains(want, c) {
			got = append(got, c)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("systemctl calls %v", x.svc.calls)
	}
	if exists(unit) || !exists(filepath.Join(filepath.Dir(unit), "kolo.service")) || exists(x.dir) || !exists(filepath.Join(x.home, ".claude", "settings.json")) {
		t.Error("removed the wrong things")
	}
}

// Offline, the local steps still run, and kolo says where to revoke.
func TestDisconnectOffline(t *testing.T) {
	x := newDisconnectFixture(t, "darwin")
	f, _ := x.ta.store.Load()
	f.Profiles["agora"].URL = "http://127.0.0.1:1"
	x.ta.store.Save(f)
	if code := x.ta.do("runner", "disconnect", "--yes"); code != exitOK {
		t.Fatalf("exit %d\n%s\n%s", code, x.ta.out, x.ta.errb)
	}
	out := x.ta.out.String()
	if !strings.Contains(out, "can't reach Agora") || !strings.Contains(out, "http://127.0.0.1:1/agents/runners → Remove") ||
		!strings.Contains(out, "the runner key is still valid there. Revoke it on the web") || !strings.Contains(out, "Deleted profile agora") {
		t.Errorf("out:\n%s", out)
	}
	if x.svc.loaded {
		t.Error("the service is still loaded")
	}
}

// --dry-run and an unanswered question change nothing; another profile's
// service is left alone.
func TestDisconnectChangesNothingUnasked(t *testing.T) {
	x := newDisconnectFixture(t, "darwin")
	_, _, plist := runnerServiceFile("darwin", x.home)
	before := snapshot(t, x.home, x.ta.dir)
	if code := x.ta.do("runner", "disconnect", "--dry-run"); code != exitOK || !strings.Contains(x.ta.out.String(), "Dry run: nothing was changed.") {
		t.Fatalf("dry run %d %s", code, x.ta.out)
	}
	if code := x.ta.do("runner", "disconnect"); code != exitErr || !strings.Contains(x.ta.errb.String(), "not confirmed") {
		t.Fatalf("unconfirmed %d %s", code, x.ta.errb)
	}
	if after := snapshot(t, x.home, x.ta.dir); len(after) != len(before) {
		t.Errorf("changed files")
	}
	if len(x.rs.signals) != 0 || slices.ContainsFunc(x.svc.calls, func(c string) bool { return strings.Contains(c, "bootout") }) ||
		slices.Contains(x.agora.calls, "DELETE /api/v1/runner/self") {
		t.Errorf("signals %v calls %v agora %v", x.rs.signals, x.svc.calls, x.agora.calls)
	}

	// The service runs another profile: disconnecting "me" leaves it.
	x.rs.parents = nil
	if code := x.ta.do("--profile", "me", "runner", "disconnect", "--yes"); code != exitOK {
		t.Fatalf("exit %d %s", code, x.ta.errb)
	}
	if !exists(plist) || !strings.Contains(x.ta.out.String(), "the runner service here runs profile agora; it is left alone") {
		t.Errorf("out:\n%s", x.ta.out)
	}
	if got := x.profiles(t); !slices.Equal(got, []string{"agora"}) {
		t.Errorf("profiles %v", got)
	}
}

func TestServiceProfileAndDir(t *testing.T) {
	plist := `<key>ProgramArguments</key><array><string>/k</string><string>--profile</string><string>agora</string><string>runner</string><string>--dir</string><string>/w/r</string></array>`
	if a := serviceArgs("launchd", plist); argValue(a, "profile", true) != "agora" || argValue(a, "dir", false) != "/w/r" {
		t.Errorf("launchd %v", a)
	}
	unit := "ExecStart=/k --profile=pi runner --concurrency 2\n"
	if a := serviceArgs("systemd", unit); argValue(a, "profile", true) != "pi" || argValue(a, "dir", false) != "" {
		t.Errorf("systemd %v", a)
	}
	if a := serviceArgs("systemd", "ExecStart=/k runner --profile late\n"); argValue(a, "profile", true) != "" {
		t.Error("a runner flag read as the global profile")
	}
}

// kolo runner list and remove, with a person's own key.
func TestRunnerListRemove(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/agents/runtimes":
			json.NewEncoder(w).Encode(map[string]any{"runners": []any{
				map[string]any{"key_id": "k-mbp", "name": "mbp", "hostname": "mbp.lan", "version": "v1", "key_label": "runner-mbp", "online": true, "seen_at": time.Now()},
				map[string]any{"key_id": "k-pi", "name": "", "hostname": "yoyo", "version": "v1", "key_label": "runner-yoyo", "online": false, "seen_at": time.Now().Add(-time.Hour), "agents": []string{"elliot"}},
			}})
		case "DELETE /api/v1/runners/k-pi":
			deleted = append(deleted, "k-pi")
			json.NewEncoder(w).Encode(map[string]any{"key_id": "k-pi", "key_label": "runner-yoyo", "removed": true, "runner_key": true, "key_revoked": true, "unpinned": []string{"elliot"}})
		case "DELETE /api/v1/runners/k-mbp":
			deleted = append(deleted, "k-mbp")
			json.NewEncoder(w).Encode(map[string]any{"key_id": "k-mbp", "removed": true, "pending": true, "runner_key": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ta := configured(t, &kolotest.Server{Server: srv})
	if code := ta.do("runner", "list"); code != exitOK {
		t.Fatal(ta.errb.String())
	}
	if out := ta.out.String(); !strings.Contains(out, "mbp  mbp.lan  online  kolo v1  key runner-mbp  id k-mbp") ||
		!strings.Contains(out, "yoyo  yoyo  offline, last seen 1h0m0s ago") || !strings.Contains(out, "pinned here: @elliot") {
		t.Errorf("list:\n%s", out)
	}
	if code := ta.do("runner", "remove", "nope", "--yes"); code != exitErr || !strings.Contains(ta.errb.String(), "yours: mbp, yoyo") {
		t.Errorf("unknown: %d %s", code, ta.errb)
	}
	if code := ta.do("runner", "remove", "yoyo"); code != exitErr || len(deleted) != 0 {
		t.Errorf("unconfirmed removal: %d %v", code, deleted)
	}
	if code := ta.do("runner", "remove", "YOYO", "--yes"); code != exitOK ||
		!strings.Contains(ta.out.String(), `Removed runner yoyo and revoked its runner key "runner-yoyo".`) || !strings.Contains(ta.out.String(), "Unpinned @elliot") {
		t.Errorf("remove yoyo: %d %s %s", code, ta.out, ta.errb)
	}
	if code := ta.do("runner", "remove", "k-mbp", "--yes"); code != exitOK || !strings.Contains(ta.out.String(), "told to remove itself at its next heartbeat") {
		t.Errorf("remove mbp: %d %s", code, ta.out)
	}
	if !slices.Equal(deleted, []string{"k-pi", "k-mbp"}) {
		t.Errorf("deleted %v", deleted)
	}
	if code := ta.do("runner", "remove"); code != exitUsage {
		t.Errorf("no name: %d", code)
	}
}

// kolo doctor reports a runner service whose key the server refuses, or
// whose profile is gone, and suggests kolo runner disconnect (0088).
func TestDoctorRefusedRunnerService(t *testing.T) {
	x := newDoctorFixture(t)
	x.ta.store.Keys.Set("agora", "agora_RevokedKey0123456789")
	exe, _ := doctorEnv.exe()
	doctorEnv.services = func(string) []service {
		return []service{{Name: "dev.kolonnade.kolo.runner", File: "/x.plist", Installed: true, Loaded: true, Running: true, Exe: exe, Profile: "agora"}}
	}
	_, fs := x.run(t)
	f := find(fs, "service", statusFail)
	if f == nil || f.Subject != "agora" || !strings.Contains(f.Message, "whose key the server refuses") || !strings.Contains(f.Fix, "kolo runner disconnect --profile agora") {
		t.Fatalf("finding %+v in %+v", f, fs)
	}
	if k := find(fs, "key", statusFail); k != nil && k.Subject == "agora" {
		t.Errorf("reported twice: %+v", k)
	}

	// The service runs a profile that is gone.
	doctorEnv.services = func(string) []service {
		return []service{{Name: "dev.kolonnade.kolo.runner", File: "/x.plist", Installed: true, Loaded: true, Running: true, Exe: exe, Profile: "runner"}}
	}
	_, fs = x.run(t)
	if f := find(fs, "service", statusFail); f == nil || f.Subject != "runner" || !strings.Contains(f.Fix, "kolo runner disconnect --profile runner") {
		t.Fatalf("finding %+v", f)
	}
}
