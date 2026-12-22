package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	agentrt "github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

// TestSmokeToolPresets runs the real npm, npx, pip and go under the outer
// sandbox the runner builds for a workspace run with the npm, pip, go and
// brew presets, through the run's real allow-list proxy, against the public
// registries. The home folder is a temporary one, so no real cache or
// credential is touched. It needs the network, so it runs only with
// AGORA_PRESET_SMOKE=1.
func TestSmokeToolPresets(t *testing.T) {
	if os.Getenv("AGORA_PRESET_SMOKE") != "1" {
		t.Skip("set AGORA_PRESET_SMOKE=1 to install packages from the public registries")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	// Go's module cache is read only; make it removable.
	t.Cleanup(func() { exec.Command("chmod", "-R", "u+w", home).Run() })
	dir := filepath.Join(home, ".local", "share", "agora-runner")
	r := &Runner{Dir: dir, Home: home, Outer: mech, ToolPresets: []string{"npm", "pip", "go", "brew"},
		Client: client.New("https://agora.example", runnerKey), Logf: t.Logf}
	run := sampleRun()
	run.Trigger.Author = client.Author{Handle: "brennan"}
	scratch := r.WorkDir(run)
	os.MkdirAll(filepath.Join(scratch, "outbox"), 0o700)
	ws := r.workspace(run, scratch, filepath.Join(scratch, "outbox"))
	run.ws = ws
	env := append([]string{"HOME=" + home, "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin", "TMPDIR=" + scratch, "LANG=en_US.UTF-8"},
		r.presetEnv(run, scratch)...)
	for _, c := range []struct {
		name, cmd string
		want      bool
	}{
		{"npm install", "npm init -y >/dev/null && npm install --no-audit is-number@7.0.0 && test -f node_modules/is-number/package.json", true},
		{"npx", "npx -y cowsay@1.6.0 agora-preset-ok | grep -q agora-preset-ok", true},
		{"npm cache in scratch", "test -d .tools/npm/cache/_cacache", true},
		{"pip download", "pip3 download --no-deps --disable-pip-version-check -q -d dl six==1.16.0 && ls dl | grep -q six", true},
		{"go mod download", "go mod download -json golang.org/x/text@v0.14.0 >/dev/null && test -d .tools/go/pkg/mod/golang.org/x", true},
		{"brew prefix read only", "touch /opt/homebrew/.agora-preset-test", false},
		{"unlisted host", "curl -sf -m 10 https://example.com >/dev/null", false},
	} {
		inv := &agentrt.Invocation{Command: confine.Command{Bin: "/bin/sh", Args: []string{"-c", c.cmd}, Dir: scratch}}
		wrapped, cleanup, err := r.confine(run, cli.Claude, inv, ws, filepath.Join(dir, ".runs", "x"), "", "")
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(wrapped.Bin, wrapped.Args...)
		cmd.Dir, cmd.Env = scratch, append(env, wrapped.Env...)
		out, err := cmd.CombinedOutput()
		cleanup()
		if (err == nil) != c.want {
			t.Errorf("%s: ok=%v, want %v\n%s", c.name, err == nil, c.want, lastLines(strings.TrimSpace(string(out)), 15))
		}
	}
	os.Remove("/opt/homebrew/.agora-preset-test")
}
