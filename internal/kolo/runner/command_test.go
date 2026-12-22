package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

func job(t *testing.T, rt, access, model, effort, session string) *Job {
	t.Helper()
	r := sampleRun()
	r.Agent.Runtime, r.Agent.Access, r.Agent.Model, r.Agent.Effort = rt, access, model, effort
	dir := t.TempDir()
	return &Job{Run: r, WorkDir: filepath.Join(dir, "work"), StateDir: dir, Prompt: BuildPrompt(r, 0),
		SessionID: session, MCPURL: r.MCPURL, CodexEnvHome: filepath.Join(dir, "codex-home")}
}

// flagValue returns the value after flag, or "" and false.
func flagValue(args []string, flag string) (string, bool) {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

func noToken(t *testing.T, inv *Invocation, token string) {
	t.Helper()
	for _, a := range append(append([]string{}, inv.Args...), inv.Env...) {
		if strings.Contains(a, token) {
			t.Fatalf("the run token appears in the command: %q", truncate(a, 80))
		}
	}
}

func TestBuildClaude(t *testing.T) {
	j := job(t, cli.Claude, AccessWorkspace, "claude-opus-5-5", "high", "")
	inv, err := Build(cli.Claude, "/bin/claude", j)
	if err != nil {
		t.Fatal(err)
	}
	a := inv.Args
	noToken(t, inv, j.Run.Token)
	if a[0] != "-p" || a[1] != j.Prompt.User {
		t.Errorf("prompt: %q", a[:2])
	}
	for flag, want := range map[string]string{"--output-format": "stream-json", "--model": "claude-opus-5-5", "--effort": "high",
		"--append-system-prompt": j.Prompt.System, "--permission-mode": "dontAsk", "--permission-prompts": "none",
		"--tools": "Read,Write,Edit,Glob,Grep,Bash,WebFetch,WebSearch,Skill,Agent", "--settings": claudeSettings(j, true)} {
		if v, ok := flagValue(a, flag); !ok || v != want {
			t.Errorf("%s = %q, want %q", flag, v, want)
		}
	}
	if v, _ := flagValue(a, "--allowedTools"); !strings.Contains(v, "mcp__agora") || !strings.Contains(v, "Bash") {
		t.Errorf("--allowedTools %q", v)
	}
	if !slices.Contains(a, "--strict-mcp-config") || !slices.Contains(a, "--restricted") || !slices.Contains(a, "--verbose") || slices.Contains(a, "--resume") {
		t.Errorf("args %q", a)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Type, URL string
			Headers   map[string]string
		} `json:"mcpServers"`
	}
	v, _ := flagValue(a, "--mcp-config")
	if filepath.Dir(v) != j.StateDir {
		t.Errorf("--mcp-config %s is not in the run's state directory", v)
	}
	if fi, err := os.Stat(v); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mcp config mode: %v %v", fi, err)
	}
	b, _ := os.ReadFile(v)
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	s := cfg.MCPServers["agora"]
	if s.Type != "http" || s.URL != j.MCPURL || s.Headers["Authorization"] != "Bearer "+j.Run.Token {
		t.Errorf("mcp config %+v", s)
	}

	// Empty model and effort produce no flags; resume; chat has no Bash.
	j = job(t, cli.Claude, AccessChat, "", " ", "sess-1")
	inv, _ = Build(cli.Claude, "/bin/claude", j)
	a = inv.Args
	if slices.Contains(a, "--model") || slices.Contains(a, "--effort") {
		t.Errorf("empty model/effort produced flags: %q", a)
	}
	if v, _ := flagValue(a, "--resume"); v != "sess-1" {
		t.Errorf("--resume %q", v)
	}
	if v, _ := flagValue(a, "--tools"); strings.Contains(v, "Bash") {
		t.Errorf("chat has Bash: %q", v)
	}
	if v, _ := flagValue(a, "--settings"); strings.Contains(v, `"sandbox"`) {
		t.Errorf("chat has no shell to sandbox: %s", v)
	}

	j = job(t, cli.Claude, AccessFull, "", "", "")
	inv, _ = Build(cli.Claude, "/bin/claude", j)
	if !slices.Contains(inv.Args, "--dangerously-skip-permissions") || slices.Contains(inv.Args, "--restricted") || slices.Contains(inv.Args, "--permission-mode") {
		t.Errorf("full: %q", inv.Args)
	}
}

