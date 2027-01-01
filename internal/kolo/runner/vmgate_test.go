package runner

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
)

// fakeTart records what the gateway runs and answers like the real tools.
type fakeTart struct {
	mu    sync.Mutex
	calls []string
	// shared is what tart run finds in src/app.js of the shared folder.
	shared string
}

func (f *fakeTart) run(_ context.Context, argv []string, in io.Reader, out, errw io.Writer) int {
	f.mu.Lock()
	f.calls = append(f.calls, strings.Join(argv, " "))
	f.mu.Unlock()
	switch {
	case argv[0] == "tart" && argv[1] == "run":
		_, dir, _ := strings.Cut(argv[len(argv)-1], "run:")
		b, _ := os.ReadFile(filepath.Join(strings.TrimSuffix(dir, ":ro"), "src", "app.js"))
		f.shared = string(b)
	case argv[0] == "tart-lease" && argv[1] == "acquire":
		io.WriteString(out, "lease-7\n")
	case argv[0] == "tart-golden" && argv[1] == "path":
		io.WriteString(out, "uitest-golden\n")
	case argv[0] == "tart" && argv[1] == "exec" && in != nil:
		io.Copy(out, in)
	case argv[0] == "tart" && argv[1] == "exec":
		io.WriteString(out, "guest says hi\n")
	}
	return 0
}

func (f *fakeTart) ran(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, s) {
			return true
		}
	}
	return false
}

func startTestGate(t *testing.T) (*vmGate, *fakeTart, *Workspace) {
	t.Helper()
	home := t.TempDir()
	r := grantRunner(t, home, "elliot")
	ws := &Workspace{Dir: filepath.Join(home, "Developer"), Scratch: filepath.Join(home, "scratch")}
	os.MkdirAll(ws.Dir, 0o755)
	os.MkdirAll(ws.Scratch, 0o755)
	ws.Deny = confine.DenyPatterns(ws.Dir, home, confine.DefaultWorkspaceDeny())
	run := &Run{ID: "8f0c2d4e-0000-4000-8000-000000000001", Token: "run-token", Agent: Agent{Handle: "elliot"}, Room: Room{Slug: "agora-playground"}}
	g, err := r.startVMGate(context.Background(), run, ws)
	if err != nil || g == nil {
		t.Fatalf("gate: %v %v", g, err)
	}
	f := &fakeTart{}
	g.execHook = f.run
	t.Cleanup(g.Close)
	env := g.Env("/usr/bin")
	// The gateway's own secret, not the run's Agora token, which the
	// runner keeps out of the agent's shell (neverPassed), in a variable whose
	// name Claude Code's env scrub keeps (it drops *_TOKEN, *_SECRET, ...).
	gate := envValue(env, VMGateEnv)
	addr, secret, _ := strings.Cut(gate, "/")
	if addr == "" || secret == "" || secret == run.Token || neverPassed(VMGateEnv) {
		t.Fatalf("gateway env: %v", env)
	}
	for _, w := range []string{"TOKEN", "SECRET", "KEY", "PASS", "AUTH", "CRED"} {
		if strings.Contains(VMGateEnv, w) {
			t.Fatalf("%s is named like a secret: Claude Code would scrub it", VMGateEnv)
		}
	}
	t.Setenv(VMGateEnv, gate)
	t.Setenv(TokenEnv, "")
	return g, f, ws
}

func call(t *testing.T, stdin string, argv ...string) (int, string, string) {
	t.Helper()
	var out, errw bytes.Buffer
	var in io.Reader
	if stdin != "" {
		in = strings.NewReader(stdin)
	}
	code := VMGateClient(argv[0], argv[1:], in, &out, &errw)
	return code, out.String(), errw.String()
}

