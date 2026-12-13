package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// TokenEnv is the environment variable that carries the run token to the
// CLI, which hands it to Agora's MCP server. The token never appears on a
// command line or in a file.
const TokenEnv = "AGORA_RUN_TOKEN"

// Job is everything needed to build one CLI invocation.
type Job struct {
	Run     *Run
	WorkDir string
	// StateDir holds per-run files (instructions, MCP config, last message)
	// outside the outbox.
	StateDir string
	Prompt   Prompt
	// SessionID resumes an earlier CLI session ("" starts a new one).
	SessionID string
	// MCPURL is Agora's MCP endpoint.
	MCPURL string
	// CodexHome is $CODEX_HOME (for disabling the user's own MCP servers).
	CodexHome string
	// CodexEnvHome is the CODEX_HOME the CLI runs with: kolo's mirror of
	// CodexHome (linkCodexHome). The run's Codex profile is written there,
	// never in the user's own CODEX_HOME.
	CodexEnvHome string

	// Scratch is the agent's private directory (holding the outbox). It
	// equals WorkDir unless the runner has a shared workspace.
	Scratch string
	// Deny are absolute globs the CLI's own file tools must refuse.
	Deny []string
	// Outer is set when the runner's outer sandbox confines the CLI; the
	// CLI's own sandbox is then turned off (Seatbelt cannot nest).
	Outer bool
	// CodexNetwork gives Codex's sandbox network access.
	CodexNetwork bool
	// NetHosts are the hosts the CLI's own sandbox may reach (Claude Code,
	// without the outer sandbox).
	NetHosts []string
	// StartDir is where the CLI starts, when that isn't WorkDir: a chat
	// run in a room linked to a repository starts in the agent's checkout
	// inside its workspace, so the CLI loads the repository's AGENTS.md or
	// CLAUDE.md (0098). WorkDir stays reachable as before.
	StartDir string
	// Skills is the owner's Claude Code skills folder (~/.claude/skills).
	// --restricted skips it, so chat and workspace runs load it as a
	// skills-only plugin instead. "" or a missing folder loads none.
	Skills string
	// Compact makes the session compact its context instead of growing
	// until the runner starts it over (0175): the tokens at which it
	// compacts, -1 for the CLI's own choice, 0 for none (the default).
	// Claude Code: --autocompact; Codex: model_auto_compact_token_limit in
	// the run's profile; OpenCode: compaction.auto in its config (OpenCode
	// compacts when the model's context is full; it takes no size).
	Compact int64

	// OpenCode (0186). Home is the owner's home folder and Env the run's
	// environment after the scrub: where OpenCode finds the owner's own
	// configs, whose MCP servers kolo turns off. OpenCodePlugins lets
	// OpenCode load the owner's plugins (kolo runner --opencode-plugins);
	// without it a run starts with OPENCODE_PURE.
	Home            string
	Env             []string
	OpenCodePlugins bool
}

func (j *Job) scratch() string {
	if j.Scratch != "" {
		return j.Scratch
	}
	return j.WorkDir
}

func (j *Job) shared() bool { return j.scratch() != j.WorkDir }

// start is the CLI's working directory.
func (j *Job) start() string {
	if j.StartDir != "" {
		return j.StartDir
	}
	return j.WorkDir
}

// extraDirs are the directories besides start() the CLI must reach: the
// workspace when the run starts in a checkout inside it (0098), and the
// scratch directory of a shared workspace.
func (j *Job) extraDirs() []string {
	var d []string
	if j.start() != j.WorkDir {
		d = append(d, j.WorkDir)
	}
	if j.shared() {
		d = append(d, j.scratch())
	}
	return d
}

