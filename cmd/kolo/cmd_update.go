package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/update"
)

const helpUpdate = `usage: kolo update [--profile name] [--check] [--no-restart]

Replace this kolo with the build the profile's Agora server serves at
<server>/downloads/kolo-<os>-<arch>. The download is checked against the
server's SHA256SUMS before it is put in place; a failed update leaves the
old kolo where it was.

kolo is out of date when its SHA-256 differs from the server's, so kolo
matches the server it talks to, whichever is newer.

After an update, the kolo runner and kolo daemon services (launchd or
systemd) that run this executable are restarted, which stops any run in
progress. Pass --no-restart to restart them yourself.

  --check        only report whether an update is available (exit 0 either way)
  --no-restart   do not restart the services

kolo never updates itself on its own: the runner logs a note when the server
has a different build.
`

func cmdUpdate(a *app, args []string) error {
	f := newFlags("update")
	check := f.Bool("check", false, "only report whether an update is available")
	noRestart := f.Bool("no-restart", false, "do not restart the runner and daemon services")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	st, err := update.Check(a.ctx, c.HTTP, res.URL)
	if err != nil {
		return err
	}
	if st.Current() {
		a.printf("kolo %s is the build %s serves; nothing to do.\n", versionString(), res.URL)
		return nil
	}
	if *check {
		a.printf("An update is available from %s (sha256 %s).\nRun: kolo update\n", res.URL, st.Want[:12])
		return nil
	}
	a.printf("Downloading %s ...\n", st.URL)
	if err := update.Apply(a.ctx, c.HTTP, st); err != nil {
		return err
	}
	a.printf("Installed %s (%s)\n", st.Exe, newVersion(st.Exe))
	if *noRestart {
		return nil
	}
	for _, s := range restartServices(st.Exe) {
		a.printf("%s\n", s)
	}
	return nil
}

// newVersion asks the installed kolo for its version.
func newVersion(exe string) string {
	out, err := exec.Command(exe, "version").Output()
	if err != nil {
		return "version unknown"
	}
	return strings.TrimSpace(string(out))
}

// restartServices restarts the runner and daemon services whose definition
// runs exe, and describes what it did.
func restartServices(exe string) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	var out []string
	runs := func(path string) bool {
		b, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(b), exe)
	}
	switch runtime.GOOS {
	case "darwin":
		domain := "gui/" + strconv.Itoa(os.Getuid())
		for _, label := range []string{daemon.LaunchdLabel + ".runner", daemon.LaunchdLabel} {
			plist := filepath.Join(home, "Library", "LaunchAgents", label+".plist")
			if !runs(plist) || exec.Command("launchctl", "print", domain+"/"+label).Run() != nil {
				continue
			}
			if b, err := exec.Command("launchctl", "kickstart", "-k", domain+"/"+label).CombinedOutput(); err != nil {
				out = append(out, fmt.Sprintf("Could not restart %s: %v %s", label, err, strings.TrimSpace(string(b))))
			} else {
				out = append(out, "Restarted "+label)
			}
		}
	case "linux":
		if _, err := exec.LookPath("systemctl"); err != nil {
			return nil
		}
		for _, unit := range []string{"kolo-runner.service", "kolo.service"} {
			if !runs(filepath.Join(home, ".config", "systemd", "user", unit)) ||
				exec.Command("systemctl", "--user", "is-active", "--quiet", unit).Run() != nil {
				continue
			}
			if b, err := exec.Command("systemctl", "--user", "restart", unit).CombinedOutput(); err != nil {
				out = append(out, fmt.Sprintf("Could not restart %s: %v %s", unit, err, strings.TrimSpace(string(b))))
			} else {
				out = append(out, "Restarted "+unit)
			}
		}
	}
	return out
}
