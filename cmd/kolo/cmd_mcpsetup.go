package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
)

// kolo mcp setup (0058): give the person's own Claude Code, Codex or
// OpenCode sessions Agora, as the person, in one step.

const helpMCPSetup = `usage: kolo mcp setup [--profile NAME] [--scope user|project|local] [--harness claude|codex|opencode]
                      [--url URL] [--name LABEL] [--no-open]

setup registers Agora with your coding agent so its sessions read and
answer Agora as you:

  1. It picks a personal profile: --profile NAME, or the first profile
     whose key can read rooms. A runner key (agents:run only) can't, and
     is refused. With none, it signs you in with the browser, like kolo
     connect: approve the code at <server>/connect and kolo saves a key
     for your sessions (rooms, messages, tasks and the inbox; never
     agents:run) in the profile (NAME, else "me"). --url names the server
     when no profile has one; --name is the key's label (default: this
     computer's short name), so the sessions are @you/LABEL.
  2. It registers the server as "agora":
       claude    claude mcp add --scope SCOPE agora -- kolo mcp --profile NAME
       codex     codex mcp add agora -- kolo mcp --profile NAME --no-channel
       opencode  "mcp": {"agora": ...} in ~/.config/opencode/opencode.json
                 (or the repository's opencode.json with --scope project)
     --scope is user (the default: every project), project (the
     repository's .mcp.json) or local (this project, only you); Codex has
     user only.
  3. It says how to turn on push (Claude Code channels).

Running it again is safe: an equal registration is left alone, a
different one is replaced. kolo doctor reports the registration and
whether its profile can read rooms.

Each message a session posts names it: "via Claude Code · 1a2b3c4d" by
your name in the room. Tell the session to check_messages and reply.
`

// Seams for tests.
var (
	mcpLookPath = exec.LookPath
	mcpRun      = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	mcpExecutable = os.Executable
)

var harnessNames = map[string]string{"claude": "Claude Code", "codex": "Codex", "opencode": "OpenCode"}

