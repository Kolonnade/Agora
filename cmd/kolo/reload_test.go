package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

func TestConfigRunnerFlags(t *testing.T) {
	ta := newTestApp(t)
	t.Setenv("HOME", t.TempDir())
	if code := ta.do("config", "set", "--runner-concurrency", "5", "--runner-timeout", "30m",
		"--runner-allow-host", "a.example", "--runner-allow-host", "b.example", "--runner-unsandboxed-shell"); code != exitOK {
		t.Fatalf("exit %d: %s", code, ta.errb.String())
	}
	file, _ := ta.store.Load()
	rs := file.Profiles["default"].Runner
	want := map[string][]string{"concurrency": {"5"}, "timeout": {"30m"}, "allow-host": {"a.example", "b.example"}, "unsandboxed-shell": {"true"}}
	if rs == nil || !reflect.DeepEqual(rs.Flags, want) {
		t.Fatalf("saved %+v", rs)
	}
	ta.do("config", "show")
	if !strings.Contains(ta.out.String(), "flags --allow-host a.example --allow-host b.example --concurrency 5 --timeout 30m --unsandboxed-shell true") {
		t.Errorf("show:\n%s", ta.out.String())
	}
	// The budget and the stall window (0064) are saved like any flag.
	if code := ta.do("config", "set", "--runner-budget", "45m", "--runner-stall", "10m", "--runner-agent-budget", "fizz=15m"); code != exitOK {
		t.Fatalf("exit %d: %s", code, ta.errb.String())
	}
	file, _ = ta.store.Load()
	if rs := file.Profiles["default"].Runner; rs.Flags["budget"][0] != "45m" || rs.Flags["stall"][0] != "10m" || rs.Flags["agent-budget"][0] != "fizz=15m" {
		t.Fatalf("saved %+v", rs.Flags)
	}
	if code := ta.do("config", "set", "--runner-unset", "budget", "--runner-unset", "stall", "--runner-unset", "agent-budget"); code != exitOK {
		t.Fatal(ta.errb.String())
	}
	// A setting kolo runner would refuse is refused now, not at the next
	// reload.
	for _, bad := range [][]string{{"--runner-concurrency", "0"}, {"--runner-env", "GITHUB_TOKEN"}, {"--runner-timeout", "soon"}, {"--runner-runtime", "gpt"},
		{"--runner-budget", "0"}, {"--runner-stall", "soon"}, {"--runner-agent-budget", "fizz"}} {
		if code := ta.do(append([]string{"config", "set"}, bad...)...); code != exitUsage {
			t.Errorf("%v: exit %d %s", bad, code, ta.errb.String())
		}
	}
	// The workspace flags keep their own settings.
	if code := ta.do("config", "set", "--runner-workspace", "/tmp"); code != exitUsage {
		t.Errorf("--runner-workspace accepted: %d", code)
	}
	if code := ta.do("config", "set", "--runner-allow-host", "c.example", "--runner-unset", "timeout"); code != exitOK {
		t.Fatal(ta.errb.String())
	}
	file, _ = ta.store.Load()
	if got := file.Profiles["default"].Runner.Flags; !reflect.DeepEqual(got, map[string][]string{"concurrency": {"5"}, "allow-host": {"c.example"}, "unsandboxed-shell": {"true"}}) {
		t.Errorf("after unset %v", got)
	}

	// The command line overrides saved flags; the rest apply.
	f, o := newRunnerFlags()
	if _, err := f.parse([]string{"--concurrency", "7"}); err != nil {
		t.Fatal(err)
	}
	if err := applySaved(f, file.Profiles["default"].Runner.Flags); err != nil {
		t.Fatal(err)
	}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	if *o.concurrency != 7 || !reflect.DeepEqual([]string(o.allowHosts), []string{"c.example"}) || !*o.unsandboxed {
		t.Errorf("concurrency %d allow %v unsandboxed %v", *o.concurrency, o.allowHosts, *o.unsandboxed)
	}
}

func TestRunnerServiceReloads(t *testing.T) {
	ta := newTestApp(t)
	if code := ta.do("runner", "--print-systemd"); code != exitOK || !strings.Contains(ta.out.String(), "\nExecReload=/bin/kill -HUP $MAINPID\n") {
		t.Errorf("exit %d:\n%s", code, ta.out.String())
	}
}

type fakeServices struct {
	parents  []runner.ParentStatus
	signals  []string
	restarts []bool
}

func (f *fakeServices) services() services {
	return services{
		parents: func() ([]runner.ParentStatus, error) { return f.parents, nil },
		signal: func(pid int, sig os.Signal) error {
			f.signals = append(f.signals, strconv.Itoa(pid)+" "+sig.String())
			return nil
		},
		restart: func(exe string, runnerToo bool) []string {
			f.restarts = append(f.restarts, runnerToo)
			if runnerToo {
				return []string{"Restarted runner"}
			}
			return nil
		},
	}
}