// claudeSettings is the --settings JSON: deny rules for the file tools,
// cross-session messaging refused, and, without the outer sandbox, Claude
// Code's own Bash sandbox. --settings adds to the owner's settings for this
// run only; their settings files are untouched.
func claudeSettings(j *Job, sandbox bool) string {
	var deny []string
	for _, g := range j.Deny {
		// Claude Code writes absolute paths in rules with a leading //.
		deny = append(deny, "Read(/"+g+")", "Edit(/"+g+")")
	}
	// A hosted run takes no messages from the person's other Claude Code
	// sessions and is reached only through Agora (0059).
	set := map[string]any{"crossSessionInbound": "refuse"}
	perms := map[string]any{}
	if len(deny) > 0 {
		perms["deny"] = deny
	}
	if extra := j.extraDirs(); len(extra) > 0 {
		// These are also passed with --add-dir. Reads
		// outside the working directories are refused by the sandbox
		// (outer, or Claude Code's own via denyRead), not by
		// blockReadsOutsideWorkingDirectories, which also refuses shell
		// commands that merely name /dev/null.
		perms["additionalDirectories"] = extra
	}
	if len(perms) > 0 {
		set["permissions"] = perms
	}
	if sandbox {
		sb := map[string]any{"enabled": true, "autoAllowBashIfSandboxed": true, "allowUnsandboxedCommands": false, "failIfUnavailable": true}
		fsys := map[string]any{"allowWrite": []string{j.WorkDir, j.scratch()}}
		var denyRead []string
		for _, p := range alwaysDeny {
			denyRead = append(denyRead, "~/"+p)
		}
		denyRead = append(denyRead, j.Deny...)
		denyRead = append(denyRead, sessionSocketDirs()...)
		fsys["denyRead"] = denyRead
		fsys["denyWrite"] = j.Deny
		sb["filesystem"] = fsys
		if len(j.NetHosts) > 0 {
			sb["network"] = map[string]any{"allowedDomains": j.NetHosts}
		}
		set["sandbox"] = sb
	}
	b, _ := json.Marshal(set)
	return string(b)
}

// Invocation is a command line ready to run.
type Invocation struct {
	Bin  string
	Args []string
	// Env is added to the runner's clean environment.
	Env []string
	Dir string
	// LastMessage is a file the CLI writes its final answer to (Codex).
	LastMessage string
	// Remove are files Build wrote outside StateDir that the runner removes
	// once the CLI exits (the run's Codex profile).
	Remove []string
}

// Result is what a CLI run produced.
type Result struct {
	Text      string
	SessionID string
	// Err is an error the CLI reported in its output.
	Err string
	// Usage is what the run used, when the CLI reported it (0097).
	Usage *Usage
}

// Claude Code tools per access level. Skill runs the owner's installed
// skills; a skill can only use the tools listed here. Agent runs subagents
// (0164): they run inside the same claude process, so the outer sandbox,
// the proxy, the env scrub and these tool lists apply to them unchanged.
var (
	claudeChatTools      = []string{"Read", "Write", "Edit", "Glob", "Grep", "Skill", "Agent"}
	claudeWorkspaceTools = []string{"Read", "Write", "Edit", "Glob", "Grep", "Bash", "WebFetch", "WebSearch", "Skill", "Agent"}
)

// claudeSkillsPlugin is the name of the plugin that carries the owner's
// skills; they show up as "user:<skill>".
const claudeSkillsPlugin = "user"

// claudeSkills makes a plugin in the run's state directory whose only
// content is the owner's skills folder, and returns its path ("" when there
// are no skills). --restricted ignores user settings, and with them
// ~/.claude/skills; a plugin made of skills alone loads them without the
// hooks, permission rules or MCP servers in the owner's settings.json.
func claudeSkills(j *Job) (string, error) {
	if j.Skills == "" {
		return "", nil
	}
	if fi, err := os.Stat(j.Skills); err != nil || !fi.IsDir() {
		return "", nil
	}
	dir := filepath.Join(j.StateDir, "skills-plugin")
	if err := os.MkdirAll(filepath.Join(dir, ".claude-plugin"), 0o700); err != nil {
		return "", err
	}
	manifest, _ := json.Marshal(map[string]string{"name": claudeSkillsPlugin, "description": "The owner's Claude Code skills"})
	if err := os.WriteFile(filepath.Join(dir, ".claude-plugin", "plugin.json"), manifest, 0o600); err != nil {
		return "", err
	}
	link := filepath.Join(dir, "skills")
	_ = os.Remove(link)
	if err := os.Symlink(j.Skills, link); err != nil {
		return "", err
	}
	return dir, nil
}

