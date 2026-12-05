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
	j := &Jail{Home: home}
	r.capabilityJail(run, j)
	if !slices.Contains(j.RW, filepath.Join(home, ".tart")) || !slices.Contains(j.UnixSockets, filepath.Join(home, ".tart")) ||
		!slices.Contains(j.RO, filepath.Join(home, "bin")) || len(j.Frozen) == 0 {
		t.Fatalf("jail %+v", j)
	}
	j.ProxyPort = 9
	sb := j.Seatbelt()
	for _, want := range []string{"remote unix-socket (subpath \"" + home, "allow file-write-times", ".tart\")"} {
		if !strings.Contains(sb, want) {
			t.Errorf("profile lacks %q", want)
		}
	}
	if !strings.Contains(r.capabilityNote(run), "Granted by your owner: Tart VMs") {
		t.Errorf("note: %q", r.capabilityNote(run))
	}

	// Another agent, a chat-only run: nothing.
	for _, other := range []*Run{
		{Agent: Agent{Handle: "gideon"}, Room: Room{Slug: "agora-playground"}},
		{Agent: Agent{Handle: "elliot", Access: AccessChat}, Room: Room{Slug: "agora-playground"}},
	} {
		j := &Jail{Home: home}
		r.capabilityJail(other, j)
		if len(j.RW)+len(j.UnixSockets)+len(j.Frozen) != 0 {
			t.Errorf("%s/%s got %+v", other.Agent.Handle, other.Agent.Access, j)
		}
	}
	if n := r.capabilityNote(&Run{Agent: Agent{Handle: "gideon"}}); !strings.Contains(n, "Not granted to you here: tart") ||
		!strings.Contains(n, "kolo runner grant <name> --agent gideon") {
		t.Errorf("gideon's note: %q", n)
	}
}

// TestSeatbeltTart checks, on a Mac with Tart, that a granted run can list
// VMs and cannot write a golden image, and that without the grant it
// cannot read ~/.tart at all. It reads the real ~/.tart and starts no VM.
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
	golden, _ := filepath.Glob(filepath.Join(home, ".tart", "vms", "*golden*"))
	runAs := func(j *Jail, script string) error {
		prof := filepath.Join(t.TempDir(), "p.sb")
		os.WriteFile(prof, []byte(j.Seatbelt()), 0o600)
		cmd := exec.Command("sandbox-exec", "-f", prof, "/bin/sh", "-c", script)
		cmd.Env = append(os.Environ(), "TART="+tart)
		return cmd.Run()
	}
	none := &Jail{Home: home}
	if err := runAs(none, `"$TART" list`); err == nil {
		t.Error("tart list worked without the grant")
	}
	r := grantRunner(t, home, "elliot")
	j := &Jail{Home: home}
	r.capabilityJail(&Run{Agent: Agent{Handle: "elliot"}}, j)
	if err := runAs(j, `"$TART" list >/dev/null`); err != nil {
		t.Errorf("tart list with the grant: %v", err)
	}
	if len(golden) > 0 {
		probe := filepath.Join(golden[0], ".kolo-write-probe")
		if err := runAs(j, "echo x > '"+probe+"'"); err == nil {
			os.Remove(probe)
			t.Errorf("wrote into golden image %s", golden[0])
		}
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
