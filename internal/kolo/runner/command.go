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
}

// Result is what a CLI run produced.
type Result struct {
	Text      string
	SessionID string
	// Err is an error the CLI reported in its output.
	Err string
}

// Claude Code tools per access level.
var (
	claudeChatTools      = []string{"Read", "Write", "Edit", "Glob", "Grep"}
	claudeWorkspaceTools = []string{"Read", "Write", "Edit", "Glob", "Grep", "Bash", "WebFetch", "WebSearch"}
)

// claudeSandbox turns on Claude Code's Bash sandbox (writes confined to the
// working directory, network limited), with no escape hatch.
const claudeSandbox = `{"sandbox":{"enabled":true,"autoAllowBashIfSandboxed":true,"allowUnsandboxedCommands":false,"failIfUnavailable":true}}`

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

func mcpJSON(url string) string {
	b, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"agora": map[string]any{
		"type": "http", "url": url,
		"headers": map[string]string{"Authorization": "Bearer ${" + TokenEnv + "}"},
	}}})
	return string(b)
}

func buildClaude(bin string, j *Job) (*Invocation, error) {
	inv := &Invocation{Bin: bin, Dir: j.WorkDir}
	a := []string{"-p", j.Prompt.User, "--output-format", "json"}
	if m := strings.TrimSpace(j.Run.Agent.Model); m != "" {
		a = append(a, "--model", m)
	}
	if e := strings.TrimSpace(j.Run.Agent.Effort); e != "" {
		a = append(a, "--effort", e)
	}
	if j.SessionID != "" {
		a = append(a, "--resume", j.SessionID)
	}
	// The MCP config names the token by variable; Claude Code expands it.
	a = append(a, "--strict-mcp-config", "--mcp-config", mcpJSON(j.MCPURL))
	if j.Prompt.System != "" {
		a = append(a, "--append-system-prompt", j.Prompt.System)
	}
	switch j.Run.access() {
	case AccessChat:
		a = append(a, "--restricted",
			"--tools", strings.Join(claudeChatTools, ","),
			"--allowedTools", strings.Join(append(slices.Clone(claudeChatTools), "mcp__agora"), ","),
			"--permission-mode", "dontAsk", "--permission-prompts", "none")
	case AccessWorkspace:
		a = append(a, "--restricted",
			"--tools", strings.Join(claudeWorkspaceTools, ","),
			"--allowedTools", strings.Join(append(slices.Clone(claudeWorkspaceTools), "mcp__agora"), ","),
			"--settings", claudeSandbox,
			"--permission-mode", "dontAsk", "--permission-prompts", "none")
	case AccessFull:
		a = append(a, "--dangerously-skip-permissions")
	}
	if j.Run.access() != AccessFull {
		// Keep Claude Code's own provider credentials out of the shell
		// commands it runs.
		inv.Env = append(inv.Env, "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1")
	}
	inv.Args = a
	return inv, nil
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

func buildCodex(bin string, j *Job) (*Invocation, error) {
	inv := &Invocation{Bin: bin, Dir: j.WorkDir, LastMessage: filepath.Join(j.StateDir, "last-message.txt")}
	var a []string
	if j.SessionID != "" {
		a = append(a, "exec", "resume")
	} else {
		a = append(a, "exec")
	}
	a = append(a, "--json", "--skip-git-repo-check", "-o", inv.LastMessage)
	if j.SessionID == "" {
		a = append(a, "-C", j.WorkDir)
	}
	if m := strings.TrimSpace(j.Run.Agent.Model); m != "" {
		a = append(a, "-m", m)
	}
	if e := strings.TrimSpace(j.Run.Agent.Effort); e != "" {
		a = append(a, "-c", "model_reasoning_effort="+tomlString(e))
	}
	a = append(a,
		"-c", "mcp_servers.agora.url="+tomlString(j.MCPURL),
		"-c", "mcp_servers.agora.bearer_token_env_var="+tomlString(TokenEnv))
	for _, s := range codexUserMCPServers(j.CodexHome) {
		a = append(a, "-c", "mcp_servers."+s+".enabled=false")
	}
	if j.Prompt.System != "" {
		a = append(a, "-c", "developer_instructions="+tomlString(j.Prompt.System))
	}
	switch j.Run.access() {
	case AccessChat, AccessWorkspace:
		// Codex cannot turn its shell off; chat gets the same sandbox
		// (writes only in the work directory, no network).
		if j.SessionID == "" {
			a = append(a, "-s", "workspace-write")
		} else {
			a = append(a, "-c", `sandbox_mode="workspace-write"`)
		}
	case AccessFull:
		a = append(a, "--dangerously-bypass-approvals-and-sandbox")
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
	inv := &Invocation{Bin: bin, Dir: j.WorkDir}
	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"mcp": map[string]any{"agora": map[string]any{
			"type": "remote", "url": j.MCPURL, "enabled": true,
			"headers": map[string]string{"Authorization": "Bearer {env:" + TokenEnv + "}"},
		}},
	}
	if j.Prompt.System != "" {
		p := filepath.Join(j.StateDir, "instructions.md")
		if err := os.WriteFile(p, []byte(j.Prompt.System+"\n"), 0o600); err != nil {
			return nil, err
		}
		cfg["instructions"] = []string{p}
	}
	a := []string{"run", "--format", "json", "--dir", j.WorkDir}
	switch j.Run.access() {
	case AccessChat:
		cfg["permission"] = map[string]any{"edit": "allow", "bash": "deny", "webfetch": "deny", "external_directory": "deny"}
	case AccessWorkspace:
		// OpenCode has no sandbox: shell commands are allowed, files
		// outside the work directory are not.
		cfg["permission"] = map[string]any{"edit": "allow", "bash": "allow", "webfetch": "allow", "external_directory": "deny"}
		a = append(a, "--auto")
	case AccessFull:
		cfg["permission"] = map[string]any{"edit": "allow", "bash": "allow", "webfetch": "allow", "external_directory": "allow"}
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
	inv.Args = a
	return inv, nil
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
	consider := func(m map[string]json.RawMessage) {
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
	if res == nil {
		return Result{}, errors.New("claude printed no result")
	}
	return *res, nil
}

func parseCodex(out []byte, inv *Invocation) (Result, error) {
	var r Result
	var lastMsg string
	jsonLines(out, func(m map[string]json.RawMessage) {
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
	return r, nil
}

func parseOpenCode(out []byte) (Result, error) {
	var r Result
	// The final answer is the text of the last assistant message.
	var lastMsgID string
	texts := map[string][]string{}
	jsonLines(out, func(m map[string]json.RawMessage) {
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
	return r, nil
}