// TestVMGate (0148): a run uses a VM only on its turn, only its own clone
// of the golden image, and everything is undone when the run ends.
func TestVMGate(t *testing.T) {
	g, f, ws := startTestGate(t)
	for _, tool := range VMGateTools {
		if _, err := os.Lstat(filepath.Join(g.bin, tool)); err != nil {
			t.Errorf("no %s on the run's PATH: %v", tool, err)
		}
	}

	// No turn yet: clone is refused.
	if code, _, e := call(t, "", "tart", "clone", "uitest-golden", "play-1"); code == 0 || !strings.Contains(e, "tart-lease acquire") {
		t.Fatalf("clone without a lease: %d %q", code, e)
	}
	if code, out, _ := call(t, "", "tart-lease", "acquire", "--label", "AgoraPlayground UI", "--pid", "1"); code != 0 || strings.TrimSpace(out) != "lease-7" {
		t.Fatalf("acquire: %d %q", code, out)
	}
	if !f.ran("tart-lease acquire --label agora-elliot-agoraplayground-ui --pid ") || f.ran("tart-lease acquire --label agora-elliot-agoraplayground-ui --pid 1 ") {
		t.Errorf("acquire ran as %v", f.calls)
	}
	// Only from the golden, never naming a golden, one at a time.
	if code, _, _ := call(t, "", "tart", "clone", "photocraft-app-golden", "play-1"); code == 0 {
		t.Error("cloned a non-golden source")
	}
	if code, _, _ := call(t, "", "tart", "clone", "uitest-golden", "my-golden"); code == 0 {
		t.Error("clone named golden")
	}
	if code, _, e := call(t, "", "tart", "clone", "uitest-golden", "play-1"); code != 0 {
		t.Fatalf("clone: %d %s", code, e)
	}
	if code, _, _ := call(t, "", "tart", "clone", "uitest-golden", "play-2"); code == 0 {
		t.Error("second clone on one lease")
	}
	// Someone else's VM is off limits; tart's other verbs are closed.
	for _, argv := range [][]string{
		{"tart", "exec", "switchyard-uitest-1", "true"},
		{"tart", "stop", "uitest-golden"},
		{"tart", "delete", "uitest-golden"},
		{"tart", "set", "play-1", "--memory", "64000"},
		{"tart", "push", "play-1", "ghcr.io/x/y"},
		{"tart-golden", "promote"},
		{"tart-lease", "release", "--id", "someone-else"},
	} {
		if code, _, _ := call(t, "", argv...); code == 0 {
			t.Errorf("%v was allowed", argv)
		}
	}

	// run: headless and silent, shares read only and checked.
	export := filepath.Join(ws.Scratch, "export")
	os.MkdirAll(filepath.Join(export, "src"), 0o755)
	os.WriteFile(filepath.Join(export, "src", "app.js"), []byte("x"), 0o644)
	if code, _, e := call(t, "", "tart", "run", "play-1", "--dir=run:"+export); code != 0 {
		t.Fatalf("run: %d %s", code, e)
	}
	shares := filepath.Join(g.r.Dir, ".vm-shares")
	if !f.ran("tart run play-1 --no-graphics --no-audio --dir=run:"+shares+"/") || f.shared != "x" {
		t.Errorf("run as %v, with %q", f.calls, f.shared)
	}
	if es, _ := os.ReadDir(shares); len(es) != 0 {
		t.Errorf("copies left: %v", es)
	}
	os.WriteFile(filepath.Join(export, "src", ".env"), []byte("SECRET=1"), 0o644)
	if code, _, e := call(t, "", "tart", "run", "play-1", "--dir=run:"+export); code == 0 || !strings.Contains(e, ".env") {
		t.Errorf("shared a .env: %d %q", code, e)
	}
	// The run's own temporary folder can be shared, another's can't.
	own, other := filepath.Join(t.TempDir(), "run-a"), filepath.Join(t.TempDir(), "run-b")
	writeFiles(t, own, map[string]string{"e/src/app.js": "x"})
	writeFiles(t, other, map[string]string{"e/src/app.js": "x"})
	g.setTemp(&confine.Sandbox{Prebuilt: &confine.Jail{Temp: own}})
	if code, _, e := call(t, "", "tart", "run", "play-1", "--dir=run:"+own+"/e"); code != 0 {
		t.Errorf("the run's own temporary folder: %d %s", code, e)
	}
	if code, _, e := call(t, "", "tart", "run", "play-1", "--dir=run:"+other+"/e"); code == 0 || !strings.Contains(e, "share a folder inside") {
		t.Errorf("another temporary folder: %d %s", code, e)
	}
	if code, _, _ := call(t, "", "tart", "run", "play-1", "--dir=h:"+g.r.Home); code == 0 {
		t.Error("shared the home folder")
	}
	if code, _, _ := call(t, "", "tart", "run", "play-1", "--net-bridged=en0"); code == 0 {
		t.Error("bridged networking allowed")
	}

	// exec streams, and passes stdin only with -i.
	if code, out, _ := call(t, "", "tart", "exec", "play-1", "sw_vers"); code != 0 || out != "guest says hi\n" {
		t.Errorf("exec: %d %q", code, out)
	}
	if code, out, _ := call(t, "tarball", "tart", "exec", "-i", "play-1", "tar", "-x"); code != 0 || out != "tarball" {
		t.Errorf("exec -i: %d %q", code, out)
	}

	// Releasing ends the turn: the VM is stopped and the next clone needs a
	// new lease.
	if code, _, _ := call(t, "", "tart-lease", "release", "--id", "lease-7"); code != 0 {
		t.Fatal("release refused")
	}
	if !f.ran("tart stop play-1") || !f.ran("tart-lease release --id lease-7") {
		t.Errorf("release did %v", f.calls)
	}
	if code, _, _ := call(t, "", "tart", "exec", "play-1", "true"); code == 0 {
		t.Error("exec after release")
	}

	// The run ends: its clone is deleted.
	call(t, "", "tart-lease", "acquire")
	g.Close()
	if !f.ran("tart delete play-1") || !f.ran("tart-lease release --id lease-7") {
		t.Errorf("close did %v", f.calls)
	}
	if _, err := os.Stat(g.bin); !os.IsNotExist(err) {
		t.Errorf("client commands left behind: %v", err)
	}
}

