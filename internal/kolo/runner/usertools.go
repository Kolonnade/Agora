package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
)

// Owner-defined tools (0150). The owner describes, in tools.json in kolo's
// config folder, what one of their own tools needs from the outer sandbox:
// home paths it reads or writes, folders of Unix sockets it connects to,
// network hosts, and environment variables. A defined tool is a capability
// like the built-in ones: it is given with kolo runner grant NAME (to named
// agents, or --all), never to chat runs, and the run's prompt carries the
// owner's note on using it. kolo ships no rule set for it; the owner's
// definition is the rule set. The config folder is closed to every run,
// so no agent can change a definition, and what kolo always hides (SSH
// and cloud keys, its own config, the Keychains) stays hidden whatever a
// definition says.

// UserTool is one owner-defined tool.
type UserTool struct {
	Name string `json:"name"`
	// About is one line for the owner; Note tells the agent how to use it.
	About string `json:"about,omitempty"`
	Note  string `json:"note,omitempty"`
	// Read and Write are paths (absolute, or ~/...) the tool reads, or
	// reads and writes. Paths outside the home folder are already readable.
	Read  []string `json:"read,omitempty"`
	Write []string `json:"write,omitempty"`
	// Sockets are folders (or socket files) of Unix sockets it connects to.
	Sockets []string `json:"sockets,omitempty"`
	// Hosts are network hosts added to the run's allow list.
	Hosts []string `json:"hosts,omitempty"`
	// Env are NAME=VALUE set for the run (~/ in VALUE is the home folder);
	// PassEnv are names copied from the runner's own environment.
	Env     []string `json:"env,omitempty"`
	PassEnv []string `json:"pass_env,omitempty"`
	// Probe is a command that shows the tool works (kolo runner tools check).
	Probe []string `json:"probe,omitempty"`
	// Gateway names one of kolo's gateways ("tart"): the tool's commands
	// are kolo's, carried out by the runner outside the sandbox under the
	// gateway's rules, and the tool opens nothing in the sandbox (0151).
	Gateway string `json:"gateway,omitempty"`
}

// UserTools is the tools file.
type UserTools struct {
	Tools []UserTool `json:"tools"`
}

// UserToolsPath is the tools file in kolo's config folder.
func UserToolsPath(configDir string) string { return filepath.Join(configDir, "tools.json") }

