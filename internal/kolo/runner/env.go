package runner

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// envBase are passed to every CLI: what a shell and a login (Keychain, OAuth
// files under $HOME) need, and nothing secret.
var envBase = []string{
	"HOME", "USER", "LOGNAME", "SHELL", "PATH", "TMPDIR", "TERM", "TZ", "LANG",
	"__CF_USER_TEXT_ENCODING",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
}

// envBasePrefix are passed to every CLI by prefix.
var envBasePrefix = []string{"LC_", "XDG_"}

// envRuntime are what each CLI needs to reach its model provider: its own
// settings and credentials, and nothing for the other CLIs. Names ending in
// "_" are prefixes.
var envRuntime = map[string][]string{
	Claude:   {"ANTHROPIC_", "CLAUDE_CODE_", "CLAUDE_CONFIG_DIR", "DISABLE_TELEMETRY", "DISABLE_AUTOUPDATER"},
	Codex:    {"OPENAI_", "CODEX_HOME", "CODEX_SANDBOX_", "AZURE_OPENAI_"},
	OpenCode: {"OPENCODE_", "OPENROUTER_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "LMSTUDIO_", "LM_STUDIO_", "OLLAMA_HOST"},
}

// Cloud credentials Claude Code needs only when it is set up to use Bedrock
// or Vertex (CLAUDE_CODE_USE_BEDROCK / CLAUDE_CODE_USE_VERTEX).
var (
	envBedrock = []string{"AWS_"}
	envVertex  = []string{"GOOGLE_", "GCLOUD_", "CLOUDSDK_", "CLOUD_ML_REGION", "VERTEX_"}
)

// envDrop are never passed through: the runner's own key and profile, and
// what the runner sets itself. OPENCODE_PERMISSION would be merged over
// the permissions kolo gives an OpenCode run (0186).
var envDrop = []string{"AGORA_KEY", "AGORA_URL", "KOLO_PROFILE", "OPENCODE_CONFIG_CONTENT", "OPENCODE_PERMISSION", TokenEnv}

// envSession are the variables an interactive agent session sets for what
// it starts: Claude Code's cross-session messaging socket and token, its
// session and process ids, and Codex's and OpenCode's equivalents. A runner
// started from inside such a session inherits them; passing them on would
// let a hosted run, fed untrusted room messages, message the person's own
// sessions (0059). They are never passed, whatever --env, --pass-env or
// --agent-env say. Names ending in "_" are prefixes.
var envSession = []string{
	"CLAUDE_CODE_MESSAGING_", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_", "CLAUDE_CODE_SESSION_ATTENDED",
	"CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_EXECPATH", "CLAUDECODE", "CLAUDE_PID",
	"CODEX_SESSION_ID", "CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID",
	"OPENCODE", "OPENCODE_PID", "OPENCODE_SERVER_",
}

// SessionVar reports whether name is a variable an interactive Claude Code,
// Codex or OpenCode session sets for its children (see envSession).
func SessionVar(name string) bool { return matchAny(name, envSession) }

// SessionVars lists the names in environ that SessionVar matches, sorted.
func SessionVars(environ []string) []string {
	var out []string
	for _, kv := range environ {
		if k, _, _ := strings.Cut(kv, "="); SessionVar(k) && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

var secretNameRE = regexp.MustCompile(`(?i)(KEY|TOKEN|SECRET|PASSW|PWD|CREDENTIAL|AUTH|COOKIE|SESSION|PRIVATE|CERT)`)

// secretPrefixes are variables that grant access to other systems even
// when their names look harmless (AWS_PROFILE, GITHUB_*, SSH_AUTH_SOCK).
var secretPrefixes = []string{"AWS_", "GITHUB_", "GH_", "GITLAB_", "GOOGLE_", "GCLOUD_", "AZURE_", "SSH_", "GPG_", "NPM_", "DOCKER_", "KUBE", "VAULT_", "DATABASE_", "PG", "MYSQL_", "REDIS_", "STRIPE_", "SLACK_"}

// SecretName reports whether an environment variable's name suggests it
// grants access to something: such variables pass to a CLI only with
// --pass-env, and only for agents with full access.
func SecretName(name string) bool {
	if secretNameRE.MatchString(name) {
		return true
	}
	for _, p := range secretPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// EnvOptions says which variables a CLI gets.
type EnvOptions struct {
	// Runtime picks the provider variables; "" means every runtime's (for
	// detecting the CLIs, which runs no agent).
	Runtime string
	// Extra are non-secret names from --env, passed to every run.
	Extra []string
	// Pass are names from --pass-env, passed only when Full is set.
	Pass []string
	Full bool
	// Agent are names from --agent-env and --agent-secret-env for this
	// run's agent, already checked by AgentEnvFor.
	Agent []string
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CheckAgentEnv vets a name for --agent-env (secret false) or
// --agent-secret-env (secret true). Names that look secret need the second.
// The runner's own key and the run token can never be passed.
func CheckAgentEnv(name string, secret bool) error {
	switch {
	case !envNameRE.MatchString(name):
		return fmt.Errorf("%q is not an environment variable name", name)
	case slices.Contains(envDrop, name):
		return fmt.Errorf("%s is kolo's own and is never passed to agents", name)
	case SessionVar(name):
		return fmt.Errorf("%s belongs to an interactive agent session and is never passed to agents", name)
	case !secret && secretNameRE.MatchString(name):
		return fmt.Errorf("%s looks like a secret; pass it with --agent-secret-env if this agent really needs it", name)
	}
	return nil
}

func matchAny(k string, names []string) bool {
	for _, n := range names {
		if strings.HasSuffix(n, "_") && strings.HasPrefix(k, n) || k == n {
			return true
		}
	}
	return false
}

// CleanEnv filters environ down to what a CLI needs. Everything else,
// including AGORA_KEY, cloud and Git credentials, SSH agents, other
// tools' API keys and a parent agent session's variables, is dropped.
func CleanEnv(environ []string, o EnvOptions) []string {
	allow := slices.Clone(envBase)
	for _, p := range envBasePrefix {
		allow = append(allow, p)
	}
	rts := AllRuntimes
	if o.Runtime != "" {
		rts = []string{o.Runtime}
	}
	for _, rt := range rts {
		allow = append(allow, envRuntime[rt]...)
	}
	if slices.Contains(rts, Claude) {
		for _, kv := range environ {
			if v, ok := strings.CutPrefix(kv, "CLAUDE_CODE_USE_BEDROCK="); ok && truthy(v) {
				allow = append(allow, envBedrock...)
			}
			if v, ok := strings.CutPrefix(kv, "CLAUDE_CODE_USE_VERTEX="); ok && truthy(v) {
				allow = append(allow, envVertex...)
			}
		}
	}
	for _, n := range o.Extra {
		if !SecretName(n) {
			allow = append(allow, n)
		}
	}
	if o.Full {
		allow = append(allow, o.Pass...)
	}
	for _, n := range o.Agent {
		if !slices.Contains(envDrop, n) {
			allow = append(allow, n)
		}
	}
	var out []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || slices.Contains(envDrop, k) || SessionVar(k) {
			continue
		}
		if matchAny(k, allow) {
			out = append(out, kv)
		}
	}
	return out
}

func truthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}
