package runner

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/Kolonnade/Karyatid/codexhome"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/guard"
	"github.com/Kolonnade/Karyatid/redact"
)

// Agora's names for Karyatid (0200). The library that confines, scrubs and
// redacts knows no app's names, so each call that needs Agora's would lose
// them silently if it forgot to pass them. They are listed here once, and
// kolo uses the functions below, never the library's own of the same name:
// TestOnlyAgoraGoCallsKaryatidBare fails when another file does.

var (
	// agoraEnv are kolo's own variables, never passed to an agent: the
	// runner's key and server, the profile that names them, and a parent
	// run's token. No flag can grant them.
	agoraEnv = []string{"AGORA_KEY", "AGORA_URL", "KOLO_PROFILE", TokenEnv}
	// agoraHome are home-relative paths always denied to agents: kolo's
	// configuration, which holds keys.
	agoraHome = []string{".config/kolo"}
	// agoraProtect are never writable in a shared workspace: the broker's
	// repository scripts (0022) and a session's actions (0035). Scripts are
	// approved by hash, and actions run in a person's own session when
	// called from a room; agents can change neither.
	agoraProtect = []string{"**/.agora", "**/.agora/**"}
	// redactor also knows Agora's own keys and run tokens.
	redactor = redact.New(redact.Pattern{Kind: "Agora key", RE: regexp.MustCompile(`\bagora_[A-Za-z0-9]{16,}\b`)})
	// codexSweep are the Codex profiles a crashed run leaves in the mirror
	// of CODEX_HOME.
	codexSweep = []string{"kolo-run-*.config.toml"}
)

// CleanEnv filters environ down to what a CLI needs (confine.CleanEnv),
// without kolo's own variables.
func CleanEnv(environ []string, o confine.EnvOptions) []string {
	o.Drop = append(slices.Clone(o.Drop), agoraEnv...)
	return confine.CleanEnv(environ, o)
}

// CheckAgentEnv vets a name for --agent-env (secret false) or
// --agent-secret-env (secret true). kolo's own variables can never be
// granted.
func CheckAgentEnv(name string, secret bool) error {
	return confine.CheckAgentEnv(name, secret, agoraEnv...)
}

// neverPassed reports whether name is a variable no agent and no broker
// command may get, however it is configured.
func neverPassed(name string) bool { return CheckAgentEnv(name, true) != nil }

// AlwaysDeny are the home-relative paths no agent may read or write.
func AlwaysDeny() []string { return append(confine.AlwaysDeny(), agoraHome...) }

// WriteProtected are the workspace globs an agent may read but not write.
func WriteProtected() []string { return append(confine.WriteProtected(), agoraProtect...) }

// NewJail is j with kolo's own folder denied.
func NewJail(j confine.Jail) *confine.Jail {
	j.DenyHome = withAll(j.DenyHome, agoraHome)
	return &j
}

// NewSandbox is s with kolo's own folder denied and .agora write-protected.
// A prebuilt policy gets the denied folder too, so one from a runner that
// left it out (a runner older than this host) still closes it.
func NewSandbox(s confine.Sandbox) *confine.Sandbox {
	s.DenyHome = withAll(s.DenyHome, agoraHome)
	s.Protect = withAll(s.Protect, agoraProtect)
	if s.Prebuilt != nil {
		s.Prebuilt = NewJail(*s.Prebuilt)
	}
	return &s
}

// withAll is have and those of add it lacks, in a new slice.
func withAll(have, add []string) []string {
	out := slices.Clone(have)
	for _, a := range add {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// Redact replaces obvious secrets in s, Agora's keys among them, with
// [redacted]. It returns the new text and the kinds found (for the log;
// never the values).
func Redact(s string) (string, []string) { return redactor.Redact(s) }

// newLoopGuard watches a run's tool calls. Agora's agora_call takes the real
// tool's name as an argument, so a failure streak is counted by that name.
func newLoopGuard(rt string) *guard.Loop {
	g := guard.NewLoop(rt)
	g.Describe = func(tool string, input json.RawMessage) string {
		if !strings.HasSuffix(strings.ToLower(tool), "agora_call") {
			return tool
		}
		var in struct {
			Tool string `json:"tool"`
		}
		if json.Unmarshal(input, &in) != nil || in.Tool == "" {
			return tool
		}
		return tool + " " + in.Tool
	}
	return g
}

// CodexMirror is the runner's mirror dir of the user's CODEX_HOME real.
func CodexMirror(real, dir string) codexhome.Mirror {
	return codexhome.Mirror{Real: real, Dir: dir, Sweep: codexSweep}
}
