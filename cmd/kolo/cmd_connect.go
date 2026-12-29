package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

const helpConnect = `usage: kolo connect URL [--profile agora] [--name NAME]
                    [--workspace DIR | --no-workspace] [--no-service] [--no-open] [--yes]

connect links this computer to Agora in one step. It shows a code and opens
URL/connect in your browser; approve it there (you can create a starter agent
for each CLI found here). First it offers to install what is missing: OpenCode,
when there is no Claude Code, Codex or OpenCode, and on Linux bubblewrap, the
agents' sandbox, with the rule Ubuntu needs for it. It runs nothing you don't agree to. Then connect:

  - saves a runner key for the profile (default "agora"; in the Keychain on
    macOS) and makes it the default profile,
  - gives each agent a private folder to work in. If you have ~/Developer, it
    asks whether all of them may work there instead (--workspace DIR picks a
    folder for all, --no-workspace doesn't ask),
  - starts kolo runner now and at every login: a LaunchAgent on macOS, a
    systemd user service on Linux (--no-service skips this).

The install command runs it for you:

  curl -fsSL URL/install | sh

No key is needed beforehand, and none is shown or copied: it goes straight
from Agora to this computer's key store.
`

// Seams for tests.
var (
	openBrowser    = defaultOpenBrowser
	installService = installRunnerService
	detectRuntimes = func(ctx context.Context) []string { return detect.Names((&detect.Detector{}).Get(ctx)) }
	outerSandbox   = confine.OuterSandbox
	runInstaller   = func(a *app, name string, args ...string) error {
		cmd := exec.CommandContext(a.ctx, name, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = a.stdin, a.stdout, a.stderr
		return cmd.Run()
	}
	// keychainLocked reports whether the login Keychain can't be used, as over
	// SSH, where macOS keeps it locked although its owner is logged in.
	keychainLocked = func(ctx context.Context) bool {
		return exec.CommandContext(ctx, "/usr/bin/security", "show-keychain-info").Run() != nil
	}
	canAsk = func(a *app) bool {
		f, ok := a.stdin.(*os.File)
		return ok && isTerminal(f)
	}
	minConnectPoll    = time.Second
	connectHTTPClient = &http.Client{Timeout: 30 * time.Second}
)

// connectStart is the answer to POST /api/v1/connect.
type connectStart struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	VerifyURL  string `json:"verify_url"`
	Interval   int    `json:"interval"`
	ExpiresIn  int    `json:"expires_in"`
}

// connectResult is a poll's answer.
type connectResult struct {
	Status  string `json:"status"`
	Purpose string `json:"purpose"`
	Key     string `json:"key"`
	Label   string `json:"label"`
	Member  struct {
		Handle string `json:"handle"`
		Name   string `json:"name"`
	} `json:"member"`
	Agents []string `json:"agents"`
	// SetupURL is where a new person creates their setup agent next.
	SetupURL string `json:"setup_url"`
	Error    struct {
		Message string `json:"message"`
	} `json:"error"`
}

var runtimeDisplay = map[string]string{"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode"}

