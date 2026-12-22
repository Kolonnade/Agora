package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/daemon"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Klimax/update"
)

const helpUpdate = `usage: kolo update [--profile name] [--check [--json]] [--restart | --no-restart]

Replace this kolo with the build the profile's Agora server serves at
<server>/downloads/kolo-<os>-<arch>. The download is checked against the
server's SHA256SUMS before it is put in place; a failed update leaves the
old kolo where it was.

kolo is out of date when its SHA-256 differs from the server's, so kolo
matches the server it talks to, whichever is newer.

After an update, each kolo runner running this executable is reloaded
(kolo runner reload): a new worker on the new kolo takes new runs, and the
runs in progress finish on the old one, so nothing is interrupted. The kolo
daemon service (launchd or systemd) that runs this executable is
restarted, and so is a runner service from a kolo too old to reload.

  --check        only report whether an update is available (exit 0 either way)
  --json         with --check: {current, version, server, executable,
                 sha256, server_sha256, download, stale_skills}
  --restart      restart the runner service instead of reloading it, which
                 stops any run in progress (and replaces the runner's parent
                 process too)
  --no-restart   neither reload nor restart anything

kolo never updates itself on its own: the runner logs a note when the server
has a different build. update also says when a copy of the Agora skill that
kolo skill install put on this computer differs from the server's (kolo
skill update refreshes it).
`

// updateSource is where an Agora server serves kolo's builds:
// <base>/downloads/kolo-<os>-<arch>, with their sums in
// <base>/downloads/SHA256SUMS.
func updateSource(hc *http.Client, base string) *update.Source {
	return &update.Source{
		Name:      "kolo",
		URL:       strings.TrimSuffix(base, "/") + "/downloads/{asset}",
		Command:   "kolo update",
		Client:    hc,
		AllowHTTP: config.AllowHTTP(),
	}
}

func cmdUpdate(a *app, args []string) error {
	f := newFlags("update")
	check := f.Bool("check", false, "only report whether an update is available")
	noRestart := f.Bool("no-restart", false, "do not reload or restart the runner and daemon")
	restart := f.Bool("restart", false, "restart the runner service instead of reloading it")
	asJSON := f.Bool("json", false, "with --check: print JSON")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if *restart && *noRestart {
		return usagef("--restart and --no-restart contradict each other")
	}
	if *asJSON && !*check {
		return usagef("--json goes with --check")
	}
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	src := updateSource(c.HTTP, res.URL)
	st, err := update.Check(a.ctx, src)
	if err != nil {
		return err
	}
	stale := staleSkills(a.ctx, res.URL)
	if *asJSON {
		dirs := []string{}
		for _, s := range stale {
			dirs = append(dirs, s.Dir)
		}
		b, _ := json.Marshal(map[string]any{"current": st.Current(), "version": versionString(), "server": res.URL,
			"executable": st.Exe, "sha256": st.Have, "server_sha256": st.Want, "download": st.URL, "stale_skills": dirs})
		return a.printJSON(b)
	}
	skillNote := func() {
		for _, s := range stale {
			a.printf("The Agora skill in %s is out of date: kolo skill update\n", s.Dir)
		}
	}
	if st.Current() {
		a.printf("kolo %s is the build %s serves; nothing to do.\n", versionString(), res.URL)
		skillNote()
		return nil
	}
	if *check {
		a.printf("An update is available from %s (sha256 %s).\nRun: kolo update\n", res.URL, st.Want[:12])
		skillNote()
		return nil
	}
	defer skillNote()
	a.printf("Downloading %s ...\n", st.URL)
	if err := update.Apply(a.ctx, src, st); err != nil {
		return err
	}
	a.printf("Installed %s (%s)\n", st.Exe, newVersion(st.Exe))
	if *noRestart {
		return nil
	}
	for _, s := range afterUpdate(st.Exe, *restart, liveServices) {
		a.printf("%s\n", s)
	}
	return nil
}

// services is what kolo update does to the runner and daemon after
// installing; a variable so tests can fake it.
type services struct {
	// parents lists the running runner parents (kolo runner reload).
	parents func() ([]runner.ParentStatus, error)
	// signal sends a signal to a process.
	signal func(pid int, sig os.Signal) error
	// restart restarts the daemon service running exe, and the runner
	// service too when runnerToo, and describes what it did.
	restart func(exe string, runnerToo bool) []string
}

var liveServices = services{
	parents: func() ([]runner.ParentStatus, error) { return runnerParents() },
	signal:  func(pid int, sig os.Signal) error { return signalPid(pid, sig) },
	restart: restartServices,
}

// afterUpdate reloads every runner that runs exe, unless restart, and
// restarts the daemon service, and the runner service when no runner was
// reloaded (restart, or a runner from a kolo that cannot reload).
func afterUpdate(exe string, restart bool, s services) []string {
	var out []string
	reloaded := false
	if !restart {
		ps, err := s.parents()
		if err != nil {
			out = append(out, fmt.Sprintf("Could not look for running runners: %v", err))
		}
		for _, p := range ps {
			if p.Exe != exe {
				continue
			}
			if err := s.signal(p.Pid, syscall.SIGHUP); err != nil {
				out = append(out, fmt.Sprintf("Could not reload kolo runner %d: %v", p.Pid, err))
				continue
			}
			reloaded = true
			out = append(out, fmt.Sprintf("Reloading kolo runner %s(pid %d): a new worker on the new kolo takes new runs; runs in progress finish on the old one (kolo runner status)", nameOf(p), p.Pid))
		}
	}
	return append(out, s.restart(exe, !reloaded)...)
}

// newVersion asks the installed kolo for its version.
func newVersion(exe string) string {
	out, err := exec.Command(exe, "version").Output()
	if err != nil {
		return "version unknown"
	}
	return strings.TrimSpace(string(out))
}

// restartServices restarts the daemon service, and the runner service when
// runnerToo, whose definition runs exe, and describes what it did.
func restartServices(exe string, runnerToo bool) []string {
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
		labels := []string{daemon.LaunchdLabel}
		if runnerToo {
			labels = []string{daemon.LaunchdLabel + ".runner", daemon.LaunchdLabel}
		}
		for _, label := range labels {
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
		units := []string{"kolo.service"}
		if runnerToo {
			units = []string{"kolo-runner.service", "kolo.service"}
		}
		for _, unit := range units {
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
