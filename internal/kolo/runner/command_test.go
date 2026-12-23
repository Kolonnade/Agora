package runner

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/runtime"
)

// The command lines come from Karyatid, which tests them. The tests here
// and in the other files check what Agora depends on in them.

// job is a run's job as the runner builds it.
func job(t *testing.T, rt, access, model, effort, session string) *runtime.Job {
	t.Helper()
	r := sampleRun()
	dir := t.TempDir()
	p := BuildPrompt(r, 0)
	return newJob(runtime.Job{ID: r.ID, OpenCodeVersion: "1.19.5", Model: model, Effort: effort, Access: access, System: p.System, Prompt: p.User,
		WorkDir: filepath.Join(dir, "work"), StateDir: dir, SessionID: session, MCPURL: r.MCPURL, MCPSecret: r.Token,
		UnsandboxedShell: true, CodexEnvHome: filepath.Join(dir, "codex-home")})
}

func build(t *testing.T, rt string, j *runtime.Job) *runtime.Invocation {
	t.Helper()
	inv, err := runtime.Build(rt, "/bin/"+rt, j)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// flagValue returns the value after flag, or "" and false.
func flagValue(args []string, flag string) (string, bool) {
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

// codexProfileOf reads the profile a Codex invocation names with -p.
func codexProfileOf(t *testing.T, j *runtime.Job, inv *runtime.Invocation) string {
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

// ownMCPServers are the owner's own MCP servers that a run of rt with j's
// folders turns off, for the smoke tests.
func ownMCPServers(t *testing.T, rt string, j runtime.Job) []string {
	t.Helper()
	dir := t.TempDir()
	j.Access, j.MCPURL, j.StateDir, j.CodexEnvHome = AccessChat, "https://agora.example/mcp", filepath.Join(dir, "state"), filepath.Join(dir, "codex")
	nj := newJob(j)
	inv := build(t, rt, nj)
	text, re := strings.Join(inv.Env, "\n"), regexp.MustCompile(`"([^"]+)":\{"enabled":false\}`)
	if rt == cli.Codex {
		text, re = codexProfileOf(t, nj, inv), regexp.MustCompile(`\[mcp_servers\.([^\]]+)\]\nenabled = false`)
	}
	var out []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		out = append(out, strings.Trim(m[1], `"`))
	}
	return out
}

func TestOwnMCPServersHelper(t *testing.T) {
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "config.toml"), []byte("[mcp_servers.node_repl]\ncommand = \"n\"\n[mcp_servers.\"computer-use\"]\ncommand = \"c\"\n[mcp_servers.agora]\nurl = \"u\"\n"), 0o600)
	if got := ownMCPServers(t, cli.Codex, runtime.Job{WorkDir: t.TempDir(), CodexHome: home}); !slices.Equal(got, []string{"node_repl", "computer-use"}) {
		t.Errorf("Codex: %q", got)
	}
	os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o700)
	os.WriteFile(filepath.Join(home, ".config", "opencode", "opencode.json"), []byte(`{"mcp":{"mine":{"type":"local","command":["x"]},"agora":{"type":"remote","url":"u"}}}`), 0o600)
	if got := ownMCPServers(t, cli.OpenCode, runtime.Job{OpenCodeVersion: "1.19.5", WorkDir: t.TempDir(), Home: home}); !slices.Equal(got, []string{"mine"}) {
		t.Errorf("OpenCode: %q", got)
	}
}