func cmdConnect(a *app, args []string) error {
	f := newFlags("connect")
	name := f.String("name", "", "runner name shown in Agora (default: this computer's name)")
	workspace := f.String("workspace", "", "the folder your agents work in (default: a private folder for each)")
	noWorkspace := f.Bool("no-workspace", false, "keep each agent in its own private folder")
	noService := f.Bool("no-service", false, "do not install or start the runner service")
	noOpen := f.Bool("no-open", false, "do not open the browser")
	yes := f.Bool("yes", false, "accept the defaults without asking")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("give the Agora URL, e.g. kolo connect https://agora.example.com")
	}
	base, err := config.NormalizeURL(pos[0])
	if err != nil {
		return err
	}
	profile := *f.profile
	if profile == "" {
		profile = a.profile
	}
	if profile == "" {
		profile = "agora"
	}
	if err := config.ValidProfile(profile); err != nil {
		return usagef("%v", err)
	}
	in := bufio.NewReader(a.stdin)
	askOr := func(q string, def bool) bool {
		if *yes {
			return def
		}
		choice := "[y/N]"
		if def {
			choice = "[Y/n]"
		}
		a.printf("%s %s ", q, choice)
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			a.printf("\n")
			return def // no terminal: take the default
		}
		l := strings.ToLower(strings.TrimSpace(line))
		return l == "" && def || l == "y" || l == "yes"
	}
	ask := func(q string) bool { return askOr(q, true) }

	host, _ := os.Hostname()
	if *name == "" {
		*name, _, _ = strings.Cut(host, ".")
	}
	a.printf("Connecting this computer (%s) to %s\n", orDefault(host, *name), base)
	// install offers to run a command that installs something agents need.
	// Without a terminal to ask on it only says what to run, unless --yes.
	install := func(q, show, name string, args ...string) bool {
		if !*yes && !canAsk(a) || !ask(q+"\n  "+show+"\nRun it now?") {
			a.printf("You can install it later with:  %s\n", show)
			return false
		}
		if err := runInstaller(a, name, args...); err != nil {
			a.errf("kolo: that didn't work: %v\n", err)
			a.printf("You can install it later with:  %s\n", show)
			return false
		}
		return true
	}
	if _, err := outerSandbox(a.ctx); err != nil {
		if cmd := sandboxInstall(); cmd == "" {
			a.printf("Agents can't run here yet: %v\n", err)
		} else if install("Agents run in a sandbox that keeps them out of your files. This computer needs bubblewrap for it, and permission for it to work. To set that up:", cmd, "sh", "-c", cmd) {
			if _, err := outerSandbox(a.ctx); err != nil {
				a.printf("Agents can't run here yet: %v\n", err)
			}
		} else {
			a.printf("Agents can't run here until then.\n")
		}
	}
	rts := detectRuntimes(a.ctx)
	if len(rts) == 0 {
		a.printf("No Claude Code, Codex or OpenCode found here yet.\n")
		if install("Agents need one of them. OpenCode has free models that need no account. To install it:", openCodeInstall, "sh", "-c", openCodeInstall) {
			rts = detectRuntimes(a.ctx)
		}
	}
	if len(rts) == 0 {
		a.printf("You can connect now, and run kolo runner reload once you have installed one.\n")
	} else {
		var names []string
		for _, rt := range rts {
			names = append(names, runtimeDisplay[rt])
		}
		a.printf("Found: %s\n", strings.Join(names, ", "))
	}

	// Before the approval, which makes a key that has to be saved here.
	st, err := a.openStore()
	if err != nil {
		return err
	}
	if st.Keys.Kind() == "keychain" && keychainLocked(a.ctx) {
		a.printf("This Mac's Keychain is locked, as it is over SSH. kolo keeps this computer's key in it.\n")
		if canAsk(a) {
			a.printf("Type your password for this Mac to unlock it. Only macOS sees it.\n")
			_ = runInstaller(a, "/usr/bin/security", "unlock-keychain")
		}
		if keychainLocked(a.ctx) {
			return errors.New("the Keychain is still locked. Run  security unlock-keychain  and then the install command again, or run the install command in Terminal on the Mac itself")
		}
	}

	res, err := deviceApproval(a, base, map[string]any{"name": *name, "hostname": host, "runtimes": rts}, !*noOpen,
		"Approve this computer at", "Connect this computer", "run the install command again")
	if err != nil {
		return err
	}
	a.printf("Approved by %s.\n", res.who())

	// Save the profile: URL, key, and where agents work.
	file, err := st.Load()
	if err != nil {
		return err
	}
	p := file.Profiles[profile]
	if p == nil {
		p = &config.Profile{}
	}
	p.URL = base
	home, _ := os.UserHomeDir()
	switch {
	case *noWorkspace:
		if p.Runner == nil {
			p.Runner = &config.Runner{} // chosen: don't ask the next time
		}
		p.Runner.Workspace = ""
	case *workspace != "":
		d, err := confine.CheckWorkspace(*workspace, home)
		if err != nil {
			return usagef("--workspace: %v", err)
		}
		if p.Runner == nil {
			p.Runner = &config.Runner{}
		}
		p.Runner.Workspace = d
	case p.Runner == nil: // with settings, an empty workspace was chosen
		dev := filepath.Join(home, "Developer")
		if fi, err := os.Stat(dev); err == nil && fi.IsDir() &&
			askOr("Each agent gets a private folder to work in. Let all of them read and change your projects in ~/Developer instead? What they change there, you may later run.", false) {
			if d, err := confine.CheckWorkspace(dev, home); err == nil {
				if p.Runner == nil {
					p.Runner = &config.Runner{}
				}
				p.Runner.Workspace = d
			}
		}
	}
	file.Profiles[profile] = p
	file.Default = profile
	if err := st.Keys.Set(profile, res.Key); err != nil {
		return err
	}
	if err := st.Save(file); err != nil {
		return err
	}
	a.printf("Saved profile %q (runner key %q in %s).\n", profile, res.Label, st.Keys.Kind())
	if p.Runner != nil && p.Runner.Workspace != "" {
		a.printf("Agents work in %s.\n", p.Runner.Workspace)
	} else {
		a.printf("Each agent works in a private folder of its own (--workspace DIR gives them another).\n")
	}

	if *noService {
		a.printf("Start the runner with:  kolo --profile %s runner\n", profile)
	} else if where, err := installService(a, profile); err != nil {
		a.errf("kolo: could not start the runner service: %v\n", err)
		a.printf("Start it by hand with:  kolo --profile %s runner\n", profile)
	} else {
		a.printf("The runner is running, and starts at every login (%s).\n", where)
	}

	if res.SetupURL != "" && len(res.Agents) == 0 {
		a.printf("\nConnected. Next, create your setup agent, which makes your other agents and teams:\n  %s\n", res.SetupURL)
		return nil
	}
	a.printf("\nConnected.")
	if len(res.Agents) > 0 {
		a.printf(" Your agents: @%s.", strings.Join(res.Agents, " @"))
	}
	a.printf(" Add them to a room from the web: %s/agents\n", base)
	return nil
}

