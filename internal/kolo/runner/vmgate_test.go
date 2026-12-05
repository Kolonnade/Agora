package runner

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// fakeTart records what the gateway runs and answers like the real tools.
type fakeTart struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeTart) run(_ context.Context, argv []string, in io.Reader, out, errw io.Writer) int {
	f.mu.Lock()
	f.calls = append(f.calls, strings.Join(argv, " "))
	f.mu.Unlock()
	switch {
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
	ws.Deny = DenyPatterns(ws.Dir, home, DefaultWorkspaceDeny)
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
	// runner keeps out of the agent's shell (envDrop), in a variable whose
	// name Claude Code's env scrub keeps (it drops *_TOKEN, *_SECRET, ...).
	gate := envValue(env, VMGateEnv)
	addr, secret, _ := strings.Cut(gate, "/")
	if addr == "" || secret == "" || secret == run.Token || slices.Contains(envDrop, VMGateEnv) {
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
	real, _ := filepath.EvalSymlinks(export)
	if !f.ran("tart run play-1 --no-graphics --no-audio --dir=run:" + real + ":ro") {
		t.Errorf("run as %v", f.calls)
	}
	os.WriteFile(filepath.Join(export, "src", ".env"), []byte("SECRET=1"), 0o644)
	if code, _, e := call(t, "", "tart", "run", "play-1", "--dir=run:"+export); code == 0 || !strings.Contains(e, ".env") {
		t.Errorf("shared a .env: %d %q", code, e)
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