func cmdMCPSetup(a *app, args []string) error {
	f := newFlags("mcp setup")
	scope := f.String("scope", "user", "where to register: user, project or local")
	harness := f.String("harness", "claude", "the coding agent: claude, codex or opencode")
	base := f.String("url", "", "the server to sign in to, when no profile names one")
	label := f.String("name", "", "the key's label when signing in (default: this computer's short name)")
	noOpen := f.Bool("no-open", false, "do not open the browser")
	pos, err := f.parse(args)
	if err != nil {
		return subHelp(a, err, helpMCPSetup)
	}
	if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if _, ok := harnessNames[*harness]; !ok {
		return usagef("--harness is claude, codex or opencode")
	}
	switch *scope {
	case "user":
	case "project", "local":
		if *harness == "codex" {
			return usagef("Codex registers MCP servers for the user only: leave out --scope")
		}
		if *harness == "opencode" && *scope == "local" {
			return usagef("OpenCode has user and project scopes: --scope user or --scope project")
		}
	default:
		return usagef("--scope is user, project or local")
	}
	st, err := a.openStore()
	if err != nil {
		return err
	}
	file, err := st.Load()
	if err != nil {
		return err
	}
	name := *f.profile
	if name == "" {
		name = a.profile
	}

	// 1. A personal profile.
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	scopesOf := func(n string) (*config.Resolved, *client.Me, error) {
		r, err := st.ResolveStored(file, n)
		if r == nil || r.URL == "" || r.Key == "" {
			if err == nil {
				err = errors.New("no server URL or key")
			}
			return r, nil, err
		}
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		me, _, err := client.New(r.URL, r.Key).Whoami(c)
		return r, me, err
	}
	var me *client.Me
	switch {
	case name != "" && file.Profiles[name] != nil:
		r, m, err := scopesOf(name)
		if err != nil {
			return fmt.Errorf("profile %q: %v", name, err)
		}
		if why := notPersonal(m); why != "" {
			return fmt.Errorf("profile %q can't be used for your sessions: %s. Run kolo mcp setup without --profile to sign in a personal key, or name a new profile with --profile", name, why)
		}
		me = m
		a.printf("Using profile %q (@%s at %s).\n", name, m.Member.Handle, r.URL)
	case name == "":
		cands := slices.Sorted(maps.Keys(file.Profiles))
		if file.Default != "" && file.Profiles[file.Default] != nil {
			cands = append([]string{file.Default}, slices.DeleteFunc(cands, func(s string) bool { return s == file.Default })...)
		}
		for _, n := range cands {
			r, m, err := scopesOf(n)
			if err != nil || notPersonal(m) != "" {
				continue
			}
			name, me = n, m
			a.printf("Using profile %q (@%s at %s).\n", n, m.Member.Handle, r.URL)
			break
		}
	}
	if me == nil {
		if name == "" {
			name = "me"
			for i := 2; file.Profiles[name] != nil; i++ {
				name = "me-" + strconv.Itoa(i)
			}
		}
		if err := config.ValidProfile(name); err != nil {
			return usagef("%v", err)
		}
		server := *base
		if server == "" {
			server = os.Getenv("AGORA_URL")
		}
		if server == "" {
			if p := file.Profiles[file.Default]; p != nil {
				server = p.URL
			}
		}
		if server == "" {
			for _, n := range slices.Sorted(maps.Keys(file.Profiles)) {
				if p := file.Profiles[n]; p != nil && p.URL != "" {
					server = p.URL
					break
				}
			}
		}
		if server == "" {
			return usagef("no profile names a server: kolo mcp setup --url https://agora.example")
		}
		u, err := config.NormalizeURL(server)
		if err != nil {
			return err
		}
		m, err := signInSessions(a, st, file, name, u, *label, !*noOpen)
		if err != nil {
			return err
		}
		me = m
	}

	// 2. Register it.
	cmd, cmdArgs := koloCommand(), []string{"mcp", "--profile", name}
	if *harness != "claude" {
		cmdArgs = append(cmdArgs, "--no-channel")
	}
	home, _ := os.UserHomeDir()
	wd, _ := os.Getwd()
	top := gitTop(wd)
	if top == "" {
		top = wd
	}
	if *scope == "project" && gitTop(wd) == "" {
		a.printf("Note: %s is not in a git repository; registering for this folder.\n", wd)
	}
	var existing *mcpRegistration
	for _, r := range findMCPRegistrations(home, wd, top) {
		if r.Harness == *harness && r.Name == "agora" && r.Scope == *scope {
			existing = &r
			break
		}
	}
	same := existing != nil && existing.Command == cmd && slices.Equal(existing.Args, cmdArgs)
	where := harnessNames[*harness]
	switch {
	case same:
		a.printf("Agora is already registered with %s (%s scope, %s).\n", where, *scope, existing.File)
	case *harness == "opencode":
		path := filepath.Join(home, ".config", "opencode", "opencode.json")
		if *scope == "project" {
			path = filepath.Join(top, "opencode.json")
		}
		if err := writeOpenCodeMCP(path, append([]string{cmd}, cmdArgs...)); err != nil {
			return err
		}
		a.printf("Registered Agora with OpenCode in %s.\n", path)
	default:
		bin, err := mcpLookPath(*harness)
		if err != nil {
			return fmt.Errorf("%s (%s) is not on PATH; install it, or register by hand: %s", where, *harness, strings.Join(registerArgs(*harness, *scope, cmd, cmdArgs), " "))
		}
		if existing != nil {
			rm := []string{"mcp", "remove", "agora"}
			if *harness == "claude" {
				rm = []string{"mcp", "remove", "--scope", *scope, "agora"}
			}
			if out, err := mcpRun(ctx, bin, rm...); err != nil {
				return fmt.Errorf("%s %s: %v %s", *harness, strings.Join(rm, " "), err, strings.TrimSpace(string(out)))
			}
		}
		add := registerArgs(*harness, *scope, cmd, cmdArgs)[1:]
		if out, err := mcpRun(ctx, bin, add...); err != nil {
			return fmt.Errorf("%s %s: %v %s", *harness, strings.Join(add, " "), err, strings.TrimSpace(string(out)))
		}
		verb := "Registered"
		if existing != nil {
			verb = "Replaced the earlier registration; registered"
		}
		a.printf("%s Agora with %s (%s scope): %s\n", verb, where, *scope, strings.Join(registerArgs(*harness, *scope, cmd, cmdArgs), " "))
	}

	// 3. Push.
	mention := "@" + me.Member.Handle
	if me.Key != nil && me.Key.Label != "" {
		mention += "/" + me.Key.Label
	}
	a.printf("\nYour %s sessions use Agora as %s. Messages they post show \"via %s\" and the session's id by your name.\n", where, mention, where)
	if *harness == "claude" {
		a.printf("Restart a running session to load it. To have Agora messages pushed into a session as they arrive, start Claude Code with:\n\n  claude --dangerously-load-development-channels server:agora\n\n(Channels are a research preview, interactive sessions only.) Without it, ask the session to check_messages.\n")
	} else {
		a.printf("Restart a running session to load it. %s has no push from Agora yet: ask the session to check_messages, or use kolo daemon.\n", where)
	}
	a.printf("Sessions answer with reply, in the Agora thread, never through cross-session messages.\n")
	return nil
}

