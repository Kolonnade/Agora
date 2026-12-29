package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

// TestVMGateLive (0148) drives a real VM through the gateway from inside
// the real sandbox: KOLO_TART_LIVE=1 KOLO_BIN=<built kolo>. It takes a
// lease from the host's queue, clones the golden image, boots it, reads a
// shared file and deletes the clone. Not run by default.
func TestVMGateLive(t *testing.T) {
	kolo := os.Getenv("KOLO_BIN")
	if os.Getenv("KOLO_TART_LIVE") != "1" || kolo == "" {
		t.Skip("set KOLO_TART_LIVE=1 and KOLO_BIN")
	}
	home, _ := os.UserHomeDir()
	cfg := t.TempDir()
	if _, err := CopyVMHelpers(cfg, home, os.Getenv("PATH")); err != nil {
		t.Fatal(err)
	}
	g := &Grants{}
	g.Grant("tart", []string{"elliot"}, nil, "tart")
	(&UserTools{Tools: []UserTool{{Name: "tart", Gateway: "tart"}}}).Save(UserToolsPath(cfg))
	g.Save(GrantsPath(cfg))
	r := &Runner{Home: home, GrantsPath: GrantsPath(cfg), ToolsPath: UserToolsPath(cfg)}
	scratch := filepath.Join(home, ".local/share/agora-runner/.kolo-live-test")
	os.MkdirAll(scratch, 0o700)
	defer os.RemoveAll(scratch)
	r.Dir = scratch + "-runner"
	defer os.RemoveAll(r.Dir)
	ws := &Workspace{Dir: filepath.Join(home, "Developer"), Scratch: scratch}
	ws.Deny = confine.DenyPatterns(ws.Dir, home, confine.DefaultWorkspaceDeny())
	run := &Run{ID: "11111111-0000-4000-8000-00000000live", Token: "live-token", Agent: Agent{Handle: "elliot"}, Room: Room{Slug: "x"}}
	gate, err := r.startVMGate(context.Background(), run, ws)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close()
	for _, tool := range VMGateTools {
		os.Remove(filepath.Join(gate.bin, tool))
		os.Symlink(kolo, filepath.Join(gate.bin, tool))
	}
	j := r.jail(cli.Claude, ws, scratch, "")
	j.RO = append(j.RO, filepath.Dir(kolo))
	j.ProxyPort, j.Ports = 9, []int{confine.Port(gate.ln)}
	prof := filepath.Join(t.TempDir(), "p.sb")
	os.WriteFile(prof, []byte(j.Seatbelt()), 0o600)
	script := `set -eu
if /opt/homebrew/bin/tart list >/dev/null 2>&1; then echo "real tart worked in the sandbox"; exit 9; fi
LEASE=$(tart-lease acquire --label live-test)
VM=kolo-gate-live-$$
tart clone "$(tart-golden require)" "$VM"
EXPORT=$(mktemp -d "$SCRATCH/export.XXXX"); echo hello-from-host > "$EXPORT/hi.txt"
tart run "$VM" --dir=run:"$EXPORT" > /dev/null 2>&1 &
n=0; until tart exec "$VM" true 2>/dev/null; do n=$((n+1)); [ $n -lt 60 ] || exit 8; sleep 3; done
tart exec "$VM" cat "/Volumes/My Shared Files/run/hi.txt"
tart exec "$VM" sw_vers -productVersion
if tart exec "$VM" sh -c 'echo x > "/Volumes/My Shared Files/run/w"' 2>/dev/null; then echo "share was writable"; exit 7; fi
tart-lease status | head -3
tart stop "$VM"; tart delete "$VM"
tart-lease release --id "$LEASE"
echo done`
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sandbox-exec", "-f", prof, "/bin/sh", "-c", script)
	env := append(os.Environ(), "SCRATCH="+scratch)
	cmd.Env = setEnv(env, gate.Env(os.Getenv("PATH")))
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
}
