package runner

import (
	"strings"

	"github.com/Kolonnade/Karyatid/usage"
)

// What the long-lived Codex adapter (0172, runtime/codex.go) reuses from
// the one-shot Codex runs, so its threads get the same settings as a
// codex exec run's profile (codexProfile): the app server's thread/start
// takes config.toml's keys as a JSON object instead of a profile file.

// CodexUserMCPServers lists the MCP servers in the user's Codex config
// (codexHome/config.toml), which kolo switches off: an agent gets Agora's
// tools only.
func CodexUserMCPServers(codexHome string) []string { return codexUserMCPServers(codexHome) }

// CodexThread is a job's settings for the Codex app server's thread/start
// and thread/resume.
type CodexThread struct {
	// Sandbox is the thread's sandbox mode: "danger-full-access" under
	// kolo's outer sandbox (Codex's Seatbelt can't nest) or at full access,
	// else "workspace-write", as one-shot runs choose.
	Sandbox string
	// Config is the thread's config overrides (config.toml's keys): the
	// effort, the compaction limit, the workspace-write roots and network,
	// Agora's MCP server with the bearer in TokenEnv, the user's MCP
	// servers and ChatGPT apps (codex_apps) off. The system prompt is not
	// in it: thread/start takes it as developerInstructions.
	Config map[string]any
}

// CodexThreadSettings is what codexProfile writes for a one-shot run, as
// the app server wants it, plus the built-in codex_apps server off
// (features.apps), which one-shot runs leave on.
func CodexThreadSettings(j *Job) CodexThread {
	cfg := map[string]any{}
	if e := strings.TrimSpace(j.Run.Agent.Effort); e != "" {
		cfg["model_reasoning_effort"] = e
	}
	if j.Compact > 0 {
		cfg["model_auto_compact_token_limit"] = j.Compact
	}
	t := CodexThread{Sandbox: "danger-full-access", Config: cfg}
	if !(j.Outer || j.Run.access() == AccessFull) {
		t.Sandbox = "workspace-write"
		ww := map[string]any{}
		if extra := j.extraDirs(); len(extra) > 0 {
			ww["writable_roots"] = extra
		}
		if j.CodexNetwork {
			ww["network_access"] = true
		}
		if len(ww) > 0 {
			cfg["sandbox_workspace_write"] = ww
		}
	}
	servers := map[string]any{"agora": map[string]any{
		"url": j.MCPURL, "bearer_token_env_var": TokenEnv,
		// Nobody answers approvals; Agora's own tools are pre-approved.
		"default_tools_approval_mode": "approve",
	}}
	for _, s := range codexUserMCPServers(j.CodexHome) {
		servers[s] = map[string]any{"enabled": false}
	}
	cfg["mcp_servers"] = servers
	// ChatGPT apps (the built-in codex_apps MCP server) start with every
	// thread otherwise (0168).
	cfg["features"] = map[string]any{"apps": false}
	return t
}

// CodexPriced fills in what the Codex app server's usage leaves out, as
// for one-shot runs: the model (the agent's, else the session's), the cost
// at the price table's prices and the cost kind.
func CodexPriced(u *usage.Usage, model, codexHome string, env []string, threadID string) {
	usage.CodexPriced(u, model, codexHome, env, threadID)
}