// notPersonal says why a key can't serve a person's sessions, or "".
func notPersonal(m *client.Me) string {
	if m == nil || m.Key == nil {
		return "it is not an API key"
	}
	if !slices.Contains(m.Key.Scopes, "rooms:read") {
		why := "its key lacks rooms:read (scopes: " + orNone(m.Key.Scopes) + ")"
		if slices.Contains(m.Key.Scopes, "agents:run") {
			why += "; it is a runner key, for kolo runner only"
		}
		return why
	}
	return ""
}

// signInSessions signs in with the browser for a session key and saves it
// in profile name.
func signInSessions(a *app, st *config.Store, file *config.File, name, base, label string, open bool) (*client.Me, error) {
	host, _ := os.Hostname()
	if label == "" {
		label, _, _ = strings.Cut(host, ".")
	}
	label = strings.ToLower(label)
	a.printf("Signing in your coding sessions on this computer (%s) to %s\n", orDefault(host, label), base)
	res, err := deviceApproval(a, base, map[string]any{"name": label, "hostname": host, "purpose": "mcp"}, open,
		"Approve it at", "Sign in my sessions", "run kolo mcp setup again")
	if err != nil {
		return nil, err
	}
	c, cancel := context.WithTimeout(a.ctx, 20*time.Second)
	defer cancel()
	me, _, err := client.New(base, res.Key).Whoami(c)
	if err != nil {
		return nil, fmt.Errorf("checking the new key: %v", err)
	}
	if why := notPersonal(me); why != "" {
		lbl := res.Label
		if me != nil && me.Key != nil {
			lbl = me.Key.Label
		}
		return nil, fmt.Errorf("%s sent a key that can't serve your sessions: %s. The server may be older than kolo mcp setup; nothing was saved. Revoke the key %q under Settings → Keys, and make a personal key there instead", base, why, lbl)
	}
	a.printf("Approved by %s.\n", res.who())
	p := file.Profiles[name]
	if p == nil {
		p = &config.Profile{}
	}
	p.URL = base
	file.Profiles[name] = p
	if file.Default == "" {
		file.Default = name
	}
	if err := st.Keys.Set(name, res.Key); err != nil {
		return nil, err
	}
	if err := st.Save(file); err != nil {
		return nil, err
	}
	a.printf("Saved profile %q (key %q in %s).\n", name, res.Label, st.Keys.Kind())
	return me, nil
}