// Build returns the invocation for a job. bin is the runtime's executable.
func Build(rt, bin string, j *Job) (*Invocation, error) {
	switch rt {
	case Claude:
		return buildClaude(bin, j)
	case Codex:
		return buildCodex(bin, j)
	case OpenCode:
		return buildOpenCode(bin, j)
	}
	return nil, fmt.Errorf("unknown runtime %q", rt)
}

// claudeMCPConfig writes Claude Code's MCP config to a 0600 file in the
// run's private state directory (never the workspace, never argv) and
// returns its path. The token is written literally: with
// CLAUDE_CODE_SUBPROCESS_ENV_SCRUB set, Claude Code no longer expands
// ${AGORA_RUN_TOKEN} in MCP headers. The runner deletes the directory when
// the run ends; the token dies with the run anyway.
func claudeMCPConfig(j *Job) (string, error) {
	b, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"agora": map[string]any{
		"type": "http", "url": j.MCPURL,
		"headers": map[string]string{"Authorization": "Bearer " + j.Run.Token},
	}}})
	if err := os.MkdirAll(j.StateDir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(j.StateDir, "mcp.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return "", err
	}
	return p, os.Chmod(p, 0o600)
}

func buildClaude(bin string, j *Job) (*Invocation, error) {
	inv := &Invocation{Bin: bin, Dir: j.start()}
	// stream-json (which needs --verbose with -p) prints an event per step,
	// so the runner sees progress (0064); the result event is the reply.
	// --forward-subagent-text adds subagents' text and thinking to the
	// stream, marked with parent_tool_use_id like their tool calls, so the
	// steps show which subagent does what (0164).
	a := []string{"-p", j.Prompt.User, "--output-format", "stream-json", "--verbose", "--forward-subagent-text"}
	if m := strings.TrimSpace(j.Run.Agent.Model); m != "" {
		a = append(a, "--model", m)
	}
	if e := strings.TrimSpace(j.Run.Agent.Effort); e != "" {
		a = append(a, "--effort", e)
	}
	if j.SessionID != "" {
		a = append(a, "--resume", j.SessionID)
	}
	switch {
	case j.Compact > 0:
		a = append(a, "--autocompact", strconv.FormatInt(max(j.Compact, MinCompact), 10))
	case j.Compact < 0:
		a = append(a, "--autocompact", "auto")
	}
	for _, d := range j.extraDirs() {
		a = append(a, "--add-dir", d)
	}
	// The MCP config names the token by variable; Claude Code expands it.
	mcp, err := claudeMCPConfig(j)
	if err != nil {
		return nil, err
	}
	a = append(a, "--strict-mcp-config", "--mcp-config", mcp)
	if j.Prompt.System != "" {
		a = append(a, "--append-system-prompt", j.Prompt.System)
	}
	if acc := j.Run.access(); acc == AccessChat || acc == AccessWorkspace {
		plug, err := claudeSkills(j)
		if err != nil {
			return nil, err
		}
		if plug != "" {
			a = append(a, "--plugin-dir", plug)
		}
	}
	switch j.Run.access() {
	case AccessChat:
		a = append(a, "--restricted",
			"--tools", strings.Join(claudeChatTools, ","),
			"--allowedTools", strings.Join(append(slices.Clone(claudeChatTools), "mcp__agora"), ","),
			"--settings", claudeSettings(j, false),
			"--permission-mode", "dontAsk", "--permission-prompts", "none")
	case AccessWorkspace:
		a = append(a, "--restricted",
			"--tools", strings.Join(claudeWorkspaceTools, ","),
			"--allowedTools", strings.Join(append(slices.Clone(claudeWorkspaceTools), "mcp__agora"), ","),
			"--settings", claudeSettings(j, !j.Outer),
			"--permission-mode", "dontAsk", "--permission-prompts", "none")
	case AccessFull:
		a = append(a, "--dangerously-skip-permissions", "--settings", claudeSettings(j, false))
	}
	if j.Run.access() != AccessFull {
		// Keep Claude Code's own provider credentials out of the shell
		// commands it runs.
		inv.Env = append(inv.Env, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1")
	}
	inv.Env = append(inv.Env, claudeSubagentModelEnv(j.Run.Agent.Model)...)
	inv.Args = a
	return inv, nil
}

// claudeSubagentModelEnv keeps every subagent on the run's model (0174).
// Without it a built-in type picks its own (statusline-setup runs on
// Sonnet in a Haiku run) and the model may pass the Agent tool a costlier
// "model". CLAUDE_CODE_SUBAGENT_MODEL alone is only a default that neither
// overrides; with CLAUDE_CODE_SUBAGENT_MODEL_FORCE both are overridden, and
// FORCE alone pins subagents to the session's model when the agent names
// none. The owner picks an agent's model, so this holds at every access.
//
// Remote isolation needs no setting here: --restricted (chat and
// workspace) makes Claude Code refuse isolation "remote" and run the
// subagent locally, inside the sandbox and proxy. Full access doesn't pass
// --restricted, so there a subagent can start a cloud session: the owner's
// choice, like the rest of full access.
func claudeSubagentModelEnv(model string) []string {
	env := []string{"CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1"}
	if m := strings.TrimSpace(model); m != "" {
		env = append(env, "CLAUDE_CODE_SUBAGENT_MODEL="+m)
	}
	return env
}

// tomlString quotes s as a TOML basic string (JSON's escapes are valid TOML).
func tomlString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}