func TestVMGateWrongToken(t *testing.T) {
	startTestGate(t)
	addr, _, _ := strings.Cut(os.Getenv(VMGateEnv), "/")
	t.Setenv(VMGateEnv, addr+"/another-runs-secret")
	if code, _, _ := call(t, "", "tart", "list"); code == 0 {
		t.Error("another run's token was served")
	}
	t.Setenv(VMGateEnv, "")
	if code, _, e := call(t, "", "tart", "list"); code != 127 || !strings.Contains(e, "kolo runner grant tart") {
		t.Errorf("without a gateway: %d %q", code, e)
	}
}

// waitRan waits for the fake to have run s (a live gateway tears a turn
// down in the background).
func (f *fakeTart) waitRan(t *testing.T, s string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f.ran(s) {
		if time.Now().After(deadline) {
			t.Fatalf("never ran %q: %q", s, f.calls)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestLiveVMGatePerTurn (0187): a live process's gateway keeps its address
// for the process's life. Each turn binds it to its run: the run's own
// lease and clones, released at the turn's end. Before the first turn and
// between turns, every call is refused.
func TestLiveVMGatePerTurn(t *testing.T) {
	home := t.TempDir()
	r := grantRunner(t, home, "elliot")
	ws := &Workspace{Dir: filepath.Join(home, "Developer"), Scratch: filepath.Join(home, "scratch")}
	os.MkdirAll(ws.Dir, 0o755)
	os.MkdirAll(ws.Scratch, 0o755)
	ws.Deny = confine.DenyPatterns(ws.Dir, home, confine.DefaultWorkspaceDeny())
	g, err := r.startLiveVMGate("ag1/queue:r1", ws)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeTart{}
	g.execHook = f.run
	t.Cleanup(g.Close)
	addr := envValue(g.Env("/usr/bin"), VMGateEnv)
	t.Setenv(VMGateEnv, addr)

	refused := func(when string, argv ...string) {
		t.Helper()
		if code, _, e := call(t, "", argv...); code == 0 || !strings.Contains(e, errNoVMTurn) {
			t.Errorf("%s: %v: exit %d %q", when, argv, code, e)
		}
	}
	refused("before the first turn", "tart", "list")

	run1 := &Run{ID: "11111111-0000-4000-8000-000000000001", Token: "t1", Agent: Agent{Handle: "elliot"}, Room: Room{Slug: "studio"}}
	g.Bind(context.Background(), run1, ws)
	if g.Bound() != run1 {
		t.Fatal("turn 1 not bound")
	}
	if code, out, _ := call(t, "", "tart-lease", "acquire", "--label", "ui"); code != 0 || strings.TrimSpace(out) != "lease-7" {
		t.Fatalf("turn 1 acquire: %d %q", code, out)
	}
	if code, _, e := call(t, "", "tart", "clone", "uitest-golden", "play-1"); code != 0 {
		t.Fatalf("turn 1 clone: %s", e)
	}
	g.Unbind(run1)
	f.waitRan(t, "tart delete play-1")
	f.waitRan(t, "tart-lease release --id lease-7")

	refused("between turns", "tart", "list")
	refused("between turns", "tart", "exec", "play-1", "true")
	refused("between turns", "tart-lease", "acquire")
	if g.Refused() != 4 {
		t.Errorf("refused %d calls, want 4", g.Refused())
	}

	run2 := &Run{ID: "22222222-0000-4000-8000-000000000002", Token: "t2", Agent: Agent{Handle: "elliot"}, Room: Room{Slug: "studio"}}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	g.Bind(ctx2, run2, ws)
	if envValue(g.Env("/usr/bin"), VMGateEnv) != addr {
		t.Error("the gateway's address changed between turns")
	}
	// Turn 1's clone and lease are not turn 2's.
	if code, _, e := call(t, "", "tart", "exec", "play-1", "true"); code == 0 || !strings.Contains(e, "not a clone this run made") {
		t.Errorf("turn 2 used turn 1's clone: %d %q", code, e)
	}
	if code, _, e := call(t, "", "tart", "clone", "uitest-golden", "play-2"); code == 0 || !strings.Contains(e, "take your turn first") {
		t.Errorf("turn 2 cloned on turn 1's lease: %d %q", code, e)
	}
	if code, _, _ := call(t, "", "tart-lease", "release", "--id", "lease-7"); code == 0 {
		t.Error("turn 2 released turn 1's lease")
	}
	if code, _, _ := call(t, "", "tart-lease", "acquire"); code != 0 || !f.ran("tart-lease acquire --label agora-elliot --pid") {
		t.Fatalf("turn 2 acquire: %q", f.calls)
	}
	if code, _, e := call(t, "", "tart", "clone", "uitest-golden", "play-2"); code != 0 {
		t.Fatalf("turn 2 clone: %s", e)
	}
	// The run is stopped (its context ends): its calls are cut off, and its
	// turn's end releases what it held.
	cancel2()
	g.Unbind(run2)
	f.waitRan(t, "tart delete play-2")
	refused("after turn 2", "tart", "exec", "play-2", "true")
}

// TestLiveVMGateCloseReleases (0187): a live process that stops with a turn
// bound (stopped mid-turn, or exited) closes its gateway: the turn's VMs
// are stopped and deleted, its lease released, the commands removed, and
// nothing is served after.
func TestLiveVMGateCloseReleases(t *testing.T) {
	home := t.TempDir()
	r := grantRunner(t, home, "elliot")
	ws := &Workspace{Dir: filepath.Join(home, "Developer"), Scratch: filepath.Join(home, "scratch")}
	os.MkdirAll(ws.Scratch, 0o755)
	g, err := r.startLiveVMGate("ag1/queue:r1", ws)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeTart{}
	g.execHook = f.run
	t.Setenv(VMGateEnv, envValue(g.Env("/usr/bin"), VMGateEnv))
	run := &Run{ID: "33333333-0000-4000-8000-000000000003", Token: "t3", Agent: Agent{Handle: "elliot"}, Room: Room{Slug: "studio"}}
	g.Bind(context.Background(), run, ws)
	call(t, "", "tart-lease", "acquire")
	if code, _, e := call(t, "", "tart", "clone", "uitest-golden", "play-3"); code != 0 {
		t.Fatal(e)
	}
	g.Close()
	for _, want := range []string{"tart stop play-3", "tart delete play-3", "tart-lease release --id lease-7"} {
		if !f.ran(want) {
			t.Errorf("close didn't run %q: %q", want, f.calls)
		}
	}
	if _, err := os.Stat(g.bin); !os.IsNotExist(err) {
		t.Errorf("commands left: %v", err)
	}
	if code, _, _ := call(t, "", "tart", "list"); code == 0 {
		t.Error("served after close")
	}
	g.Bind(context.Background(), run, ws) // a late bind is ignored
	if g.Bound() != nil {
		t.Error("bound after close")
	}
}

// TestVMGateTartInOpenedFolder: tart isn't run from a folder the owner opened
// for agents to write in.
func TestVMGateTartInOpenedFolder(t *testing.T) {
	g, _, _ := startTestGate(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tart"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.r.Environ = []string{"PATH=" + dir}
	if _, err := g.cur.tartPath(); err != nil {
		t.Fatalf("tart in a closed folder: %v", err)
	}
	g.r.SandboxWrite = []string{dir}
	if p, err := g.cur.tartPath(); err == nil {
		t.Errorf("runs %s, which agents can write", p)
	}
}