func TestUpdateReloadsTheRunner(t *testing.T) {
	exe := "/home/me/.local/bin/kolo"
	fs := &fakeServices{parents: []runner.ParentStatus{{Pid: 42, Exe: exe, Name: "mac"}, {Pid: 43, Exe: "/usr/local/bin/kolo"}}}
	out := afterUpdate(exe, false, fs.services())
	if !reflect.DeepEqual(fs.signals, []string{"42 hangup"}) || !reflect.DeepEqual(fs.restarts, []bool{false}) {
		t.Errorf("signals %v restarts %v", fs.signals, fs.restarts)
	}
	if len(out) != 1 || !strings.Contains(out[0], "Reloading kolo runner mac (pid 42)") {
		t.Errorf("out %q", out)
	}

	// --restart keeps the old behaviour: restart the runner service.
	fs = &fakeServices{parents: fs.parents}
	afterUpdate(exe, true, fs.services())
	if len(fs.signals) != 0 || !reflect.DeepEqual(fs.restarts, []bool{true}) {
		t.Errorf("--restart: signals %v restarts %v", fs.signals, fs.restarts)
	}

	// A runner from a kolo that cannot reload (no status file) is restarted.
	fs = &fakeServices{}
	afterUpdate(exe, false, fs.services())
	if len(fs.signals) != 0 || !reflect.DeepEqual(fs.restarts, []bool{true}) {
		t.Errorf("old runner: signals %v restarts %v", fs.signals, fs.restarts)
	}
	ta := newTestApp(t)
	if code := ta.do("update", "--restart", "--no-restart"); code != exitUsage {
		t.Errorf("--restart --no-restart: exit %d", code)
	}
}

