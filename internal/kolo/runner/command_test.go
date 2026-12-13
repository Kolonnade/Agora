package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func job(t *testing.T, rt, access, model, effort, session string) *Job {
	t.Helper()
	r := sampleRun()
	r.Agent.Runtime, r.Agent.Access, r.Agent.Model, r.Agent.Effort = rt, access, model, effort
	dir := t.TempDir()
	return &Job{Run: r, WorkDir: filepath.Join(dir, "work"), StateDir: dir, Prompt: BuildPrompt(r, 0),
		SessionID: session, MCPURL: r.MCPURL}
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
	j := job(t, Claude, AccessWorkspace, "claude-opus-5-5", "high", "")
	inv, err := Build(Claude, "/bin/claude", j)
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
	j = job(t, Claude, AccessChat, "", " ", "sess-1")
	inv, _ = Build(Claude, "/bin/claude", j)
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

	j = job(t, Claude, AccessFull, "", "", "")
	inv, _ = Build(Claude, "/bin/claude", j)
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
		j := job(t, Claude, access, "", "", "")
		j.Skills = skills
		inv, err := Build(Claude, "/bin/claude", j)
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
	j := job(t, Claude, AccessWorkspace, "", "", "")
	j.Skills = filepath.Join(t.TempDir(), "missing")
	inv, _ := Build(Claude, "/bin/claude", j)
	if slices.Contains(inv.Args, "--plugin-dir") {
		t.Errorf("plugin without skills: %q", inv.Args)
	}
}

func TestBuildCodex(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("model = \"x\"\n[mcp_servers.node_repl]\ncommand = \"n\"\n[mcp_servers.node_repl.env]\nA = \"1\"\n[mcp_servers.\"computer-use\"]\nenabled = false\n[mcp_servers.agora]\nurl = \"u\"\n"), 0o600)
	j := job(t, Codex, AccessWorkspace, "gpt-6-sol", "high", "")
	j.CodexHome = home
	inv, err := Build(Codex, "/bin/codex", j)
	if err != nil {
		t.Fatal(err)
	}
	a := inv.Args
	noToken(t, inv, j.Run.Token)
	if a[0] != "exec" || a[1] == "resume" || a[len(a)-1] != j.Prompt.User {
		t.Errorf("args %q", a)
	}
	for flag, want := range map[string]string{"-m": "gpt-6-sol", "-s": "workspace-write", "-C": j.WorkDir, "-o": inv.LastMessage} {
		if v, ok := flagValue(a, flag); !ok || v != want {
			t.Errorf("%s = %q, want %q", flag, v, want)
		}
	}
	for _, want := range []string{
		`model_reasoning_effort="high"`,
		`mcp_servers.agora.url="https://agora.example/mcp"`,
		`mcp_servers.agora.bearer_token_env_var="AGORA_RUN_TOKEN"`,
		`mcp_servers.agora.default_tools_approval_mode="approve"`,
		`mcp_servers.node_repl.enabled=false`,
		`mcp_servers.computer-use.enabled=false`,
	} {
		if !slices.Contains(a, want) {
			t.Errorf("missing -c %s in %q", want, a)
		}
	}
	dev := ""
	for _, s := range a {
		if v, ok := strings.CutPrefix(s, "developer_instructions="); ok {
			dev = v
		}
	}
	var unq string
	if err := json.Unmarshal([]byte(dev), &unq); err != nil || unq != j.Prompt.System {
		t.Errorf("developer_instructions %q (%v)", truncate(dev, 60), err)
	}
	for _, s := range a {
		if strings.Contains(s, "mcp_servers.agora.enabled") {
			t.Error("agora must not be disabled")
		}
	}
	if !slices.Contains(a, "--json") || !slices.Contains(a, "--skip-git-repo-check") {
		t.Errorf("args %q", a)
	}

	j = job(t, Codex, AccessFull, "", "", "thread-9")
	inv, _ = Build(Codex, "/bin/codex", j)
	a = inv.Args
	if a[0] != "exec" || a[1] != "resume" || a[len(a)-2] != "thread-9" || a[len(a)-1] != j.Prompt.User {
		t.Errorf("resume args %q", a)
	}
	if slices.Contains(a, "-m") || slices.Contains(a, "-C") || slices.Contains(a, "-s") || !slices.Contains(a, "--dangerously-bypass-approvals-and-sandbox") {
		t.Errorf("resume args %q", a)
	}
	for _, s := range a {
		if strings.HasPrefix(s, "model_reasoning_effort") {
			t.Error("empty effort produced a flag")
		}
	}

	j = job(t, Codex, AccessChat, "", "", "thread-9")
	inv, _ = Build(Codex, "/bin/codex", j)
	if !slices.Contains(inv.Args, `sandbox_mode="workspace-write"`) {
		t.Errorf("chat resume args %q", inv.Args)
	}
}

func TestBuildOpenCode(t *testing.T) {
	j := job(t, OpenCode, AccessChat, "lmstudio/qwen/qwen3-coder-30b", "high", "ses_1")
	os.MkdirAll(j.StateDir, 0o700)
	inv, err := Build(OpenCode, "/bin/opencode", j)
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
	if len(inv.Env) != 1 || !strings.HasPrefix(inv.Env[0], "OPENCODE_CONFIG_CONTENT=") {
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

	j = job(t, OpenCode, AccessWorkspace, "", "", "")
	os.MkdirAll(j.StateDir, 0o700)
	inv, _ = Build(OpenCode, "/bin/opencode", j)
	if slices.Contains(inv.Args, "-m") || slices.Contains(inv.Args, "--variant") || slices.Contains(inv.Args, "-s") || !slices.Contains(inv.Args, "--auto") {
		t.Errorf("workspace args %q", inv.Args)
	}
}

func TestParseClaude(t *testing.T) {
	r, err := Parse(Claude, []byte(`{"type":"result","subtype":"success","is_error":false,"result":"All good.","session_id":"s-1"}`), nil)
	if err != nil || r.Text != "All good." || r.SessionID != "s-1" || r.Err != "" {
		t.Errorf("%+v %v", r, err)
	}
	r, _ = Parse(Claude, []byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"Credit balance too low","session_id":"s-2"}`), nil)
	if r.Err != "Credit balance too low" || r.Text != "" {
		t.Errorf("%+v", r)
	}
	if _, err := Parse(Claude, []byte("not json"), nil); err == nil {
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
	r, _ := Parse(Codex, []byte(out), &Invocation{})
	if r.SessionID != "01a1-th" || r.Text != "Final answer." || r.Err != "" {
		t.Errorf("%+v", r)
	}
	lm := filepath.Join(t.TempDir(), "last.txt")
	os.WriteFile(lm, []byte("From the file."), 0o600)
	r, _ = Parse(Codex, []byte(out), &Invocation{LastMessage: lm})
	if r.Text != "From the file." {
		t.Errorf("%+v", r)
	}
	r, _ = Parse(Codex, []byte(`{"type":"thread.started","thread_id":"t"}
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
	r, _ := Parse(OpenCode, []byte(out), nil)
	if r.SessionID != "ses_A" || r.Text != "pong" || r.Err != "" {
		t.Errorf("%+v", r)
	}
	r, _ = Parse(OpenCode, []byte(`{"type":"error","sessionID":"ses_B","error":{"name":"ProviderModelNotFoundError","data":{"message":"no such model"}}}`), nil)
	if r.Err != "no such model" || r.SessionID != "ses_B" {
		t.Errorf("%+v", r)
	}
}