// Chat and workspace runs offer the Skill tool and load the owner's skills
// folder as a skills-only plugin, without giving up --restricted.
func TestBuildClaudeSkills(t *testing.T) {
	skills := t.TempDir()
	os.MkdirAll(filepath.Join(skills, "issues"), 0o700)
	os.WriteFile(filepath.Join(skills, "issues", "SKILL.md"), []byte("---\nname: issues\n---\n"), 0o600)
	for _, access := range []string{AccessChat, AccessWorkspace} {
		j := job(t, cli.Claude, access, "", "", "")
		j.Skills = skills
		inv, err := Build(cli.Claude, "/bin/claude", j)
		if err != nil {
			t.Fatal(err)
		}
		a := inv.Args
		for _, flag := range []string{"--tools", "--allowedTools"} {
			if v, _ := flagValue(a, flag); !slices.Contains(strings.Split(v, ","), "Skill") {
				t.Errorf("%s: %s %q has no Skill", access, flag, v)
			}
		}
		for _, want := range []string{"--restricted", "--strict-mcp-config"} {
			if !slices.Contains(a, want) {
				t.Errorf("%s: no %s in %q", access, want, a)
			}
		}
		if v, _ := flagValue(a, "--permission-mode"); v != "dontAsk" {
			t.Errorf("%s: --permission-mode %q", access, v)
		}
		if slices.Contains(a, "--setting-sources") {
			t.Errorf("%s: loads settings files: %q", access, a)
		}
		plug, ok := flagValue(a, "--plugin-dir")
		if !ok || filepath.Dir(plug) != j.StateDir {
			t.Fatalf("%s: --plugin-dir %q", access, plug)
		}
		entries, _ := os.ReadDir(plug)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if strings.Join(names, ",") != ".claude-plugin,skills" {
			t.Errorf("%s: plugin holds %q, want only the manifest and skills", access, names)
		}
		if _, err := os.Stat(filepath.Join(plug, "skills", "issues", "SKILL.md")); err != nil {
			t.Errorf("%s: skill not reachable: %v", access, err)
		}
		var m map[string]string
		b, _ := os.ReadFile(filepath.Join(plug, ".claude-plugin", "plugin.json"))
		if json.Unmarshal(b, &m) != nil || m["name"] != claudeSkillsPlugin {
			t.Errorf("%s: manifest %s", access, b)
		}
	}

	// No skills folder: no plugin.
	j := job(t, cli.Claude, AccessWorkspace, "", "", "")
	j.Skills = filepath.Join(t.TempDir(), "missing")
	inv, _ := Build(cli.Claude, "/bin/claude", j)
	if slices.Contains(inv.Args, "--plugin-dir") {
		t.Errorf("plugin without skills: %q", inv.Args)
	}
}