var codexServerRE = regexp.MustCompile(`^\s*\[mcp_servers\.("?)([A-Za-z0-9_-]+)("?)\]\s*$`)

// codexUserMCPServers lists the MCP servers in the user's Codex config, so
// the runner can turn them off: an agent gets Agora's tools only.
func codexUserMCPServers(codexHome string) []string {
	if codexHome == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		return nil
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		m := codexServerRE.FindStringSubmatch(sc.Text())
		if m != nil && m[2] != "agora" && !slices.Contains(out, m[2]) {
			out = append(out, m[2])
		}
	}
	return out
}

// codexProfileName is the run's Codex profile (codex -p NAME layers
// $CODEX_HOME/NAME.config.toml on the user's config.toml), one per run so
// concurrent runs sharing the mirror don't overwrite each other's.
func codexProfileName(runID string) string {
	var b strings.Builder
	for _, r := range runID {
		if r < 128 && (r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return "kolo-run-" + b.String()
}

// codexProfile is the run's settings as a Codex config layer (0165): what
// kolo used to pass with -c key=value, which codex-cli 0.177 deprecates.
// The bearer token stays in the environment variable it names.
func codexProfile(j *Job) string {
	var b strings.Builder
	line := func(k, v string) { fmt.Fprintf(&b, "%s = %s\n", k, v) }
	if e := strings.TrimSpace(j.Run.Agent.Effort); e != "" {
		line("model_reasoning_effort", tomlString(e))
	}
	if j.Prompt.System != "" {
		line("developer_instructions", tomlString(j.Prompt.System))
	}
	if j.Compact > 0 {
		// Without it Codex compacts near the model's own window.
		line("model_auto_compact_token_limit", strconv.FormatInt(j.Compact, 10))
	}
	sandboxed := !(j.Outer || j.Run.access() == AccessFull)
	if sandboxed && j.SessionID != "" {
		// exec resume has no -s.
		line("sandbox_mode", tomlString("workspace-write"))
	}
	if sandboxed {
		extra := j.extraDirs()
		if len(extra) > 0 || j.CodexNetwork {
			b.WriteString("\n[sandbox_workspace_write]\n")
		}
		if len(extra) > 0 {
			roots, _ := json.Marshal(extra)
			line("writable_roots", string(roots))
		}
		if j.CodexNetwork {
			line("network_access", "true")
		}
	}
	b.WriteString("\n[mcp_servers.agora]\n")
	line("url", tomlString(j.MCPURL))
	line("bearer_token_env_var", tomlString(TokenEnv))
	// exec mode never asks, so MCP calls that need approval fail;
	// Agora's own tools are pre-approved (only this server's).
	line("default_tools_approval_mode", tomlString("approve"))
	// An agent gets Agora's tools only.
	for _, s := range codexUserMCPServers(j.CodexHome) {
		fmt.Fprintf(&b, "\n[mcp_servers.%s]\nenabled = false\n", tomlKey(s))
	}
	return b.String()
}

// tomlKey quotes a table key unless it is bare (letters, digits, - and _).
func tomlKey(k string) string {
	for _, r := range k {
		if !(r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return tomlString(k)
		}
	}
	return k
}

func buildCodex(bin string, j *Job) (*Invocation, error) {
	inv := &Invocation{Bin: bin, Dir: j.start(), LastMessage: filepath.Join(j.StateDir, "last-message.txt")}
	// The run's settings go in a profile in kolo's mirror of CODEX_HOME,
	// layered on the user's config.toml for this run only.
	if j.CodexEnvHome == "" {
		return nil, errors.New("codex: no CODEX_HOME for the run's profile")
	}
	if err := os.MkdirAll(j.CodexEnvHome, 0o700); err != nil {
		return nil, err
	}
	profile := codexProfileName(j.Run.ID)
	pf := filepath.Join(j.CodexEnvHome, profile+".config.toml")
	if err := os.WriteFile(pf, []byte(codexProfile(j)), 0o600); err != nil {
		return nil, fmt.Errorf("writing the Codex profile: %w", err)
	}
	inv.Remove = append(inv.Remove, pf)
	// -p is an exec option: before "resume", which has none of its own.
	a := []string{"exec", "-p", profile}
	if j.SessionID != "" {
		a = append(a, "resume")
	}
	a = append(a, "--json", "--skip-git-repo-check", "-o", inv.LastMessage)
	if j.SessionID == "" {
		a = append(a, "-C", j.start())
	}
	if m := strings.TrimSpace(j.Run.Agent.Model); m != "" {
		a = append(a, "-m", m)
	}
	switch {
	case j.Outer || j.Run.access() == AccessFull:
		// Under the outer sandbox Codex's own Seatbelt sandbox cannot
		// start (no nesting); the outer one confines files and network.
		a = append(a, "--dangerously-bypass-approvals-and-sandbox")
	case j.SessionID == "":
		// Codex cannot turn its shell off; chat gets the same sandbox
		// (writes only in the work directory and scratch). A resumed
		// run gets sandbox_mode from the profile.
		a = append(a, "-s", "workspace-write")
	}
	if j.SessionID != "" {
		a = append(a, j.SessionID, j.Prompt.User)
	} else {
		a = append(a, j.Prompt.User)
	}
	inv.Args = a
	return inv, nil
}

func buildOpenCode(bin string, j *Job) (*Invocation, error) {
	inv := &Invocation{Bin: bin, Dir: j.start()}
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"mcp": map[string]any{"agora": map[string]any{
			"type": "remote", "url": j.MCPURL, "enabled": true,
			"headers": map[string]string{"Authorization": "Bearer {env:" + TokenEnv + "}"},
		}},
	}
	// An agent gets Agora's tools only (0186): OpenCode merges this
	// config over the owner's own (global, project, OPENCODE_CONFIG…), so
	// every MCP server they define is turned off by name.
	mcp := cfg["mcp"].(map[string]any)
	for _, name := range openCodeUserMCPServers(j) {
		mcp[name] = map[string]any{"enabled": false}
	}
	if j.Compact != 0 {
		// On whatever the owner's own config says.
		cfg["compaction"] = map[string]any{"auto": true}
	}
	if j.Prompt.System != "" {
		p := filepath.Join(j.StateDir, "instructions.md")
		if err := os.WriteFile(p, []byte(j.Prompt.System+"\n"), 0o600); err != nil {
			return nil, err
		}
		cfg["instructions"] = []string{p}
	}
	a := []string{"run", "--format", "json", "--dir", j.start()}
	// Files outside the workspace: only the agent's scratch directory.
	var external any = "deny"
	if extra := j.extraDirs(); len(extra) > 0 {
		m := map[string]string{"*": "deny"}
		for _, d := range extra {
			m[d], m[d+"/*"], m[d+"/**"] = "allow", "allow", "allow"
		}
		external = m
	}
	fileRule := func() any {
		if len(j.Deny) == 0 {
			return "allow"
		}
		m := map[string]string{"*": "allow"}
		for _, g := range j.Deny {
			m[g] = "deny"
		}
		return m
	}
	// OpenCode's task tool runs its subagents (explore, general), allowed
	// by its defaults (0164). They inherit these rules (V: opencode agent
	// list with this config) and run in this process, under the same outer
	// sandbox and proxy. An explicit "task" rule here would also apply to
	// OpenCode's internal agents (compaction, title), so there is none.
	switch j.Run.access() {
	case AccessChat:
		cfg["permission"] = map[string]any{"read": fileRule(), "edit": fileRule(), "bash": "deny", "webfetch": "deny", "external_directory": external}
	case AccessWorkspace:
		// OpenCode has no sandbox of its own: the runner allows its shell
		// only under the outer sandbox or with --unsandboxed-shell.
		cfg["permission"] = map[string]any{"read": fileRule(), "edit": fileRule(), "bash": "allow", "webfetch": "allow", "external_directory": external}
		a = append(a, "--auto")
	case AccessFull:
		cfg["permission"] = map[string]any{"read": fileRule(), "edit": fileRule(), "bash": "allow", "webfetch": "allow", "external_directory": "allow"}
		a = append(a, "--auto")
	}
	if m := strings.TrimSpace(j.Run.Agent.Model); m != "" {
		a = append(a, "-m", m)
	}
	if e := strings.TrimSpace(j.Run.Agent.Effort); e != "" {
		a = append(a, "--variant", e)
	}
	if j.SessionID != "" {
		a = append(a, "-s", j.SessionID)
	}
	a = append(a, j.Prompt.User)
	b, _ := json.Marshal(cfg)
	inv.Env = append(inv.Env, "OPENCODE_CONFIG_CONTENT="+string(b))
	if !j.OpenCodePlugins {
		// The owner's plugins (their config's plugin list, plugins/
		// folders) run inside OpenCode with its rights: not unless asked.
		inv.Env = append(inv.Env, "OPENCODE_PURE=1")
	}
	inv.Args = a
	return inv, nil
}

// openCodeConfigFiles are the OpenCode config files a run started in dir
// would merge (OpenCode 1.19.5's Config.loadInstanceState): the global
// folder ($XDG_CONFIG_HOME/opencode, else ~/.config/opencode), the file
// OPENCODE_CONFIG names, opencode.json(c) and .opencode/ in dir and the
// folders above it, ~/.opencode, and OPENCODE_CONFIG_DIR. Remote configs
// (an organization's, a .well-known one) can't be read here.
func openCodeConfigFiles(j *Job) []string {
	var out []string
	add := func(dir string, names ...string) {
		if dir == "" {
			return
		}
		for _, n := range names {
			out = append(out, filepath.Join(dir, n))
		}
	}
	both := []string{"opencode.json", "opencode.jsonc"}
	cfgHome := envValue(j.Env, "XDG_CONFIG_HOME")
	if cfgHome == "" && j.Home != "" {
		cfgHome = filepath.Join(j.Home, ".config")
	}
	if cfgHome != "" {
		add(filepath.Join(cfgHome, "opencode"), "config.json", "opencode.json", "opencode.jsonc")
	}
	if f := envValue(j.Env, "OPENCODE_CONFIG"); f != "" {
		out = append(out, f)
	}
	for dir := j.start(); dir != "" && filepath.IsAbs(dir); {
		add(dir, both...)
		add(filepath.Join(dir, ".opencode"), both...)
		up := filepath.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	if j.Home != "" {
		add(filepath.Join(j.Home, ".opencode"), both...)
	}
	add(envValue(j.Env, "OPENCODE_CONFIG_DIR"), both...)
	return out
}

// openCodeUserMCPServers lists the MCP servers the owner's OpenCode
// configs define (openCodeConfigFiles), "agora" left out, sorted.
func openCodeUserMCPServers(j *Job) []string {
	var out []string
	for _, f := range openCodeConfigFiles(j) {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var c struct {
			MCP map[string]json.RawMessage `json:"mcp"`
		}
		if json.Unmarshal(jsoncToJSON(b), &c) != nil {
			continue
		}
		for name := range c.MCP {
			if name != "agora" && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// jsoncToJSON strips JSONC's comments and trailing commas, which
// OpenCode's config files may have.
func jsoncToJSON(b []byte) []byte {
	out := make([]byte, 0, len(b))
	inStr, esc := false, false
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inStr {
			out = append(out, c)
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch {
		case c == '"':
			inStr = true
			out = append(out, c)
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			for i < len(b) && b[i] != '\n' {
				i++
			}
			if i < len(b) {
				out = append(out, '\n')
			}
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			i += 2
			for i+1 < len(b) && !(b[i] == '*' && b[i+1] == '/') {
				i++
			}
			i++
		case c == ']' || c == '}':
			// Drop a comma before it (and the space between).
			j := len(out) - 1
			for j >= 0 && (out[j] == ' ' || out[j] == '\t' || out[j] == '\n' || out[j] == '\r') {
				j--
			}
			if j >= 0 && out[j] == ',' {
				out = append(out[:j], out[j+1:]...)
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}

// OpenCodeServerEnv is the environment for an `opencode serve` kolo starts
// (the server adapter, 0171), from the run's environment after the scrub:
// the scrub drops OPENCODE_SERVER_* and OPENCODE_CONFIG_CONTENT (a
// one-shot run gets its config from buildOpenCode), so the server's
// password and kolo's config are set here, after it. Without the password
// the server runs with no auth at all: the adapter must also check that a
// request without it gets 401 before it uses the server.
func OpenCodeServerEnv(env []string, password, config string, plugins bool) []string {
	set := []string{"OPENCODE_SERVER_PASSWORD=" + password, "OPENCODE_CONFIG_CONTENT=" + config}
	if !plugins {
		set = append(set, "OPENCODE_PURE=1")
	}
	return setEnv(env, set)
}

// Parse reads a CLI's output.
func Parse(rt string, stdout []byte, inv *Invocation) (Result, error) {
	switch rt {
	case Claude:
		return parseClaude(stdout)
	case Codex:
		return parseCodex(stdout, inv)
	case OpenCode:
		return parseOpenCode(stdout)
	}
	return Result{}, fmt.Errorf("unknown runtime %q", rt)
}

// jsonLines calls f for each line of out that is a JSON object.
func jsonLines(out []byte, f func(map[string]json.RawMessage)) {
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		l := bytes.TrimSpace(sc.Bytes())
		if len(l) == 0 || l[0] != '{' {
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(l, &m) == nil {
			f(m)
		}
	}
}

func str(m map[string]json.RawMessage, k string) string {
	var s string
	_ = json.Unmarshal(m[k], &s)
	return s
}

func parseClaude(out []byte) (Result, error) {
	var res *Result
	u := &Usage{Runtime: Claude}
	consider := func(m map[string]json.RawMessage) {
		claudeUsage(u, m)
		if str(m, "type") != "result" {
			return
		}
		r := Result{Text: str(m, "result"), SessionID: str(m, "session_id")}
		var isErr bool
		_ = json.Unmarshal(m["is_error"], &isErr)
		if isErr {
			r.Err = orStr(strings.TrimSpace(r.Text), orStr(str(m, "subtype"), "error"))
			r.Text = ""
		}
		res = &r
	}
	// --output-format json prints one object, possibly pretty-printed.
	var whole map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(out), &whole) == nil {
		consider(whole)
	} else {
		jsonLines(out, consider)
	}
	claudeFinish(u)
	u.CostKind = claudeCostKind(u)
	if res == nil {
		return Result{Usage: nonEmpty(u)}, errors.New("claude printed no result")
	}
	res.Usage = nonEmpty(u)
	return *res, nil
}

func parseCodex(out []byte, inv *Invocation) (Result, error) {
	var r Result
	var lastMsg string
	u := &Usage{Runtime: Codex}
	jsonLines(out, func(m map[string]json.RawMessage) {
		codexUsage(u, m)
		switch str(m, "type") {
		case "thread.started":
			r.SessionID = str(m, "thread_id")
		case "item.completed":
			var it map[string]json.RawMessage
			if json.Unmarshal(m["item"], &it) == nil && str(it, "type") == "agent_message" {
				lastMsg = str(it, "text")
			}
		case "turn.failed":
			var e map[string]json.RawMessage
			if json.Unmarshal(m["error"], &e) == nil {
				r.Err = str(e, "message")
			}
			if r.Err == "" {
				r.Err = "turn failed"
			}
		case "error":
			if msg := str(m, "message"); msg != "" && r.Err == "" {
				r.Err = msg
			}
		}
	})
	r.Text = lastMsg
	if inv != nil && inv.LastMessage != "" {
		if b, err := os.ReadFile(inv.LastMessage); err == nil && strings.TrimSpace(string(b)) != "" {
			r.Text = string(b)
		}
	}
	if r.Text != "" && r.Err != "" {
		// A transient error (a retried stream) that still ended in an answer.
		r.Err = ""
	}
	// The model and the cost kind are filled in by the runner (codexPriced).
	r.Usage = nonEmpty(u)
	return r, nil
}

func parseOpenCode(out []byte) (Result, error) {
	var r Result
	// The final answer is the text of the last assistant message.
	var lastMsgID string
	texts := map[string][]string{}
	steps := map[string]openCodeStep{}
	var order []string
	tools := 0
	jsonLines(out, func(m map[string]json.RawMessage) {
		openCodeUsage(steps, &order, &tools, m)
		if id := str(m, "sessionID"); id != "" {
			r.SessionID = id
		}
		switch str(m, "type") {
		case "text":
			var p map[string]json.RawMessage
			if json.Unmarshal(m["part"], &p) == nil {
				id := str(p, "messageID")
				if t := str(p, "text"); t != "" {
					texts[id] = append(texts[id], t)
					lastMsgID = id
				}
			}
		case "error":
			var e map[string]json.RawMessage
			msg := ""
			if json.Unmarshal(m["error"], &e) == nil {
				var data map[string]json.RawMessage
				if json.Unmarshal(e["data"], &data) == nil {
					msg = str(data, "message")
				}
				if msg == "" {
					msg = str(e, "name")
				}
				if msg == "" {
					msg = str(e, "message")
				}
			}
			if msg == "" {
				msg = str(m, "message")
			}
			r.Err = orStr(msg, "error")
		}
	})
	if lastMsgID != "" || len(texts[""]) > 0 {
		r.Text = strings.Join(texts[lastMsgID], "")
	}
	if r.Text != "" {
		r.Err = ""
	}
	if len(order) > 0 {
		u := &Usage{Runtime: OpenCode}
		openCodeTotal(u, steps, order, tools)
		r.Usage = u
	}
	return r, nil
}

// nonEmpty is u, or nil when it holds nothing.
func nonEmpty(u *Usage) *Usage {
	if u.empty() && u.Turns == 0 {
		return nil
	}
	return u
}