func TestRunnerReloadAndStatusCommands(t *testing.T) {
	ta := newTestApp(t)
	t.Setenv("HOME", t.TempDir())
	sdir, _ := runner.StatusDir()
	path := runner.StatusPath(sdir, 4242)
	unlock, err := runner.HoldStatusLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	start := time.Now().UTC().Add(-time.Hour)
	old := runner.WorkerStatus{Pid: 100, State: runner.WorkerActive, Started: start,
		WorkerInfo: runner.WorkerInfo{Version: "v1", Concurrency: 3, Timeout: "20m0s", DrainTimeout: "20m0s"},
		Runs:       []runner.RunInfo{{ID: "run-12345678abc", Agent: "elliot", Room: "studio", Started: start}}}
	st := runner.ParentStatus{Pid: 4242, Exe: "/bin/kolo", Name: "mac", Profile: "runner", Started: start, Workers: []runner.WorkerStatus{old}}
	if err := runner.WriteStatus(path, st); err != nil {
		t.Fatal(err)
	}
	// The fake parent answers SIGHUP as the real one does: a new worker
	// comes up and the old one drains.
	var sent []int
	defer func(f func(int, os.Signal) error) { signalPid = f }(signalPid)
	signalPid = func(pid int, sig os.Signal) error {
		if sig != syscall.SIGHUP {
			t.Errorf("signal %v", sig)
		}
		sent = append(sent, pid)
		go func() {
			time.Sleep(300 * time.Millisecond)
			now := time.Now().UTC()
			o := old
			o.State, o.DrainStarted = runner.WorkerDraining, &now
			st.Workers = []runner.WorkerStatus{o, {Pid: 101, State: runner.WorkerActive, Started: now,
				WorkerInfo: runner.WorkerInfo{Version: "v2", Concurrency: 5, Timeout: "3h0m0s", Budget: "1h0m0s", Stall: "15m0s"}, Runs: []runner.RunInfo{}}}
			_ = runner.WriteStatus(path, st)
		}()
		return nil
	}
	if code := ta.do("runner", "reload"); code != exitOK {
		t.Fatalf("exit %d: %s", code, ta.errb.String())
	}
	out := ta.out.String()
	if !reflect.DeepEqual(sent, []int{4242}) || !strings.Contains(out, "New worker 101 is up (kolo v2, up to 5 runs, budget 1h, stall 15m, backstop 3h)") ||
		!strings.Contains(out, "Old worker 100 is draining: 1 run(s)") {
		t.Errorf("sent %v, out:\n%s", sent, out)
	}
	if code := ta.do("runner", "status"); code != exitOK {
		t.Fatal(ta.errb.String())
	}
	out = ta.out.String()
	// A worker from before 0064 shows its timeout; a new one its budget,
	// stall window and backstop.
	for _, want := range []string{"kolo runner mac (pid 4242, profile runner", "worker 100  draining  kolo v1, up to 3 runs, timeout 20m", "run run-1234  @elliot in #studio",
		"worker 101  active  kolo v2, up to 5 runs, budget 1h, stall 15m, backstop 3h"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
	// Another profile's runner is left alone.
	if code := ta.do("--profile", "other", "runner", "reload", "--no-wait"); code != exitErr || !strings.Contains(ta.errb.String(), "no kolo runner is running") {
		t.Errorf("exit %d: %s", code, ta.errb.String())
	}
	// A status file whose parent is gone (killed) does not count.
	unlock()
	if code := ta.do("runner", "status"); code != exitOK || !strings.Contains(ta.out.String(), "No kolo runner is running") {
		t.Errorf("stale status: %s", ta.out.String())
	}
}

// syncBuffer is a bytes.Buffer safe for a process's output and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestRunnerProcessReload runs the real kolo runner: one parent process
// throughout (what launchd or systemd sees), a worker that kolo runner
// reload replaces, and a clean stop on SIGTERM.
func TestRunnerProcessReload(t *testing.T) {
	if testing.Short() {
		t.Skip("builds kolo")
	}
	tmp := t.TempDir()
	kolo := filepath.Join(tmp, "kolo")
	build := exec.Command("go", "build", "-o", kolo, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	var mu sync.Mutex
	heartbeats := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/api/v1/runner/heartbeat":
			var hb map[string]any
			_ = json.Unmarshal(b, &hb)
			mu.Lock()
			heartbeats[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"agents":[],"lease_seconds":120}`)
		case "/api/v1/runner/claim":
			time.Sleep(100 * time.Millisecond)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	home := filepath.Join(tmp, "home")
	bin := filepath.Join(tmp, "bin")
	os.MkdirAll(home, 0o700)
	os.MkdirAll(bin, 0o700)
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "AGORA_URL=" + srv.URL, "AGORA_KEY=agora_TestKey0123456789",
		"KOLO_KEYSTORE=file", "XDG_CONFIG_HOME=" + filepath.Join(home, ".config")}
	logs := &syncBuffer{}
	parent := exec.Command(kolo, "runner", "--runtime", "claude", "--outer-sandbox=false", "--dir", filepath.Join(tmp, "runner"))
	parent.Env, parent.Stdout, parent.Stderr = env, logs, logs
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- parent.Wait() }()
	defer func() {
		_ = parent.Process.Kill()
		t.Logf("runner log:\n%s", logs.String())
	}()
	kolo2 := func(args ...string) string {
		c := exec.Command(kolo, args...)
		c.Env = env
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("kolo %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	statusOf := func() runner.ParentStatus {
		var out struct {
			Runners []runner.ParentStatus `json:"runners"`
		}
		_ = json.Unmarshal([]byte(kolo2("runner", "status", "--json")), &out)
		if len(out.Runners) != 1 {
			return runner.ParentStatus{}
		}
		return out.Runners[0]
	}
	wait := func(what string, cond func(runner.ParentStatus) bool) runner.ParentStatus {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			select {
			case err := <-exited:
				t.Fatalf("the parent exited while waiting for %s: %v", what, err)
			default:
			}
			if st := statusOf(); cond(st) {
				return st
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	st := wait("the first worker", func(st runner.ParentStatus) bool {
		return len(st.Workers) == 1 && st.Workers[0].State == runner.WorkerActive
	})
	if st.Pid != parent.Process.Pid {
		t.Fatalf("status pid %d, parent %d", st.Pid, parent.Process.Pid)
	}
	first := st.Workers[0].Pid
	out := kolo2("runner", "reload")
	if !strings.Contains(out, "is up") {
		t.Errorf("reload said:\n%s", out)
	}
	st = wait("the old worker to exit", func(st runner.ParentStatus) bool {
		return len(st.Workers) == 1 && st.Workers[0].Pid != first && st.Workers[0].State == runner.WorkerActive
	})
	if st.Pid != parent.Process.Pid {
		t.Errorf("the parent changed: %d", st.Pid)
	}
	if err := syscall.Kill(first, 0); err == nil {
		t.Errorf("the old worker %d is still running", first)
	}
	if err := parent.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("parent exit: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the parent did not stop")
	}
	if err := syscall.Kill(st.Workers[0].Pid, 0); err == nil {
		t.Errorf("the worker %d outlived the parent", st.Workers[0].Pid)
	}
	sdir := filepath.Join(home, ".local", "share", "agora-runner", ".runner")
	if ents, _ := filepath.Glob(filepath.Join(sdir, "*.json")); len(ents) != 0 {
		t.Errorf("status files left: %v", ents)
	}
	for _, want := range []string{"reload: starting a new worker", "reload: new worker", "old worker", "draining", "exited after draining"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q", want)
		}
	}
}