// codexProfileOf reads the profile a Codex invocation names with -p.
func codexProfileOf(t *testing.T, j *Job, inv *Invocation) string {
	t.Helper()
	name, ok := flagValue(inv.Args, "-p")
	if !ok || inv.Args[0] != "exec" || inv.Args[1] != "-p" {
		t.Fatalf("no -p right after exec: %q", inv.Args)
	}
	p := filepath.Join(j.CodexEnvHome, name+".config.toml")
	if !slices.Contains(inv.Remove, p) {
		t.Errorf("the profile %s is not removed after the run: %q", p, inv.Remove)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// noDashC fails when an invocation uses Codex's deprecated -c key=value.
func noDashC(t *testing.T, inv *Invocation) {
	t.Helper()
	if slices.Contains(inv.Args, "-c") || slices.Contains(inv.Args, "--config") {
		t.Errorf("deprecated -c in %q", inv.Args)
	}
}

func TestBuildCodex(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"x\"\n[mcp_servers.node_repl]\ncommand = \"n\"\n[mcp_servers.node_repl.env]\nA = \"1\"\n[mcp_servers.\"computer-use\"]\nenabled = false\n[mcp_servers.agora]\nurl = \"u\"\n"), 0o600)
	j := job(t, cli.Codex, AccessWorkspace, "gpt-6-sol", "high", "")
	j.CodexHome = home
	inv, err := Build(cli.Codex, "/bin/codex", j)
	if err != nil {
		t.Fatal(err)
	}
	a := inv.Args
	t.Logf("codex new:    %q", a)
	noToken(t, inv, j.Run.Token)
	noDashC(t, inv)
	if a[0] != "exec" || slices.Contains(a, "resume") || a[len(a)-1] != j.Prompt.User {
		t.Errorf("args %q", a)
	}
	for flag, want := range map[string]string{"-m": "gpt-6-sol", "-s": "workspace-write", "-C": j.WorkDir, "-o": inv.LastMessage, "-p": codexProfileName(j.Run.ID)} {
		if v, ok := flagValue(a, flag); !ok || v != want {
			t.Errorf("%s = %q, want %q", flag, v, want)
		}
	}
	prof := codexProfileOf(t, j, inv)
	t.Logf("codex profile (developer_instructions shortened):\n%s", regexp.MustCompile(`(?m)^(developer_instructions = .{40}).*$`).ReplaceAllString(prof, "$1…"))
	if strings.Contains(prof, j.Run.Token) {
		t.Error("the run token is in the profile")
	}
	for _, want := range []string{
		"model_reasoning_effort = \"high\"\n",
		"\n[mcp_servers.agora]\nurl = \"https://agora.example/mcp\"\nbearer_token_env_var = \"AGORA_RUN_TOKEN\"\ndefault_tools_approval_mode = \"approve\"\n",
		"\n[mcp_servers.node_repl]\nenabled = false\n",
		"\n[mcp_servers.computer-use]\nenabled = false\n",
	} {
		if !strings.Contains(prof, want) {
			t.Errorf("profile misses %q", want)
		}
	}
	if strings.Contains(prof, "sandbox_mode") {
		t.Error("a new run takes -s, not sandbox_mode")
	}
	dev := ""
	for _, l := range strings.Split(prof, "\n") {
		if v, ok := strings.CutPrefix(l, "developer_instructions = "); ok {
			dev = v
		}
	}
	var unq string
	if err := json.Unmarshal([]byte(dev), &unq); err != nil || unq != j.Prompt.System {
		t.Errorf("developer_instructions %q (%v)", truncate(dev, 60), err)
	}
	if strings.Count(prof, "[mcp_servers.agora]") != 1 || strings.Contains(prof, "[mcp_servers.agora]\nenabled = false") {
		t.Error("agora must not be disabled")
	}
	if !slices.Contains(a, "--json") || !slices.Contains(a, "--skip-git-repo-check") {
		t.Errorf("args %q", a)
	}

	j = job(t, cli.Codex, AccessFull, "", "", "thread-9")
	inv, _ = Build(cli.Codex, "/bin/codex", j)
	a = inv.Args
	t.Logf("codex resume: %q", a)
	noDashC(t, inv)
	if a[0] != "exec" || a[3] != "resume" || a[len(a)-2] != "thread-9" || a[len(a)-1] != j.Prompt.User {
		t.Errorf("resume args %q", a)
	}
	if slices.Contains(a, "-m") || slices.Contains(a, "-C") || slices.Contains(a, "-s") || !slices.Contains(a, "--dangerously-bypass-approvals-and-sandbox") {
		t.Errorf("resume args %q", a)
	}
	prof = codexProfileOf(t, j, inv)
	if strings.Contains(prof, "model_reasoning_effort") {
		t.Error("empty effort produced a setting")
	}
	if strings.Contains(prof, "sandbox") {
		t.Errorf("full access sets no sandbox: %s", prof)
	}

	j = job(t, cli.Codex, AccessChat, "", "", "thread-9")
	inv, _ = Build(cli.Codex, "/bin/codex", j)
	noDashC(t, inv)
	if prof := codexProfileOf(t, j, inv); !strings.Contains(prof, "sandbox_mode = \"workspace-write\"\n") || slices.Contains(inv.Args, "-s") {
		t.Errorf("chat resume: args %q profile %s", inv.Args, prof)
	}

	// No mirror of CODEX_HOME: refuse rather than write elsewhere.
	j.CodexEnvHome = ""
	if _, err := Build(cli.Codex, "/bin/codex", j); err == nil {
		t.Error("built without a CODEX_HOME for the profile")
	}
}