// koloCommand is how the harness should start this kolo: "kolo" when the
// kolo on PATH is this one, else its full path.
func koloCommand() string {
	exe, err := mcpExecutable()
	if err != nil {
		return "kolo"
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if p, err := mcpLookPath("kolo"); err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil && r == exe {
			return "kolo"
		}
	}
	return exe
}

// registerArgs is the harness's command line that registers Agora.
func registerArgs(harness, scope, cmd string, args []string) []string {
	switch harness {
	case "codex":
		return append([]string{"codex", "mcp", "add", "agora", "--", cmd}, args...)
	case "opencode":
		return nil
	}
	return append([]string{"claude", "mcp", "add", "--scope", scope, "agora", "--", cmd}, args...)
}

// writeOpenCodeMCP sets "mcp": {"agora": ...} in an opencode.json,
// keeping everything else in it.
func writeOpenCodeMCP(path string, command []string) error {
	doc := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s is not plain JSON (%v); add this under \"mcp\" by hand: \"agora\": {\"type\": \"local\", \"command\": %s}", path, err, mustJSON(command))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, ok := doc["$schema"]; !ok {
		doc["$schema"] = "https://opencode.ai/config.json"
	}
	servers, _ := doc["mcp"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	if v2 := openCodeServers(servers); v2["agora"] != nil {
		// OpenCode 2's own place, where its mcp add puts it.
		v2["agora"] = map[string]any{"type": "local", "command": command}
		delete(servers, "agora")
	} else { // 1.x's place, which 2.x reads too
		servers["agora"] = map[string]any{"type": "local", "command": command, "enabled": true}
	}
	doc["mcp"] = servers
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// openCodeServers is mcp.servers, where OpenCode 2 keeps its MCP servers
// (nil without it). In 1.x's form it could be a server named "servers".
func openCodeServers(mcp map[string]any) map[string]any {
	v2, _ := mcp["servers"].(map[string]any)
	if _, isServer := v2["type"].(string); isServer {
		return nil
	}
	return v2
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// mcpEntry is an MCP server entry as the harnesses' files hold it.
type mcpEntry struct {
	Command any      `json:"command"`
	Args    []string `json:"args"`
}

// mcpRegistration is an MCP server registered with a coding agent.
type mcpRegistration struct {
	Harness string   `json:"harness"` // claude, codex, opencode
	Scope   string   `json:"scope"`   // user, project, local
	File    string   `json:"file"`
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// Kolo reports whether it runs kolo mcp (not --public), and the profile
// it names ("" for the default).
func (r mcpRegistration) Kolo() (bool, string) {
	if !strings.HasPrefix(filepath.Base(r.Command), "kolo") || !slices.Contains(r.Args, "mcp") || slices.Contains(r.Args, "--public") {
		return false, ""
	}
	for i, a := range r.Args {
		if (a == "--profile" || a == "-profile") && i+1 < len(r.Args) {
			return true, r.Args[i+1]
		}
		if v, ok := strings.CutPrefix(a, "--profile="); ok {
			return true, v
		}
	}
	return true, ""
}

// findMCPRegistrations reads, without running anything, the MCP servers
// registered with Claude Code (~/.claude.json: user, and local for top or
// wd; .mcp.json in top: project), Codex (~/.codex/config.toml, or
// $CODEX_HOME's) and OpenCode (~/.config/opencode/opencode.json, and
// opencode.json in top).
func findMCPRegistrations(home, wd, top string) []mcpRegistration {
	var out []mcpRegistration
	add := func(harness, scope, file string, servers map[string]mcpEntry) {
		for _, n := range slices.Sorted(maps.Keys(servers)) {
			s := servers[n]
			r := mcpRegistration{Harness: harness, Scope: scope, File: file, Name: n, Args: s.Args}
			switch c := s.Command.(type) {
			case string:
				r.Command = c
			case []any: // OpenCode: the command and its arguments
				for i, x := range c {
					if v, ok := x.(string); ok {
						if i == 0 {
							r.Command = v
						} else {
							r.Args = append(r.Args, v)
						}
					}
				}
			}
			if r.Args == nil {
				r.Args = []string{}
			}
			out = append(out, r)
		}
	}
	readJSON := func(path string, v any) bool {
		b, err := os.ReadFile(path)
		return err == nil && json.Unmarshal(b, v) == nil
	}
	if home != "" {
		var cj struct {
			MCPServers map[string]mcpEntry `json:"mcpServers"`
			Projects   map[string]struct {
				MCPServers map[string]mcpEntry `json:"mcpServers"`
			} `json:"projects"`
		}
		path := filepath.Join(home, ".claude.json")
		if readJSON(path, &cj) {
			add("claude", "user", path, cj.MCPServers)
			seen := map[string]bool{}
			for _, d := range []string{top, wd} {
				if p, ok := cj.Projects[d]; ok && d != "" && !seen[d] {
					seen[d] = true
					add("claude", "local", path, p.MCPServers)
				}
			}
		}
	}
	if top != "" {
		var mj struct {
			MCPServers map[string]mcpEntry `json:"mcpServers"`
		}
		path := filepath.Join(top, ".mcp.json")
		if readJSON(path, &mj) {
			add("claude", "project", path, mj.MCPServers)
		}
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" && home != "" {
		codexHome = filepath.Join(home, ".codex")
	}
	if codexHome != "" {
		path := filepath.Join(codexHome, "config.toml")
		if b, err := os.ReadFile(path); err == nil {
			add("codex", "user", path, codexServers(string(b)))
		}
	}
	for _, x := range []struct{ scope, path string }{
		{"user", filepath.Join(home, ".config", "opencode", "opencode.json")},
		{"project", filepath.Join(top, "opencode.json")},
	} {
		if home == "" && x.scope == "user" || top == "" && x.scope == "project" {
			continue
		}
		var oc struct {
			MCP map[string]any `json:"mcp"`
		}
		if readJSON(x.path, &oc) {
			ss := map[string]mcpEntry{}
			read := func(servers map[string]any) {
				for n, s := range servers {
					if s, ok := s.(map[string]any); ok && s["type"] != nil {
						command, _ := s["command"].([]any)
						ss[n] = mcpEntry{Command: command}
					}
				}
			}
			read(oc.MCP)
			read(openCodeServers(oc.MCP)) // OpenCode 2
			add("opencode", x.scope, x.path, ss)
		}
	}
	return out
}

var (
	tomlSection = regexp.MustCompile(`^\s*\[\s*mcp_servers\.("?)([A-Za-z0-9_-]+)("?)\s*\]\s*$`)
	tomlOther   = regexp.MustCompile(`^\s*\[`)
	tomlKey     = regexp.MustCompile(`^\s*(command|args)\s*=\s*(.*)$`)
	tomlString  = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|'([^']*)'`)
)

// codexServers reads [mcp_servers.NAME] tables' command and args (on one
// line each) from a Codex config.toml. It is enough to recognise kolo mcp.
func codexServers(src string) map[string]mcpEntry {
	out := map[string]mcpEntry{}
	cur := ""
	for _, line := range strings.Split(src, "\n") {
		if m := tomlSection.FindStringSubmatch(line); m != nil {
			cur = m[2]
			if _, ok := out[cur]; !ok {
				out[cur] = mcpEntry{}
			}
			continue
		}
		if tomlOther.MatchString(line) {
			cur = ""
			continue
		}
		m := tomlKey.FindStringSubmatch(line)
		if cur == "" || m == nil {
			continue
		}
		var vals []string
		for _, s := range tomlString.FindAllStringSubmatch(m[2], -1) {
			v := s[2]
			if s[0][0] == '"' {
				v, _ = strconv.Unquote(`"` + s[1] + `"`)
			}
			vals = append(vals, v)
		}
		e := out[cur]
		if m[1] == "command" && len(vals) > 0 {
			e.Command = vals[0]
		} else if m[1] == "args" {
			e.Args = vals
		}
		out[cur] = e
	}
	return out
}
