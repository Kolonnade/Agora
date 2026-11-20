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
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

const helpConnect = `usage: kolo connect URL [--profile agora] [--name NAME]
                    [--workspace DIR | --no-workspace] [--no-service] [--no-open] [--yes]

connect links this computer to Agora in one step. It shows a code and opens
URL/connect in your browser; approve it there (you can create a starter agent
for each CLI found here). Then connect:

  - saves a runner key for the profile (default "agora"; in the Keychain on
    macOS) and makes it the default profile,
  - lets your agents work in ~/Developer if you have one (it asks first;
    --workspace DIR picks another folder, --no-workspace keeps each agent in
    a private folder),
  - starts kolo runner now and at every login: a LaunchAgent on macOS, a
    systemd user service on Linux (--no-service skips this).

The install command runs it for you:

  curl -fsSL URL/install | sh

No key is needed beforehand, and none is shown or copied: it goes straight
from Agora to this computer's key store.
`

// Seams for tests.
var (
	openBrowser       = defaultOpenBrowser
	installService    = installRunnerService
	detectRuntimes    = func(ctx context.Context) []string { return runner.Names((&runner.Detector{}).Get(ctx)) }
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
	Status string `json:"status"`
	Key    string `json:"key"`
	Label  string `json:"label"`
	Member struct {
		Handle string `json:"handle"`
		Name   string `json:"name"`
	} `json:"member"`
	Agents []string `json:"agents"`
	Error  struct {
		Message string `json:"message"`
	} `json:"error"`
}

var runtimeDisplay = map[string]string{"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode"}

func cmdConnect(a *app, args []string) error {
	f := newFlags("connect")
	name := f.String("name", "", "runner name shown in Agora (default: this computer's name)")
	workspace := f.String("workspace", "", "the folder your agents work in (default: ~/Developer, if you have one)")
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
	ask := func(q string) bool {
		if *yes {
			return true
		}
		fmt.Fprintf(a.stdout, "%s [Y/n] ", q)
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			a.printf("\n")
			return true // no terminal: take the default
		}
		l := strings.ToLower(strings.TrimSpace(line))
		return l == "" || l == "y" || l == "yes"
	}

	host, _ := os.Hostname()
	if *name == "" {
		*name, _, _ = strings.Cut(host, ".")
	}
	a.printf("Connecting this computer (%s) to %s\n", orDefault(host, *name), base)
	rts := detectRuntimes(a.ctx)
	if len(rts) == 0 {
		a.printf("No Claude Code, Codex or OpenCode found here yet. You can connect now and add agents once one is installed and signed in.\n")
	} else {
		var names []string
		for _, rt := range rts {
			names = append(names, runtimeDisplay[rt])
		}
		a.printf("Found: %s\n", strings.Join(names, ", "))
	}

	var start connectStart
	if st, err := connectPost(a.ctx, base+"/api/v1/connect", map[string]any{"name": *name, "hostname": host, "runtimes": rts}, &start); err != nil {
		return err
	} else if st != http.StatusCreated || start.DeviceCode == "" {
		return fmt.Errorf("%s did not start a connect request (HTTP %d); is this an Agora server with one-command setup?", base, st)
	}
	a.printf("\nYour code:  %s\n", start.UserCode)
	a.printf("Approve this computer at:\n  %s\n\n", start.VerifyURL)
	if !*noOpen {
		if err := openBrowser(start.VerifyURL); err == nil {
			a.printf("(Opened your browser. Sign in if it asks, check the code, and click Connect this computer.)\n")
		}
	}
	a.printf("Waiting for approval… (Ctrl-C to cancel)\n")

	every := max(time.Duration(start.Interval)*time.Second, minConnectPoll)
	deadline := time.Now().Add(time.Duration(max(start.ExpiresIn, 60)) * time.Second)
	var res connectResult
	for {
		if time.Now().After(deadline) {
			return errors.New("the code expired before it was approved; run the install command again")
		}
		select {
		case <-a.ctx.Done():
			return a.ctx.Err()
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
			return fmt.Errorf("unexpected answer from %s (HTTP %d)", base, st)
		case "denied":
			return errors.New("the request was cancelled in the browser; nothing was saved")
		default:
			return fmt.Errorf("%s", orDefault(res.Error.Message, "the request "+res.Status+"; run the install command again"))
		}
	}
	if err := config.ValidKey(res.Key); err != nil {
		return fmt.Errorf("Agora sent a key kolo does not recognise: %v", err)
	}
	who := res.Member.Name
	if who == "" {
		who = "@" + res.Member.Handle
	} else {
		who += " (@" + res.Member.Handle + ")"
	}
	a.printf("Approved by %s.\n", who)

	// Save the profile: URL, key, and where agents work.
	st, err := a.openStore()
	if err != nil {
		return err
	}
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
		if p.Runner != nil {
			p.Runner.Workspace = ""
		}
	case *workspace != "":
		d, err := runner.CheckWorkspace(*workspace, home)
		if err != nil {
			return usagef("--workspace: %v", err)
		}
		if p.Runner == nil {
			p.Runner = &config.Runner{}
		}
		p.Runner.Workspace = d
	case p.Runner == nil || p.Runner.Workspace == "":
		dev := filepath.Join(home, "Developer")
		if fi, err := os.Stat(dev); err == nil && fi.IsDir() &&
			ask("Let your agents work on the projects in ~/Developer? (Secrets there stay off limits.)") {
			if d, err := runner.CheckWorkspace(dev, home); err == nil {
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
	}

	if *noService {
		a.printf("Start the runner with:  kolo --profile %s runner\n", profile)
	} else if where, err := installService(a, profile); err != nil {
		fmt.Fprintf(a.stderr, "kolo: could not start the runner service: %v\n", err)
		a.printf("Start it by hand with:  kolo --profile %s runner\n", profile)
	} else {
		a.printf("The runner is running, and starts at every login (%s).\n", where)
	}

	a.printf("\nConnected.")
	if len(res.Agents) > 0 {
		a.printf(" Your agents: @%s.", strings.Join(res.Agents, " @"))
	}
	a.printf(" Add them to a room from the web: %s/agents\n", base)
	return nil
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
