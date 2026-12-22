package runtimehost

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/runtime"
)

// hostEnv, set to 1, makes the test binary run `kolo runtime-host`.
const hostEnv = "AGORA_TEST_RUNTIME_HOST"

func TestMain(m *testing.M) {
	if os.Getenv(runtime.FakeCLIEnv) == "1" {
		os.Exit(runtime.FakeCLI(os.Args[1:], os.Stdin, os.Stdout))
	}
	runtime.RegisterFakes()
	if os.Getenv(hostEnv) == "1" {
		os.Exit(Main(os.Args[1:], os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

// shortDir is a temporary folder with a path short enough for Unix
// sockets (t.TempDir's are too long on macOS).
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "kh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	_ = os.Chmod(d, 0o700)
	return d
}

func testManager(t *testing.T, inProcess bool) *Manager {
	m := &Manager{Dir: filepath.Join(shortDir(t), "hosts"), InProcess: inProcess,
		Adapters: map[string]string{cli.Claude: runtime.Fake}, Bins: map[string]string{cli.Claude: os.Args[0]}, Logf: t.Logf}
	if !inProcess {
		m.Exe, m.Args, m.Env = os.Args[0], []string{}, []string{hostEnv + "=1"}
	}
	return m
}

func testSpec(t *testing.T, key string) runner.LiveSpec {
	work := t.TempDir()
	state := filepath.Join(work, ".state")
	os.MkdirAll(state, 0o700)
	return runner.LiveSpec{Key: key, Name: "@elliot in #studio (queue)", Runtime: cli.Claude, Home: work, WorkDir: work, Scratch: work, StateDir: state,
		Access: runner.AccessWorkspace, System: "Your codename is Marigold.", MCPSecret: "kolo_live_test",
		Env: []string{"PATH=/usr/bin:/bin", "HOME=" + work}}
}

// turn sends one turn and returns its turn end, checking that a usage
// event of the same turn came first.
func turn(t *testing.T, h runner.LiveHost, id, text string) runner.LiveEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	d, err := h.Send(ctx, id, text)
	if err != nil || d != runner.LiveStarted {
		t.Fatalf("send %s: %v %v", id, d, err)
	}
	usage := false
	for {
		select {
		case ev, ok := <-h.Events():
			if !ok {
				t.Fatalf("events closed during turn %s", id)
			}
			if ev.TurnID != id && ev.Kind != runner.LiveExited {
				t.Fatalf("event of turn %q during %s: %+v", ev.TurnID, id, ev)
			}
			switch ev.Kind {
			case runner.LiveUsage:
				usage = ev.Usage != nil
			case runner.LiveTurnEnd:
				if !usage {
					t.Errorf("turn %s ended without its usage first", id)
				}
				return ev
			case runner.LiveExited:
				t.Fatalf("exited during turn %s: %+v", id, ev)
			}
		case <-ctx.Done():
			t.Fatalf("turn %s did not end", id)
		}
	}
}

func drainExit(t *testing.T, h runner.LiveHost) runner.LiveEvent {
	t.Helper()
	var last runner.LiveEvent
	timeout := time.After(15 * time.Second)
	for {
		select {
		case ev, ok := <-h.Events():
			if !ok {
				return last
			}
			last = ev
		case <-timeout:
			t.Fatal("events never closed")
		}
	}
}

// The host's whole life with the fake runtime, in-process and as its own
// process (kolo runtime-host): start, two turns in one session, stop at
// the boundary, resume in a new host.
func TestHostLifecycle(t *testing.T) {
	for _, mode := range []string{"in-process", "process"} {
		t.Run(mode, func(t *testing.T) {
			m := testManager(t, mode == "in-process")
			spec := testSpec(t, "ag1/queue:r1")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			h, err := m.Open(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "process" && (h.Pid() == 0 || h.Pid() == os.Getpid()) {
				t.Errorf("host pid %d: not its own process", h.Pid())
			}
			if !m.Supports(cli.Claude) || m.Supports("nope") {
				t.Error("Supports")
			}
			sid := h.SessionID()
			if sid == "" {
				t.Fatal("no session id after start")
			}
			e1 := turn(t, h, "run-1", "Remember the word tangerine. What is your codename?")
			if e1.Status != "completed" || e1.Text != "Marigold" {
				t.Errorf("turn 1: %+v", e1)
			}
			e2 := turn(t, h, "run-2", "What word did I ask you to remember?")
			if e2.Text != "tangerine" || e2.Usage == nil || e2.Usage.CacheReadTokens != 50 {
				t.Errorf("turn 2 (same session, per-turn usage): %+v %+v", e2, e2.Usage)
			}
			if err := h.Narrow(ctx); err != nil {
				t.Errorf("narrow: %v", err)
			}
			if err := h.Stop(ctx); err != nil {
				t.Errorf("stop: %v", err)
			}
			if ex := drainExit(t, h); ex.Kind != runner.LiveExited || ex.ExitCode != 0 {
				t.Errorf("last event %+v", ex)
			}
			socks, _ := filepath.Glob(filepath.Join(m.Dir, "*.sock"))
			if len(socks) != 0 {
				t.Errorf("sockets left: %v", socks)
			}
			view, _ := os.ReadFile(filepath.Join(m.Dir, hashName(spec.Key)+".log"))
			for _, want := range []string{"● @elliot in #studio (queue): claude", "▶ turn run-1 (started)", "■ turn run-2 completed", "⚠ narrowed", "● exited (code 0)"} {
				if !strings.Contains(string(view), want) {
					t.Errorf("view lacks %q:\n%s", want, view)
				}
			}
			if strings.Contains(string(view), "kolo_live_test") {
				t.Errorf("the view shows the MCP secret:\n%s", view)
			}
			if fi, err := os.Stat(m.Dir); err != nil || fi.Mode().Perm() != 0o700 {
				t.Errorf("socket folder mode %v %v", fi.Mode(), err)
			}

			// Resume in a new host.
			spec.ResumeID = sid
			h2, err := m.Open(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			if h2.SessionID() != sid {
				t.Errorf("resumed session %q, want %q", h2.SessionID(), sid)
			}
			if e := turn(t, h2, "run-3", "Which word did I ask you to remember?"); e.Text != "tangerine" {
				t.Errorf("after resume: %+v", e)
			}
			_ = h2.Stop(ctx)
			drainExit(t, h2)
		})
	}
}

// A host whose runner goes away stops its runtime and exits.
func TestHostControllerGone(t *testing.T) {
	m := testManager(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, err := m.Open(ctx, testSpec(t, "ag1/review:r1"))
	if err != nil {
		t.Fatal(err)
	}
	c := h.(*client)
	pid := c.Pid()
	c.conn.Close()
	select {
	case <-c.gone:
	case <-time.After(10 * time.Second):
		t.Fatal("client never saw the host go")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		p, _ := os.FindProcess(pid)
		if p == nil || p.Signal(syscall.Signal(0)) != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("host %d still running after its runner went away", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
	view, _ := os.ReadFile(filepath.Join(m.Dir, hashName("ag1/review:r1")+".log"))
	if !strings.Contains(string(view), "the runner disconnected") {
		t.Errorf("view:\n%s", view)
	}
}

// A runner speaking another protocol version is refused, and a second
// controller is refused while one is connected.
func TestHostProtocol(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "h.sock")
	ln, err := listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(sock); fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %v", fi.Mode())
	}
	host := &Host{Out: &strings.Builder{}}
	go host.Serve(ln)
	defer ln.Close()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	b, _ := encodeLine(Request{Op: OpHello, ID: 1, Version: Version + 1})
	conn.Write(b)
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(line, "protocol version") {
		t.Errorf("hello with another version: %q %v", line, err)
	}
	second, err := net.Dial("unix", sock)
	if err == nil {
		second.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 1)
		if _, err := second.Read(buf); err == nil {
			t.Error("a second controller was served")
		}
		second.Close()
	}
}

// Main refuses a socket in a folder others can open.
func TestMainSocketFolder(t *testing.T) {
	d := shortDir(t)
	os.Chmod(d, 0o755)
	var out, errb strings.Builder
	if code := Main([]string{"--socket", filepath.Join(d, "x.sock")}, &out, &errb); code != 2 || !strings.Contains(errb.String(), "0700") {
		t.Errorf("code %d: %s", code, errb.String())
	}
}

// TestDialHostBeforeListen: a host's socket file appears at bind, a moment
// before it listens; a dial in that window is refused, and Open tries
// again instead of failing the run.
func TestDialHostBeforeListen(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "kh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
	if _, err := net.Dial("unix", sock); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("a dial between bind and listen: %v, want refused", err)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		syscall.Listen(fd, 8)
		f := os.NewFile(uintptr(fd), sock)
		ln, err := net.FileListener(f)
		f.Close()
		if err != nil {
			return
		}
		t.Cleanup(func() { ln.Close() })
		h := &Host{}
		go h.Serve(ln)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := dialHost(ctx, sock, func() bool { return true })
	if err != nil {
		t.Fatalf("dialHost: %v", err)
	}
	c.conn.Close()
}

// A runtime whose CLI is stopped (state T, as by its terminal in E14) is
// resumed, and the host says so in its view and to the runner (0189).
func TestHostStoppedRuntime(t *testing.T) {
	old := runtime.StoppedCheckInterval
	runtime.StoppedCheckInterval = 50 * time.Millisecond
	t.Cleanup(func() { runtime.StoppedCheckInterval = old })
	m := testManager(t, true)
	spec := testSpec(t, "ag1/queue:r2")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, err := m.Open(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	turn(t, h, "run-1", "What is your codename?")
	out, err := exec.Command("pgrep", "-P", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		t.Fatalf("pgrep: %v", err)
	}
	var cli int
	for _, f := range strings.Fields(string(out)) {
		pid, _ := strconv.Atoi(f)
		if args, _ := exec.Command("ps", "-o", "command=", "-p", f).Output(); strings.Contains(string(args), os.Args[0]) {
			cli = pid
		}
	}
	if cli == 0 {
		t.Fatalf("no fake CLI among the children %q", out)
	}
	if err := syscall.Kill(cli, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	var notice runner.LiveEvent
	select {
	case notice = <-h.Events():
	case <-ctx.Done():
		t.Fatal("no notice")
	}
	if notice.Kind != runner.LiveNotice || !strings.Contains(notice.Err, "state T") || notice.TurnID != "" {
		t.Errorf("event %+v, want a notice of the stop", notice)
	}
	// Resumed: the next turn runs.
	if e := turn(t, h, "run-2", "What is your codename?"); e.Text != "Marigold" {
		t.Errorf("turn after the resume: %+v", e)
	}
	_ = h.Stop(ctx)
	drainExit(t, h)
	view, _ := os.ReadFile(m.ViewPath(spec.Key))
	if !strings.Contains(string(view), "⚠ the CLI (pid "+strconv.Itoa(cli)+") was stopped (state T") {
		t.Errorf("view lacks the stop:\n%s", view)
	}
}

// The host's view shows neither a turn's nor the model's Agora keys (0200).
func TestHostViewRedactsAgoraKeys(t *testing.T) {
	const key = "agora_AbCdEfGh0123456789"
	var out strings.Builder
	h := &Host{Out: &out}
	h.viewEvent(runner.LiveEvent{Kind: runner.LiveText, Text: "it is " + key})
	h.viewEvent(runner.LiveEvent{Kind: runner.LiveTurnEnd, Status: "failed", Err: "bad " + key})
	if strings.Contains(out.String(), key) || strings.Count(out.String(), "[redacted]") != 2 {
		t.Errorf("view: %s", out.String())
	}
}

// A runner that started before an update sends a sandbox without what this
// host's policy needs: the host adds kolo's own folder (0200).
func TestHostClosesKoloFolder(t *testing.T) {
	old := confine.SandboxExec
	dir := t.TempDir()
	prof := filepath.Join(dir, "profile")
	confine.SandboxExec = filepath.Join(dir, "sandbox-exec")
	t.Cleanup(func() { confine.SandboxExec = old })
	if err := os.WriteFile(confine.SandboxExec, []byte("#!/bin/sh\nprintf '%s' \"$2\" > '"+prof+"'; shift 2; exec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := testManager(t, true)
	spec := testSpec(t, "ag1/queue:r1")
	spec.Sandbox = &confine.Sandbox{Mech: "seatbelt", Runtime: cli.Claude, Home: spec.Home, Hosts: []string{"*"}, Prebuilt: &confine.Jail{Home: spec.Home}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, err := m.Open(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(ctx)
	b, _ := os.ReadFile(prof)
	if want := `(deny file-read* file-write* (subpath "` + filepath.Join(spec.Home, ".config/kolo") + `"))`; !strings.Contains(string(b), want) {
		t.Errorf("profile lacks %s:\n%s", want, b)
	}
}

// specTap is a runtime that keeps the spec it is started with.
type specTap struct{ got chan runtime.Spec }

func (s *specTap) Start(_ context.Context, spec runtime.Spec) error {
	s.got <- spec
	return errors.New("only looking")
}
func (*specTap) Send(context.Context, runtime.Turn) (runtime.Delivery, error) {
	return 0, runtime.ErrExited
}
func (*specTap) Interrupt(context.Context) error    { return nil }
func (*specTap) Events() <-chan runtime.Event       { return nil }
func (*specTap) Idle() bool                         { return true }
func (*specTap) Compact(context.Context) error      { return nil }
func (*specTap) Stop(context.Context) error         { return nil }
func (*specTap) SessionID() string                  { return "" }
func (*specTap) Capabilities() runtime.Capabilities { return runtime.Capabilities{} }

// The adapter gets Agora's names and the access the runner decided, for
// each runtime: without them the library uses its own names, and leaves
// kolo's folder and keys out of its rules and steps (0201).
func TestHostSpecHasAgorasNames(t *testing.T) {
	got := make(chan runtime.Spec, 1)
	runtime.Register("spec-tap", func() runtime.Runtime { return &specTap{got} })
	for _, rt := range cli.AllRuntimes {
		for _, access := range []string{runner.AccessChat, runner.AccessWorkspace, runner.AccessFull} {
			ls := testSpec(t, "ag1/queue:r1")
			ls.Runtime, ls.Access, ls.UnsandboxedShell, ls.OpenCodePlugins, ls.ResumeID = rt, access, true, true, "sess-1"
			h := &Host{done: make(chan struct{})}
			if err := h.start(&ls, "spec-tap"); err == nil {
				t.Fatal("started")
			}
			s := <-got
			if s.MCPName != "agora" || s.TokenEnv != "AGORA_RUN_TOKEN" || s.ClientName != "kolo" || s.Access != access || !slices.Contains(s.HomeDeny, ".config/kolo") ||
				!s.UnsandboxedShell || !s.OpenCodePlugins || s.ResumeID != "sess-1" {
				t.Errorf("%s %s: %+v", rt, access, s)
			}
			ex := s.Extractor()
			if st, _ := ex.ToolStep("1", "agora_claim_task", nil, ""); st.Text != "Claiming task" {
				t.Errorf("step %q", st.Text)
			}
			if st, _ := ex.ToolStep("2", "x:agora_AbCdEfGh0123456789", nil, ""); strings.Contains(st.Text, "AbCdEfGh") {
				t.Errorf("a step shows an Agora key: %q", st.Text)
			}
			if !ex.San.IsDeniedPath(filepath.Join(ls.Home, ".config/kolo/config.json")) {
				t.Error("a step may name kolo's configuration")
			}
		}
	}
}
