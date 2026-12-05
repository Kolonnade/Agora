package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestGrantsForRevoke(t *testing.T) {
	g := &Grants{}
	if err := g.Grant("tart", []string{"@Elliot", "dennis"}, []string{"#Agora-Playground"}); err != nil {
		t.Fatal(err)
	}
	if err := g.Grant("tart", []string{"james"}, []string{"agora-playground"}); err != nil {
		t.Fatal(err)
	}
	if err := g.Grant("docker-nope", []string{"x"}, nil); err == nil {
		t.Error("unknown capability granted")
	}
	if err := g.Grant("tart", nil, nil); err == nil {
		t.Error("grant with no agent")
	}
	if len(g.Grants) != 1 || !slices.Equal(g.Grants[0].Agents, []string{"dennis", "elliot", "james"}) {
		t.Fatalf("grants %+v", g.Grants)
	}
	if got := g.For("elliot", "agora-playground"); !slices.Equal(got, []string{"tart"}) {
		t.Errorf("elliot in room: %v", got)
	}
	if got := g.For("elliot", "hackathon"); got != nil {
		t.Errorf("elliot in another room: %v", got)
	}
	if got := g.For("gideon", "agora-playground"); got != nil {
		t.Errorf("gideon: %v", got)
	}
	if !g.Revoke("tart", []string{"elliot"}) || g.For("elliot", "agora-playground") != nil || g.For("dennis", "agora-playground") == nil {
		t.Errorf("revoke elliot: %+v", g.Grants)
	}
	if !g.Revoke("tart", nil) || len(g.Grants) != 0 {
		t.Errorf("revoke all: %+v", g.Grants)
	}
	path := filepath.Join(t.TempDir(), "kolo", "grants.json")
	g.Grant("tart", []string{"elliot"}, nil)
	if err := g.Save(path); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	back, err := LoadGrants(path)
	if err != nil || !slices.Equal(back.For("elliot", "any-room"), []string{"tart"}) {
		t.Errorf("load: %v %+v", err, back)
	}
	if none, err := LoadGrants(filepath.Join(t.TempDir(), "missing.json")); err != nil || len(none.Grants) != 0 {
		t.Errorf("missing file: %v %+v", err, none)
	}
}

func grantRunner(t *testing.T, home string, agents ...string) *Runner {
	t.Helper()
	path := filepath.Join(t.TempDir(), "grants.json")
	g := &Grants{}
	if len(agents) > 0 {
		if err := g.Grant("tart", agents, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.Save(path); err != nil {
		t.Fatal(err)
	}
	return &Runner{Home: home, GrantsPath: path}
}

func TestCapabilityJail(t *testing.T) {
	home := t.TempDir()
	r := grantRunner(t, home, "elliot")
	run := &Run{Agent: Agent{Handle: "elliot"}, Room: Room{Slug: "agora-playground"}}
	// Tart goes through the VM gateway (0148): the sandbox opens nothing.
	j := &Jail{Home: home}
	r.capabilityJail(run, j)
	if len(j.RO)+len(j.RW)+len(j.UnixSockets)+len(j.Frozen) != 0 {
		t.Fatalf("tart opened the sandbox: %+v", j)
	}
	if n := r.capabilityNote(run); !strings.Contains(n, "Granted by your owner: Tart VMs") || !strings.Contains(n, "tart-lease acquire") {
		t.Errorf("note: %q", n)
	}
	if n := r.capabilityNote(&Run{Agent: Agent{Handle: "gideon"}}); !strings.Contains(n, "Not granted to you here: tart") ||
		!strings.Contains(n, "kolo runner grant <name> --agent gideon") {
		t.Errorf("gideon's note: %q", n)
	}
}

// TestSeatbeltTart checks, on a Mac with Tart, that a run cannot use
// ~/.tart even when granted Tart: only the gateway can (0148).
func TestSeatbeltTart(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := OuterSandbox(context.Background()); err != nil {
		t.Skipf("no Seatbelt here: %v", err)
	}
	tart, err := exec.LookPath("tart")
	if err != nil {
		t.Skip("tart not installed")
	}
	home, _ := os.UserHomeDir()
	if _, err := os.Stat(filepath.Join(home, ".tart", "vms")); err != nil {
		t.Skip("no ~/.tart/vms")
	}
	r := grantRunner(t, home, "elliot")
	j := &Jail{Home: home}
	r.capabilityJail(&Run{Agent: Agent{Handle: "elliot"}}, j)
	prof := filepath.Join(t.TempDir(), "p.sb")
	os.WriteFile(prof, []byte(j.Seatbelt()), 0o600)
	cmd := exec.Command("sandbox-exec", "-f", prof, tart, "list")
	if err := cmd.Run(); err == nil {
		t.Error("tart list worked inside the sandbox")
	}
}

func TestPreflight(t *testing.T) {
	home := t.TempDir()
	r := grantRunner(t, home, "elliot")
	r.Name = "mac"
	task := &TaskInfo{ID: "f5c1c71a-0da6-4f30-a90e-d4eb226849e4", Status: "claimed", Requires: []string{"tart"}}
	if out := r.preflight(context.Background(), &Run{Agent: Agent{Handle: "elliot"}, Task: task}); out != nil {
		t.Errorf("granted agent stopped: %+v", out)
	}
	out := r.preflight(context.Background(), &Run{Agent: Agent{Handle: "dennis"}, Task: task})
	if out == nil || !strings.Contains(out.Text, "kolo runner grant tart --agent dennis") || !strings.HasSuffix(out.Text, "Next: blocked: missing tart") {
		t.Fatalf("preflight: %+v", out)
	}
	if out := r.preflight(context.Background(), &Run{Agent: Agent{Handle: "dennis"}, Task: &TaskInfo{ID: "x"}}); out != nil {
		t.Errorf("task without requires stopped: %+v", out)
	}
}

// TestRunnerTart (0149): --tart gives every run with a shell the tart
// capability without grants; chat runs still get none.
func TestRunnerTart(t *testing.T) {
	r := &Runner{Tart: true}
	run := &Run{Agent: Agent{Handle: "anyone"}, Room: Room{Slug: "r"}}
	if got := r.capabilitiesFor(run); len(got) != 1 || got[0] != "tart" {
		t.Errorf("workspace run: %v", got)
	}
	run.Agent.Access = AccessChat
	if got := r.capabilitiesFor(run); len(got) != 0 {
		t.Errorf("chat run: %v", got)
	}
}
