package runner

import (
	"slices"
	"strings"
)

// envKeep are the variables passed through to the CLIs as they are: what a
// shell, a login (Keychain, OAuth files under $HOME) and the CLIs' own
// provider settings need. Everything else, including AGORA_KEY and the
// runner's other secrets, is dropped.
var envKeep = []string{
	"HOME", "USER", "LOGNAME", "SHELL", "PATH", "TMPDIR", "TERM", "TZ", "LANG",
	"SSH_AUTH_SOCK", "__CF_USER_TEXT_ENCODING",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"CODEX_HOME", "CLAUDE_CONFIG_DIR", "OPENROUTER_API_KEY",
}

// envKeepPrefix are passed through by prefix.
var envKeepPrefix = []string{"LC_", "XDG_", "ANTHROPIC_", "CLAUDE_CODE_", "OPENAI_", "OPENCODE_", "AWS_", "GOOGLE_", "VERTEX_", "AZURE_"}

// envDrop are never passed through, even when a prefix matches.
var envDrop = []string{"AGORA_KEY", "AGORA_URL", "KOLO_PROFILE", "OPENCODE_CONFIG_CONTENT", TokenEnv}

// CleanEnv filters environ down to what the CLIs need, plus the names in
// extra (from --env).
func CleanEnv(environ, extra []string) []string {
	var out []string
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || slices.Contains(envDrop, k) {
			continue
		}
		keep := slices.Contains(envKeep, k) || slices.Contains(extra, k)
		for _, p := range envKeepPrefix {
			if strings.HasPrefix(k, p) {
				keep = true
			}
		}
		if keep {
			out = append(out, kv)
		}
	}
	return out
}