// openCodeInstall is OpenCode's own installer.
const openCodeInstall = "curl -fsSL https://opencode.ai/install | bash"

// sandboxInstall is the command that gets the agents' sandbox working here,
// for a shell and with sudo where needed, or "" when there is no known way.
// It installs bubblewrap, and on Ubuntu 24.04, whose AppArmor stops it, turns
// on Ubuntu's own rule that lets bubblewrap, and nothing else, make sandboxes.
func sandboxInstall() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	_, err := exec.LookPath("bwrap")
	_, aptErr := exec.LookPath("apt-get")
	return sandboxCommand(err == nil, aptErr == nil && bwrapBlocked(), os.Getuid() == 0, func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	})
}

// bwrapBlocked reports whether AppArmor stops bubblewrap here: it restricts
// user namespaces, and no rule for bubblewrap is loaded from its folder.
func bwrapBlocked() bool {
	b, err := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	if err != nil || strings.TrimSpace(string(b)) != "1" {
		return false
	}
	_, err = os.Stat("/etc/apparmor.d/" + bwrapRule)
	return err != nil
}

const bwrapRule = "bwrap-userns-restrict"

func sandboxCommand(installed, blocked, root bool, has func(string) bool) string {
	sudo := "sudo "
	if root {
		sudo = ""
	}
	// A new computer is often busy with its automatic updates: wait for them.
	const apt = "apt-get -o DPkg::Lock::Timeout=600 install -y bubblewrap"
	if blocked {
		return sudo + apt + " apparmor-profiles" +
			" && " + sudo + "install -m 0644 /usr/share/apparmor/extra-profiles/" + bwrapRule + " /etc/apparmor.d/" +
			" && " + sudo + "apparmor_parser -r /etc/apparmor.d/" + bwrapRule
	}
	if installed {
		return ""
	}
	for _, c := range []string{apt, "dnf install -y bubblewrap", "pacman -S --noconfirm bubblewrap",
		"zypper --non-interactive install bubblewrap", "apk add bubblewrap"} {
		if name, _, _ := strings.Cut(c, " "); has(name) {
			return sudo + c
		}
	}
	return ""
}