// LoadUserTools reads the tools file; a missing file defines no tools.
func LoadUserTools(path string) (*UserTools, error) {
	t := &UserTools{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return t, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, t); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// Save writes the tools file (0600).
func (t *UserTools) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	sort.Slice(t.Tools, func(i, j int) bool { return t.Tools[i].Name < t.Tools[j].Name })
	b, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Get is the tool of that name.
func (t *UserTools) Get(name string) (UserTool, bool) {
	for _, x := range t.Tools {
		if x.Name == name {
			return x, true
		}
	}
	return UserTool{}, false
}

// Put adds or replaces a tool after checking it.
func (t *UserTools) Put(x UserTool, home string) error {
	if err := x.Check(home); err != nil {
		return err
	}
	t.Remove(x.Name)
	t.Tools = append(t.Tools, x)
	return nil
}

// Remove deletes a tool; it reports whether there was one.
func (t *UserTools) Remove(name string) bool {
	n := len(t.Tools)
	t.Tools = slices.DeleteFunc(t.Tools, func(x UserTool) bool { return x.Name == name })
	return len(t.Tools) != n
}

var (
	toolNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	envNameRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	hostRe     = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*(:[0-9]{1,5})?$`)
)

// reservedEnv are variables a tool may not set or pass: the run's own
// wiring and its identity.
func reservedEnv(n string) bool {
	u := strings.ToUpper(n)
	switch u {
	case "PATH", "HOME", "TMPDIR", "USER", "LOGNAME", "SHELL", "HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY":
		return true
	}
	return strings.HasPrefix(u, "AGORA_") || strings.HasPrefix(u, "KOLO_") || strings.HasPrefix(u, "ANTHROPIC_") ||
		strings.HasPrefix(u, "OPENAI_") || strings.HasPrefix(u, "CLAUDE_") || strings.HasPrefix(u, "CODEX_")
}

// sensitiveHome are home-relative paths no tool may open, nor any folder
// holding them: kolo's always-hidden list and the runner's own folder.
func sensitiveHome() []string {
	return append(AlwaysDeny(), ".local/share/agora-runner", "Library/Cookies", "Library/Mail", "Library/Messages")
}

// toolPath checks one path of a tool and returns it absolute and clean.
func toolPath(p, home string) (string, error) {
	abs := filepath.Clean(confine.ExpandHome(strings.TrimSpace(p), home))
	if !filepath.IsAbs(abs) {
		return "", fmt.Errorf("%q: give an absolute path or ~/...", p)
	}
	if abs == "/" || abs == home || within(home, abs) {
		return "", fmt.Errorf("%q would open the whole home folder: name the tool's own folders", p)
	}
	for _, s := range sensitiveHome() {
		sp := filepath.Join(home, s)
		if within(abs, sp) || within(sp, abs) {
			return "", fmt.Errorf("%q overlaps %s, which agents never get", p, "~/"+s)
		}
	}
	return abs, nil
}

// Check validates a tool definition.
func (x *UserTool) Check(home string) error {
	if !toolNameRe.MatchString(x.Name) {
		return fmt.Errorf("tool name %q: lower-case letters, digits and -, starting with a letter", x.Name)
	}
	opens := len(x.Read) + len(x.Write) + len(x.Sockets) + len(x.Hosts) + len(x.Env) + len(x.PassEnv)
	if x.Gateway != "" {
		if _, ok := gateways[x.Gateway]; !ok {
			return fmt.Errorf("%s: no kolo gateway %q (have %s)", x.Name, x.Gateway, strings.Join(GatewayNames(), ", "))
		}
		if opens > 0 {
			return fmt.Errorf("%s: a gateway tool opens nothing in the sandbox; its gateway does the work outside it", x.Name)
		}
		return nil
	}
	if opens == 0 {
		return fmt.Errorf("%s opens nothing: give at least one --read, --write, --socket, --host, --env or --pass-env", x.Name)
	}
	for _, ps := range []*[]string{&x.Read, &x.Write, &x.Sockets} {
		for i, p := range *ps {
			abs, err := toolPath(p, home)
			if err != nil {
				return fmt.Errorf("%s: %v", x.Name, err)
			}
			(*ps)[i] = abs
		}
	}
	for i, h := range x.Hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if !hostRe.MatchString(h) {
			return fmt.Errorf("%s: host %q: a host name such as registry.example.com or *.example.com (no scheme, no path)", x.Name, x.Hosts[i])
		}
		x.Hosts[i] = h
	}
	for _, kv := range x.Env {
		n, _, ok := strings.Cut(kv, "=")
		if !ok || !envNameRe.MatchString(n) {
			return fmt.Errorf("%s: env %q: NAME=VALUE", x.Name, kv)
		}
		if reservedEnv(n) {
			return fmt.Errorf("%s: env %s is the run's own; a tool can't set it", x.Name, n)
		}
	}
	for _, n := range x.PassEnv {
		if !envNameRe.MatchString(n) || reservedEnv(n) {
			return fmt.Errorf("%s: pass_env %q: a variable name, not one of the run's own", x.Name, n)
		}
	}
	return nil
}

// capability is the tool as the runner applies it: paths are absolute.
func (x UserTool) capability() capability {
	gw := gateways[x.Gateway]
	about := firstOf(x.About, gw.About, "defined by the owner in tools.json")
	note := firstOf(x.Note, gw.Note, fmt.Sprintf("`%s`, set up by your owner for this sandbox.", x.Name))
	return capability{About: about, Note: x.Name + ": " + note, RO: x.Read, RW: x.Write, Sockets: x.Sockets,
		Hosts: x.Hosts, Env: x.Env, PassEnv: x.PassEnv, Probe: x.Probe, Gateway: x.Gateway}
}

// capabilityDefs are the built-in capabilities and the owner's tools. A
// tools file that can't be read is logged and defines nothing.
func (r *Runner) capabilityDefs() map[string]capability {
	defs := map[string]capability{}
	if r.ToolsPath == "" {
		return defs
	}
	t, err := LoadUserTools(r.ToolsPath)
	if err != nil {
		r.logf("tools: %v", err)
		return defs
	}
	for _, x := range t.Tools {
		if err := x.Check(r.Home); err != nil {
			r.logf("tools: %v (skipped)", err)
			continue
		}
		defs[x.Name] = x.capability()
	}
	return defs
}

// capabilityEnv are the variables the run's capabilities set.
func (r *Runner) capabilityEnv(run *Run) []string {
	defs := r.capabilityDefs()
	var env []string
	for _, n := range r.capabilitiesFor(run) {
		c := defs[n]
		for _, kv := range c.Env {
			k, v, _ := strings.Cut(kv, "=")
			env = append(env, k+"="+expandHomeIn(v, r.Home))
		}
		for _, k := range c.PassEnv {
			if v := envValue(r.environ(), k); v != "" {
				env = append(env, k+"="+v)
			}
		}
	}
	return env
}

// expandHomeIn expands ~/ at the start of a value and after : or =.
func expandHomeIn(v, home string) string {
	if v == "~" || strings.HasPrefix(v, "~/") {
		v = home + v[1:]
	}
	v = strings.ReplaceAll(v, ":~/", ":"+home+"/")
	return strings.ReplaceAll(v, "=~/", "="+home+"/")
}

// capabilityHosts are the hosts the run's capabilities add.
func (r *Runner) capabilityHosts(run *Run) []string {
	defs := r.capabilityDefs()
	var out []string
	for _, n := range r.capabilitiesFor(run) {
		out = append(out, defs[n].Hosts...)
	}
	return out
}

// ToolCheck is the result of CheckTool.
type ToolCheck struct {
	Tool    string `json:"tool"`
	Sandbox string `json:"sandbox"`
	Command string `json:"command"`
	Passed  bool   `json:"passed"`
	Output  string `json:"output"`
	// Problem says why a gateway's commands would not be kolo's in a run
	// (0188); "" when they are.
	Problem string `json:"problem,omitempty"`
}

// CheckTool runs a tool's probe (or argv, when given) once in the outer
// sandbox as a run with the tool granted gets it: the home folder closed
// but for the tool's paths, its sockets, its hosts through the proxy and
// its environment. Nothing else a run gets (workspace, CLI state) is
// opened, so what works here works for the tool alone.
func (r *Runner) CheckTool(ctx context.Context, name string, argv []string) (*ToolCheck, error) {
	c, ok := r.capabilityDefs()[name]
	if !ok {
		return nil, fmt.Errorf("no tool %q: kolo runner tools list", name)
	}
	if len(argv) == 0 {
		argv = c.Probe
	}
	if len(argv) == 0 {
		return nil, fmt.Errorf("%s has no probe: give a command, e.g. kolo runner tools check %s -- %s --version", name, name, name)
	}
	argv = slices.Clone(argv)
	for i := range argv {
		argv[i] = confine.ExpandHome(argv[i], r.Home)
	}
	outer := r.Outer
	if c.Gateway != "" {
		// The gateway's commands run outside the sandbox, as the runner.
		outer = ""
	}
	res := &ToolCheck{Tool: name, Sandbox: outer, Command: strings.Join(argv, " ")}
	tmp, err := os.MkdirTemp("", "kolo-tool-check-")
	if err != nil {
		return nil, err
	}
	defer removeTree(tmp)
	path := envValue(r.environ(), "PATH")
	bin, err := exec.LookPath(argv[0])
	if err != nil && !strings.Contains(argv[0], "/") {
		return nil, fmt.Errorf("%s is not on the runner's PATH (%s)", argv[0], path)
	}
	if bin == "" {
		bin = argv[0]
	}
	env := []string{"PATH=" + path, "HOME=" + r.Home, "TMPDIR=" + tmp, "LANG=" + orStr(envValue(r.environ(), "LANG"), "C.UTF-8")}
	for _, kv := range c.Env {
		k, v, _ := strings.Cut(kv, "=")
		env = append(env, k+"="+expandHomeIn(v, r.Home))
	}
	for _, k := range c.PassEnv {
		if v := envValue(r.environ(), k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	inv := &confine.Command{Bin: bin, Args: argv[1:], Dir: tmp}
	cleanup := func() {}
	if outer != "" {
		tro, _ := confine.Toolchains(r.Home)
		j := NewJail(confine.Jail{Home: r.Home, RO: tro, RW: []string{tmp}, SessionSockets: confine.SessionSocketPaths(r.environ())})
		applyCapability(j, c, r.Home)
		if outer == "seatbelt" {
			p := &confine.Proxy{Allow: c.Hosts, Logf: r.logf}
			if err := p.Start(); err != nil {
				return nil, err
			}
			cleanup = p.Close
			j.ProxyPort = p.Port()
			u := p.URL()
			env = append(env, "HTTPS_PROXY="+u, "HTTP_PROXY="+u, "https_proxy="+u, "http_proxy="+u, "NO_PROXY=localhost,127.0.0.1,::1")
		}
		own, done, err := j.Own(outer, filepath.Join(tmp, ".caches"), "")
		if err != nil {
			cleanup()
			return nil, err
		}
		env = append(own, env...)
		stop := cleanup
		cleanup = func() { stop(); done() }
		w, err := j.Wrap(outer, inv)
		if err != nil {
			cleanup()
			return nil, err
		}
		inv = w
	}
	defer cleanup()
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, inv.Bin, inv.Args...)
	cmd.Dir, cmd.Env = tmp, env
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	out := &tail{n: maxJobOutput}
	cmd.Stdout, cmd.Stderr = out, out
	err = cmd.Run()
	res.Output = redactText(string(out.b))
	res.Passed = err == nil
	if cctx.Err() != nil && ctx.Err() == nil {
		res.Output += "\n(timed out after 2m)"
	}
	if c.Gateway == "tart" {
		// The commands must also be kolo's where a run's CLI looks them up
		// (0188).
		o, problem, err := r.checkGatewayShells(ctx, tmp)
		if err != nil {
			return nil, err
		}
		res.Output = strings.TrimRight(res.Output, "\n") + "\n\n" + o
		if problem != "" {
			res.Passed, res.Problem = false, problem
		}
	}
	return res, nil
}

func firstOf(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}