func TestCodexProfileName(t *testing.T) {
	for in, want := range map[string]string{"r-1_a": "kolo-run-r-1_a", "a/b.c d": "kolo-run-a_b_c_d", "é": "kolo-run-_"} {
		if got := codexProfileName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestBuildOpenCode(t *testing.T) {
	j := job(t, cli.OpenCode, AccessChat, "lmstudio/qwen/qwen3-coder-30b", "high", "ses_1")
	os.MkdirAll(j.StateDir, 0o700)
	inv, err := Build(cli.OpenCode, "/bin/opencode", j)
	if err != nil {
		t.Fatal(err)
	}
	a := inv.Args
	noToken(t, inv, j.Run.Token)
	if a[0] != "run" || a[len(a)-1] != j.Prompt.User || slices.Contains(a, "--auto") {
		t.Errorf("args %q", a)
	}
	for flag, want := range map[string]string{"--format": "json", "--dir": j.WorkDir, "-m": "lmstudio/qwen/qwen3-coder-30b", "--variant": "high", "-s": "ses_1"} {
		if v, ok := flagValue(a, flag); !ok || v != want {
			t.Errorf("%s = %q, want %q", flag, v, want)
		}
	}
	if len(inv.Env) != 2 || !strings.HasPrefix(inv.Env[0], "OPENCODE_CONFIG_CONTENT=") || inv.Env[1] != "OPENCODE_PURE=1" {
		t.Fatalf("env %q", inv.Env)
	}
	var cfg struct {
		MCP map[string]struct {
			Type, URL string
			Enabled   bool
			Headers   map[string]string
		} `json:"mcp"`
		Instructions []string          `json:"instructions"`
		Permission   map[string]string `json:"permission"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(inv.Env[0], "OPENCODE_CONFIG_CONTENT=")), &cfg); err != nil {
		t.Fatal(err)
	}
	m := cfg.MCP["agora"]
	if m.Type != "remote" || m.URL != j.MCPURL || !m.Enabled || m.Headers["Authorization"] != "Bearer {env:AGORA_RUN_TOKEN}" {
		t.Errorf("mcp %+v", m)
	}
	if cfg.Permission["bash"] != "deny" {
		t.Errorf("chat permissions %v", cfg.Permission)
	}
	if len(cfg.Instructions) != 1 {
		t.Fatalf("instructions %v", cfg.Instructions)
	}
	if b, _ := os.ReadFile(cfg.Instructions[0]); !strings.Contains(string(b), "terse release engineer") {
		t.Errorf("instructions file %q", b)
	}

	j = job(t, cli.OpenCode, AccessWorkspace, "", "", "")
	os.MkdirAll(j.StateDir, 0o700)
	inv, _ = Build(cli.OpenCode, "/bin/opencode", j)
	if slices.Contains(inv.Args, "-m") || slices.Contains(inv.Args, "--variant") || slices.Contains(inv.Args, "-s") || !slices.Contains(inv.Args, "--auto") {
		t.Errorf("workspace args %q", inv.Args)
	}
}

func TestParseClaude(t *testing.T) {
	r, err := Parse(cli.Claude, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"All good.","session_id":"s-1"}`), nil)
	if err != nil || r.Text != "All good." || r.SessionID != "s-1" || r.Err != "" {
		t.Errorf("%+v %v", r, err)
	}
	r, _ = Parse(cli.Claude, []byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Credit balance too low","session_id":"s-2"}`), nil)
	if r.Err != "Credit balance too low" || r.Text != "" {
		t.Errorf("%+v", r)
	}
	if _, err := Parse(cli.Claude, []byte("not json"), nil); err == nil {
		t.Error("garbage accepted")
	}
}

func TestParseCodex(t *testing.T) {
	out := `{"type":"thread.started","thread_id":"01a1-th"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Working on it."}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"ls"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"Final answer."}}
{"type":"turn.completed","usage":{}}
`
	r, _ := Parse(cli.Codex, []byte(out), &Invocation{})
	if r.SessionID != "01a1-th" || r.Text != "Final answer." || r.Err != "" {
		t.Errorf("%+v", r)
	}
	lm := filepath.Join(t.TempDir(), "last.txt")
	os.WriteFile(lm, []byte("From the file."), 0o600)
	r, _ = Parse(cli.Codex, []byte(out), &Invocation{LastMessage: lm})
	if r.Text != "From the file." {
		t.Errorf("%+v", r)
	}
	r, _ = Parse(cli.Codex, []byte(`{"type":"thread.started","thread_id":"t"}
{"type":"turn.failed","error":{"message":"model not found"}}`), &Invocation{})
	if r.Err != "model not found" {
		t.Errorf("%+v", r)
	}
}

func TestParseOpenCode(t *testing.T) {
	out := `{"type":"step_start","sessionID":"ses_A","part":{"messageID":"msg_1","type":"step-start"}}
{"type":"text","sessionID":"ses_A","part":{"messageID":"msg_1","type":"text","text":"Let me check."}}
{"type":"tool_use","sessionID":"ses_A","part":{"messageID":"msg_1","type":"tool"}}
{"type":"text","sessionID":"ses_A","part":{"messageID":"msg_2","type":"text","text":"pong"}}
{"type":"step_finish","sessionID":"ses_A","part":{"messageID":"msg_2","type":"step-finish"}}
`
	r, _ := Parse(cli.OpenCode, []byte(out), nil)
	if r.SessionID != "ses_A" || r.Text != "pong" || r.Err != "" {
		t.Errorf("%+v", r)
	}
	r, _ = Parse(cli.OpenCode, []byte(`{"type":"error","sessionID":"ses_B","error":{"name":"ProviderModelNotFoundError","data":{"message":"no such model"}}}`), nil)
	if r.Err != "no such model" || r.SessionID != "ses_B" {
		t.Errorf("%+v", r)
	}
}

// An OpenCode run gets Agora's MCP server only (0186): every MCP server in
// the owner's own configs (global JSONC, OPENCODE_CONFIG, a project's
// .opencode, ~/.opencode) is turned off by name in the config kolo passes,
// and the owner's plugins stay unloaded unless they opt in. Their files
// are read, never written.
func TestBuildOpenCodeOwnerConfig(t *testing.T) {
	j := job(t, cli.OpenCode, AccessWorkspace, "opencode/big-pickle", "", "")
	os.MkdirAll(j.StateDir, 0o700)
	home := t.TempDir()
	xdg := filepath.Join(home, "xdg")
	files := map[string]string{
		filepath.Join(xdg, "opencode", "opencode.jsonc"): `{
  // the owner's own servers
  "mcp": {
    "batty": {"type": "local", "command": ["/Applications/Batty.app/bin/batty", "mcp"], "enabled": true,},
    "agora": {"type": "remote", "url": "https://agora.example/mcp"}, /* theirs */
  },
  "plugin": ["file:///x/quest.js"],
  "provider": {"lmstudio": {"options": {"baseURL": "http://127.0.0.1:1234/v1"}}},
}`,
		filepath.Join(home, "custom.json"):                          `{"mcp":{"mailbroker":{"type":"remote","url":"https://mail.example/mcp"}}}`,
		filepath.Join(j.WorkDir, ".opencode", "opencode.json"):      `{"mcp":{"project-db":{"type":"local","command":["db-mcp"]}}}`,
		filepath.Join(home, ".opencode", "opencode.json"):           `{"mcp":{"home-tool":{"type":"local","command":["t"]}}}`,
		filepath.Join(home, ".config", "opencode", "opencode.json"): `{"mcp":{"not-read":{"type":"local","command":["x"]}}}`,
	}
	for p, body := range files {
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(body), 0o600)
	}
	j.Home = home
	j.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + xdg, "OPENCODE_CONFIG=" + filepath.Join(home, "custom.json")}
	inv, err := Build(cli.OpenCode, "/bin/opencode", j)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MCP map[string]map[string]any `json:"mcp"`
	}
	content := envValue(inv.Env, "OPENCODE_CONFIG_CONTENT")
	if err := json.Unmarshal([]byte(content), &cfg); err != nil {
		t.Fatal(err)
	}
	off := []string{"batty", "home-tool", "mailbroker", "project-db"}
	for _, name := range off {
		if e, ok := cfg.MCP[name]; !ok || e["enabled"] != false || len(e) != 1 {
			t.Errorf("%s: %v, want only enabled false", name, cfg.MCP[name])
		}
	}
	if a := cfg.MCP["agora"]; a["type"] != "remote" || a["url"] != j.MCPURL || a["enabled"] != true {
		t.Errorf("agora: %v", a)
	}
	// XDG_CONFIG_HOME is where OpenCode looks, not ~/.config.
	if _, ok := cfg.MCP["not-read"]; ok || len(cfg.MCP) != len(off)+1 {
		t.Errorf("mcp %v", cfg.MCP)
	}
	if envValue(inv.Env, "OPENCODE_PURE") != "1" {
		t.Errorf("plugins not off: %q", inv.Env)
	}
	if strings.Contains(content, "lmstudio") || strings.Contains(content, "quest.js") {
		t.Errorf("the owner's config copied into kolo's: %s", content)
	}
	for p, body := range files {
		if b, _ := os.ReadFile(p); string(b) != body {
			t.Errorf("%s changed", p)
		}
	}
	// Opted in: plugins load; the owner's MCP servers are still off.
	j.OpenCodePlugins = true
	inv, _ = Build(cli.OpenCode, "/bin/opencode", j)
	if envValue(inv.Env, "OPENCODE_PURE") != "" || !strings.Contains(envValue(inv.Env, "OPENCODE_CONFIG_CONTENT"), `"batty":{"enabled":false}`) {
		t.Errorf("opted in: %q", inv.Env)
	}
}