// deviceApproval runs the browser sign-in (POST /api/v1/connect with req,
// then poll until the person approves or denies it in the browser) and
// returns the approved answer with its key, checked. button is what the
// page's approve button says; again is what to do when the code expires.
func deviceApproval(a *app, base string, req map[string]any, open bool, verifyLine, button, again string) (connectResult, error) {
	var start connectStart
	if st, err := connectPost(a.ctx, base+"/api/v1/connect", req, &start); err != nil {
		return connectResult{}, err
	} else if st != http.StatusCreated || start.DeviceCode == "" {
		return connectResult{}, fmt.Errorf("%s did not start a connect request (HTTP %d); is this an Agora server with one-command setup?", base, st)
	}
	a.printf("\nYour code:  %s\n", start.UserCode)
	a.printf("%s:\n  %s\n\n", verifyLine, start.VerifyURL)
	if open {
		if err := openBrowser(start.VerifyURL); err == nil {
			a.printf("(Opened your browser. Sign in if it asks, check the code, and click %s.)\n", button)
		}
	}
	a.printf("Waiting for approval… (Ctrl-C to cancel)\n")

	every := max(time.Duration(start.Interval)*time.Second, minConnectPoll)
	deadline := time.Now().Add(time.Duration(max(start.ExpiresIn, 60)) * time.Second)
	var res connectResult
	for {
		if time.Now().After(deadline) {
			return res, errors.New("the code expired before it was approved; " + again)
		}
		select {
		case <-a.ctx.Done():
			return res, a.ctx.Err()
		case <-time.After(every):
		}
		res = connectResult{}
		st, err := connectPost(a.ctx, base+"/api/v1/connect/poll", map[string]any{"device_code": start.DeviceCode}, &res)
		if err != nil {
			continue // the network blinked; keep waiting until the code expires
		}
		if st == http.StatusOK && res.Status == "approved" {
			break
		}
		switch res.Status {
		case "pending", "":
			if st == http.StatusTooManyRequests || st >= 500 || res.Status == "pending" {
				continue
			}
			return res, fmt.Errorf("unexpected answer from %s (HTTP %d)", base, st)
		case "denied":
			return res, errors.New("the request was cancelled in the browser; nothing was saved")
		default:
			return res, fmt.Errorf("%s", orDefault(res.Error.Message, "the request "+res.Status+"; "+again))
		}
	}
	if err := config.ValidKey(res.Key); err != nil {
		return res, fmt.Errorf("Agora sent a key kolo does not recognise: %v", err)
	}
	return res, nil
}

// who is the approving person, as "Name (@handle)".
func (r connectResult) who() string {
	if r.Member.Name == "" {
		return "@" + r.Member.Handle
	}
	return r.Member.Name + " (@" + r.Member.Handle + ")"
}

// connectPost posts JSON without any key and decodes the JSON answer,
// whatever its status.
func connectPost(ctx context.Context, url string, in, out any) (int, error) {
	b, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", client.UserAgent)
	resp, err := connectHTTPClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err := json.Unmarshal(body, out); err != nil && resp.StatusCode < 300 {
		return resp.StatusCode, fmt.Errorf("unexpected answer from %s (HTTP %d)", url, resp.StatusCode)
	}
	return resp.StatusCode, nil
}

func defaultOpenBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no display")
		}
		return exec.Command("xdg-open", u).Start()
	}
	return errors.New("unsupported")
}

// installRunnerService writes the LaunchAgent or systemd user unit for
// `kolo --profile P runner` and (re)starts it. It returns where it went.
func installRunnerService(a *app, profile string) (string, error) {
	sub := *a
	var buf bytes.Buffer
	sub.stdout = &buf
	sub.profile = profile
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	run := func(name string, args ...string) error {
		out, err := exec.Command(name, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s %s: %v %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	switch runtime.GOOS {
	case "darwin":
		if err := printRunnerService(&sub, true, nil); err != nil {
			return "", err
		}
		dir := filepath.Join(home, "Library", "LaunchAgents")
		path := filepath.Join(dir, "dev.kolonnade.kolo.runner.plist")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		domain := "gui/" + strconv.Itoa(os.Getuid())
		_ = exec.Command("launchctl", "bootout", domain, path).Run() // an older one, if loaded
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			return "", err
		}
		if err := run("launchctl", "bootstrap", domain, path); err != nil {
			return "", err
		}
		return "launchd, ~/Library/LaunchAgents/dev.kolonnade.kolo.runner.plist; log ~/Library/Logs/kolo-runner.log", nil
	case "linux":
		if _, err := exec.LookPath("systemctl"); err != nil {
			return "", errors.New("systemctl not found")
		}
		if err := printRunnerService(&sub, false, nil); err != nil {
			return "", err
		}
		dir := filepath.Join(home, ".config", "systemd", "user")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, "kolo-runner.service"), buf.Bytes(), 0o644); err != nil {
			return "", err
		}
		for _, args := range [][]string{{"--user", "daemon-reload"}, {"--user", "enable", "kolo-runner.service"}, {"--user", "restart", "kolo-runner.service"}} {
			if err := run("systemctl", args...); err != nil {
				return "", err
			}
		}
		_ = exec.Command("loginctl", "enable-linger", os.Getenv("USER")).Run() // keep it running while logged out, where allowed
		return "systemd user service kolo-runner; logs: journalctl --user -u kolo-runner -f", nil
	}
	return "", fmt.Errorf("no service support on %s", runtime.GOOS)
}