func TestJSONCToJSON(t *testing.T) {
	in := `{
  // a comment with "quotes" and a , before }
  "a": "http://x//y /* not a comment */", /* block
  comment */ "b": [1, 2,],
  "c": {"d": "say \"hi\", // still a string",},
}`
	var v map[string]any
	if err := json.Unmarshal(jsoncToJSON([]byte(in)), &v); err != nil {
		t.Fatalf("%v: %s", err, jsoncToJSON([]byte(in)))
	}
	if v["a"] != "http://x//y /* not a comment */" || len(v["b"].([]any)) != 2 || v["c"].(map[string]any)["d"] != `say "hi", // still a string` {
		t.Errorf("%v", v)
	}
}

// The server adapter (0171) sets the server's password and kolo's config
// after the scrub, which drops both (and an inherited OPENCODE_PERMISSION).
func TestOpenCodeServerEnv(t *testing.T) {
	environ := []string{"HOME=/h", "PATH=/bin", "OPENCODE_SERVER_PASSWORD=inherited", "OPENCODE_CONFIG_CONTENT={}", `OPENCODE_PERMISSION={"bash":"allow"}`, "OPENCODE_DISABLE_AUTOUPDATE=1"}
	env := CleanEnv(environ, confine.EnvOptions{Runtime: cli.OpenCode})
	for _, n := range []string{"OPENCODE_SERVER_PASSWORD", "OPENCODE_CONFIG_CONTENT", "OPENCODE_PERMISSION"} {
		if envValue(env, n) != "" {
			t.Errorf("the scrub passed %s", n)
		}
	}
	env = OpenCodeServerEnv(env, "pw-123", `{"mcp":{}}`, false)
	if envValue(env, "OPENCODE_SERVER_PASSWORD") != "pw-123" || envValue(env, "OPENCODE_CONFIG_CONTENT") != `{"mcp":{}}` ||
		envValue(env, "OPENCODE_PURE") != "1" || envValue(env, "OPENCODE_DISABLE_AUTOUPDATE") != "1" {
		t.Errorf("env %q", env)
	}
	if n := strings.Count(strings.Join(env, "\n"), "OPENCODE_SERVER_PASSWORD="); n != 1 {
		t.Errorf("password set %d times", n)
	}
}
