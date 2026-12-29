package runner

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	agentrt "github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

func TestScanWorkspace(t *testing.T) {
	ws := t.TempDir()
	for _, p := range []string{"app/.env", "app/main.go", "app/certs/server.pem", "AWS/Secrets.md", "app/node_modules/x/.env", "app/service-account-prod.json", "app/my_secret_notes.txt"} {
		os.MkdirAll(filepath.Join(ws, filepath.Dir(p)), 0o700)
		os.WriteFile(filepath.Join(ws, p), []byte("x"), 0o600)
	}
	res := ScanWorkspace(ws, confine.DenyPatterns(ws, "/nohome", confine.DefaultWorkspaceDeny()), 6, 1000, time.Second)
	rel := func(ps []string) []string {
		var out []string
		for _, p := range ps {
			r, _ := filepath.Rel(ws, p)
			out = append(out, r)
		}
		return out
	}
	if d := rel(res.Denied); !slices.Equal(d, []string{"AWS/Secrets.md", "app/.env", "app/certs/server.pem"}) {
		t.Errorf("denied %q", d)
	}
	if u := rel(res.Uncovered); !slices.Equal(u, []string{"app/my_secret_notes.txt", "app/service-account-prod.json"}) {
		t.Errorf("uncovered %q", u)
	}
}

func testJail(home, ws, scratch string) *confine.Jail {
	return NewJail(confine.Jail{
		Home: home, RW: []string{ws, scratch, filepath.Join(home, ".claude")}, RO: []string{filepath.Join(home, ".gitconfig")},
		RWPatterns: []string{"^" + regexp.QuoteMeta(filepath.Join(home, ".claude.json")) + `\..*$`},
		ROFiles:    []string{filepath.Join(home, "Library/Keychains/login.keychain-db")},
		Deny:       confine.DenyPatterns(ws, home, append(confine.DefaultWorkspaceDeny(), "AWS/**")),
		NoWrite:    confine.DenyPatterns(ws, home, WriteProtected()),
	})
}

func TestSeatbeltProfile(t *testing.T) {
	j := testJail("/Users/b", "/Users/b/Developer", "/Users/b/.local/share/agora-runner/elliot/studio")
	j.ProxyPort = 4321
	p := j.Seatbelt()
	order := []string{
		"(allow default)",
		`(deny file-read* file-write* (subpath "/Users/b"))`,
		`(allow file-read-metadata (subpath "/Users/b"))`,
		`(allow file-read* (subpath "/Users/b/.gitconfig"))`,
		`(allow file-read* file-write* (subpath "/Users/b/Developer"))`,
		`(deny file-read* file-write* (subpath "/Users/b/.ssh"))`,
		`(deny file-write* (regex #"^/[uU][sS][eE][rR][sS]/`,
		`(deny file-read* file-write* (regex #"^/[uU][sS][eE][rR][sS]/`,
		`(allow file-read* (literal "/Users/b/Library/Keychains/login.keychain-db"))`,
		"(deny network-outbound)",
		`(allow network-outbound (remote tcp "localhost:*"))`,
		`(allow network-outbound (remote udp "localhost:*"))`,
	}
	last := -1
	for _, s := range order {
		i := strings.Index(p, s)
		if i < 0 || i < last {
			t.Fatalf("profile lacks %q in order:\n%s", s, p)
		}
		last = i
	}
	j.ProxyPort = 0
	if p := j.Seatbelt(); strings.Contains(p, "(deny network-outbound)") || strings.Contains(p, "(allow network-outbound (remote tcp") {
		t.Error("no proxy: the network is not restricted")
	}
}

// TestSeatbeltEnforces applies a generated profile with sandbox-exec, with
// a temporary folder standing in for the home folder.
func TestSeatbeltEnforces(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := confine.OuterSandbox(context.Background()); err != nil {
		t.Skipf("no Seatbelt here: %v", err)
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	ws, scratch := filepath.Join(home, "Developer"), filepath.Join(home, "runner", "scratch")
	files := map[string]string{
		"Developer/app/main.go": "ok", "Developer/app/.env": "S", "Developer/AWS/Secrets.md": "S", "Developer/app/.git/config": "[core]",
		"Documents/private.txt": "S", ".ssh/id_rsa": "S", ".gitconfig": "[user]", "runner/other-agent/notes.txt": "S",
	}
	for p, b := range files {
		os.MkdirAll(filepath.Join(home, filepath.Dir(p)), 0o700)
		os.WriteFile(filepath.Join(home, p), []byte(b), 0o600)
	}
	os.MkdirAll(scratch, 0o700)
	j := testJail(home, ws, scratch)
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	j.ProxyPort = ln.Addr().(*net.TCPAddr).Port
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"cat Developer/app/main.go", true},
		{"cat .gitconfig", true},
		{"echo x > Developer/app/new.txt", true},
		{"echo x > runner/scratch/out.txt", true},
		{"mkdir -p Developer/app/.git/objects/ab && echo x > Developer/app/.git/objects/ab/cd", true},
		{"cat Developer/app/.env", false},
		{"cat Developer/AWS/Secrets.md", false},
		{"cat Documents/private.txt", false},
		{"ls Documents", false},
		{"cat .ssh/id_rsa", false},
		{"cat runner/other-agent/notes.txt", false},
		{"echo x > Documents/new.txt", false},
		{"echo x >> Developer/app/.git/config", false},
		{"mkdir -p Developer/app/.git/hooks && echo x > Developer/app/.git/hooks/pre-commit", false},
		{"cat Developer/app/.git/config", true},
		{"/usr/bin/nc -z -w 2 127.0.0.1 " + itoa(j.ProxyPort), true},
		{"/usr/bin/nc -z -w 2 1.1.1.1 443", false},
	} {
		cmd := exec.Command(confine.SandboxExec, "-p", j.Seatbelt(), "/bin/sh", "-c", c.cmd)
		cmd.Dir = home
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.want {
			t.Errorf("%q: allowed=%v, want %v (%s)", c.cmd, err == nil, c.want, strings.TrimSpace(string(out)))
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestBwrapArgs(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	ws := filepath.Join(home, "Developer")
	os.MkdirAll(filepath.Join(ws, "app"), 0o700)
	os.WriteFile(filepath.Join(ws, "app", ".env"), []byte("S"), 0o600)
	j := testJail(home, ws, filepath.Join(home, "missing"))
	denied := confine.ScanDenied(ws, j.Deny, 8, 1000, time.Second)
	a := strings.Join(j.Bwrap(denied), " ")
	for _, want := range []string{"--tmpfs / ", "--tmpfs " + home, "--bind " + ws + " " + ws, "--ro-bind /dev/null " + filepath.Join(ws, "app", ".env")} {
		if !strings.Contains(a, want) {
			t.Errorf("bwrap args lack %q: %s", want, a)
		}
	}
	if strings.Contains(a, "missing") {
		t.Error("missing paths are not bound")
	}
}

func shared(t *testing.T, rt, access string, outer bool) *agentrt.Job {
	j := job(t, rt, access, "", "", "")
	os.MkdirAll(j.StateDir, 0o700)
	j.Scratch = filepath.Join(j.StateDir, "scratch")
	j.WorkDir, j.Home = "/Users/b/Developer", t.TempDir()
	j.Deny = confine.DenyPatterns(j.WorkDir, "/Users/b", confine.DefaultWorkspaceDeny())
	j.Outer = outer
	j.NetHosts = []string{"api.anthropic.com", "github.com"}
	return j
}

func TestBuildWithWorkspace(t *testing.T) {
	// Claude under the outer sandbox: scratch added, deny rules, no inner sandbox.
	j := shared(t, cli.Claude, AccessWorkspace, true)
	inv, _ := agentrt.Build(cli.Claude, "/bin/cli", j)
	if inv.Dir != j.WorkDir {
		t.Errorf("dir %s", inv.Dir)
	}
	if v, _ := flagValue(inv.Args, "--add-dir"); v != j.Scratch {
		t.Errorf("--add-dir %q", v)
	}
	v, _ := flagValue(inv.Args, "--settings")
	var set struct {
		Permissions struct {
			Deny                  []string `json:"deny"`
			AdditionalDirectories []string `json:"additionalDirectories"`
		} `json:"permissions"`
		Sandbox *struct {
			Filesystem map[string][]string `json:"filesystem"`
			Network    map[string][]string `json:"network"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal([]byte(v), &set); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(set.Permissions.Deny, "Read(//Users/b/Developer/**/.env*)") || !slices.Contains(set.Permissions.Deny, "Edit(//Users/b/Developer/**/.env*)") {
		t.Errorf("deny %q", set.Permissions.Deny)
	}
	if set.Sandbox != nil {
		t.Error("the inner sandbox cannot nest inside the outer one")
	}
	// Without the outer sandbox, Claude's own sandbox carries the policy.
	j = shared(t, cli.Claude, AccessWorkspace, false)
	inv, _ = agentrt.Build(cli.Claude, "/bin/cli", j)
	v, _ = flagValue(inv.Args, "--settings")
	set.Sandbox = nil
	json.Unmarshal([]byte(v), &set)
	if set.Sandbox == nil || !slices.Contains(set.Sandbox.Filesystem["allowWrite"], j.Scratch) || !slices.Contains(set.Sandbox.Filesystem["denyRead"], "~/.ssh") || !slices.Contains(set.Sandbox.Filesystem["denyRead"], "~/.config/kolo") ||
		!slices.Equal(set.Sandbox.Network["allowedDomains"], j.NetHosts) {
		t.Errorf("inner sandbox %+v", set.Sandbox)
	}

	// Codex: the outer sandbox replaces Codex's own.
	j = shared(t, cli.Codex, AccessWorkspace, true)
	inv, _ = agentrt.Build(cli.Codex, "/bin/cli", j)
	if v, _ := flagValue(inv.Args, "-C"); v != j.WorkDir || !slices.Contains(inv.Args, "--dangerously-bypass-approvals-and-sandbox") || slices.Contains(inv.Args, "-s") {
		t.Errorf("codex outer %q", inv.Args)
	}
	j = shared(t, cli.Codex, AccessWorkspace, false)
	j.CodexNetwork = true
	inv, _ = agentrt.Build(cli.Codex, "/bin/cli", j)
	if prof := codexProfileOf(t, j, inv); !strings.Contains(prof, "\n[sandbox_workspace_write]\nwritable_roots = [\""+j.Scratch+"\"]\nnetwork_access = true\n") ||
		slices.Contains(inv.Args, "--dangerously-bypass-approvals-and-sandbox") {
		t.Errorf("codex inner %q %s", inv.Args, prof)
	}

	// OpenCode: only the scratch directory outside the workspace; denied globs.
	j = shared(t, cli.OpenCode, AccessWorkspace, true)
	j.OpenCodeVersion = "1.19.5"
	inv, _ = agentrt.Build(cli.OpenCode, "/bin/cli", j)
	var cfg struct {
		Permission map[string]json.RawMessage `json:"permission"`
	}
	json.Unmarshal([]byte(strings.TrimPrefix(inv.Env[0], "OPENCODE_CONFIG_CONTENT=")), &cfg)
	var ext, read map[string]string
	json.Unmarshal(cfg.Permission["external_directory"], &ext)
	json.Unmarshal(cfg.Permission["read"], &read)
	if ext["*"] != "deny" || ext[j.Scratch+"/**"] != "allow" || read["/Users/b/Developer/**/.env*"] != "deny" || read["*"] != "allow" {
		t.Errorf("opencode permissions ext=%v read=%v", ext, read)
	}
	if v, _ := flagValue(inv.Args, "--dir"); v != j.WorkDir {
		t.Errorf("--dir %q", v)
	}
}

func TestPolicyOuterKeepsOpenCodeShell(t *testing.T) {
	r := sampleRun()
	r.Agent.Runtime, r.Agent.Access = cli.OpenCode, AccessWorkspace
	if notes := (Policy{Outer: true}).Decide(r); r.access() != AccessWorkspace || len(notes) != 0 {
		t.Errorf("%s %q", r.access(), notes)
	}
}

func TestPromptWorkspace(t *testing.T) {
	r := sampleRun()
	r.ws = &Workspace{Dir: "/Users/b/Developer", Shared: true, Scratch: "/Users/b/.local/share/agora-runner/elliot/studio", Outbox: "/Users/b/.local/share/agora-runner/elliot/studio/outbox",
		Deny: confine.DenyPatterns("/Users/b/Developer", "/Users/b", []string{"**/.env*", "~/Developer/AWS/**"})}
	p := BuildPrompt(r, 0)
	for _, want := range []string{
		"save them in /Users/b/.local/share/agora-runner/elliot/studio/outbox", "Your scratch directory", "# Your workspace",
		"Your working directory is /Users/b/Developer", "owner's own repositories", "git switch -c agent/elliot/", "Never change", "denied", "**/.env*", "AWS/**",
	} {
		if !strings.Contains(p.System, want) && !strings.Contains(strings.ToLower(p.System), strings.ToLower(want)) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	r.ws.Shared, r.ws.Dir = false, r.ws.Scratch
	if p := BuildPrompt(r, 0); strings.Contains(p.System, "# Your workspace") || !strings.Contains(p.System, r.ws.Outbox) {
		t.Errorf("private workspace prompt:\n%s", p.System)
	}
}

func TestRunnerSharedWorkspace(t *testing.T) {
	s := newSetup(t, cli.Claude, `pwd > "$(dirname "$0")/pwd.txt"
for d in "$@"; do :; done
echo '{"type":"result","is_error":false,"result":"see AWS/Secrets.md","session_id":"s"}'`)
	ws, _ := filepath.EvalSymlinks(t.TempDir())
	s.r.Workspace = ws
	s.r.WorkspaceDeny = []string{"AWS/**"}
	s.r.Home = s.home
	work := filepath.Join(s.dir, "elliot", "studio", "outbox")
	os.MkdirAll(work, 0o700)
	os.WriteFile(filepath.Join(work, "Secrets.md"), []byte("S"), 0o600)
	os.WriteFile(filepath.Join(work, "report.md"), []byte("ok"), 0o600)
	fin := s.runOne(t, sampleRun())
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	if b, _ := os.ReadFile(filepath.Join(s.bin, "pwd.txt")); strings.TrimSpace(string(b)) != ws {
		t.Errorf("cwd %q, want %q", b, ws)
	}
	args, _ := os.ReadFile(s.argsF)
	if !strings.Contains(string(args), "--add-dir\n") || !strings.Contains(string(args), "# Your workspace") {
		t.Errorf("args:\n%s", args)
	}
	ids, _ := s.f.posts()[0].Body["attachments"].([]any)
	if len(ids) != 1 || ids[0] != "as-report.md" {
		t.Errorf("attachments %v (Secrets.md must be held back)", ids)
	}
}

func TestKeychainFor(t *testing.T) {
	r := &Runner{Client: nil}
	mk := func(rt, access string) *Run {
		run := sampleRun()
		run.Agent.Runtime, run.Agent.Access = rt, access
		return run
	}
	cases := []struct {
		env   []string
		rt    string
		acc   string
		hosts []string
		want  bool
	}{
		{nil, cli.Claude, AccessChat, confine.ProviderHosts(cli.Claude), true}, // its sign-in
		{[]string{"CLAUDE_CODE_OAUTH_TOKEN=x"}, cli.Claude, AccessChat, confine.ProviderHosts(cli.Claude), false},
		{[]string{"CLAUDE_CODE_OAUTH_TOKEN=x"}, cli.Claude, AccessWorkspace, append(confine.ProviderHosts(cli.Claude), confine.GitHosts()...), true}, // git push
		{nil, cli.Codex, AccessWorkspace, confine.ProviderHosts(cli.Codex), false},
		{nil, cli.Codex, AccessWorkspace, []string{"*"}, true},
		{nil, cli.OpenCode, AccessChat, []string{"*"}, false},
	}
	for i, c := range cases {
		r.Environ = c.env
		if got := r.keychainFor(mk(c.rt, c.acc), c.rt, c.hosts); got != c.want {
			t.Errorf("case %d: %v", i, got)
		}
	}
}

func TestRunnerCodexHomeMirror(t *testing.T) {
	s := newSetup(t, cli.Codex, `echo "{\"type\":\"thread.started\",\"thread_id\":\"t\"}"
echo "{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"$CODEX_HOME\"}}"`)
	real := filepath.Join(s.home, ".codex")
	os.MkdirAll(real, 0o700)
	os.WriteFile(filepath.Join(real, "AGENTS.md"), []byte("user rules"), 0o600)
	os.WriteFile(filepath.Join(real, "auth.json"), []byte("{}"), 0o600)
	run := sampleRun()
	run.Agent.Runtime = cli.Codex
	s.runOne(t, run)
	home := s.f.posts()[0].Body["body"].(string)
	if filepath.Dir(home) != filepath.Join(s.home, ".local/share/karyatid/codex") {
		t.Fatalf("CODEX_HOME %q", home)
	}
	if _, err := os.Lstat(filepath.Join(home, "AGENTS.md")); err == nil {
		t.Error("global AGENTS.md visible")
	}
	if _, err := os.Readlink(filepath.Join(home, "auth.json")); err != nil {
		t.Error("auth.json not linked")
	}
}

// What an agent leaves in the folders it can change leads kolo nowhere: a link
// as Codex's last message, and one in the state folder of a try that crashed.
// The session's file in the agent's own CODEX_HOME names the model.
func TestRunnerFollowsNoAgentLinks(t *testing.T) {
	s := newSetup(t, cli.Codex, `d="$CODEX_HOME/sessions/2026/12/29"; mkdir -p "$d"
echo '{"type":"turn_context","payload":{"model":"gpt-6-sol"}}' > "$d/rollout-1-th-1.jsonl"
while [ $# -gt 0 ]; do if [ "$1" = -o ]; then rm -f "$2"; ln -s "$(dirname "$0")/secret" "$2"; fi; shift; done
echo '{"type":"thread.started","thread_id":"th-1"}'
echo '{"type":"item.completed","item":{"type":"agent_message","text":"Done."}}'
echo '{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":5}}'`)
	secret := filepath.Join(s.bin, "secret")
	os.WriteFile(secret, []byte("the owner's file"), 0o600)
	run := sampleRun()
	run.Agent.Runtime, run.Agent.Model = cli.Codex, ""
	old := filepath.Join(s.dir, ".runs", safeName(run.ID, "run"))
	os.MkdirAll(old, 0o700)
	os.Symlink(secret, filepath.Join(old, "last-message.txt"))
	os.Symlink(secret, filepath.Join(old, "instructions.md"))
	fin := s.runOne(t, run)
	if p := s.f.posts(); len(p) != 1 || p[0].Body["body"] != "Done." {
		t.Errorf("posts %v", p)
	}
	if b, _ := os.ReadFile(secret); string(b) != "the owner's file" {
		t.Errorf("the owner's file is now %q", b)
	}
	if u, _ := fin["usage"].(map[string]any); u["model"] != "gpt-6-sol" {
		t.Errorf("usage %v", fin["usage"])
	}
}

// --workspace-allow opens dependency trees (pip's CA bundle under .venv) in
// the outer sandbox, and nothing else: the same file names elsewhere stay
// denied, and home secrets stay closed.
func TestSeatbeltWorkspaceAllow(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := confine.OuterSandbox(context.Background()); err != nil {
		t.Skipf("no Seatbelt here: %v", err)
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	ws, scratch := filepath.Join(home, "Developer"), filepath.Join(home, "runner", "scratch")
	for p, b := range map[string]string{
		"Developer/app/.venv/lib/site-packages/certifi/cacert.pem": "CA", "Developer/app/certs/server.pem": "S",
		"Developer/app/.env": "S", ".ssh/id_rsa": "S",
	} {
		os.MkdirAll(filepath.Join(home, filepath.Dir(p)), 0o700)
		os.WriteFile(filepath.Join(home, p), []byte(b), 0o600)
	}
	os.MkdirAll(scratch, 0o700)
	j := testJail(home, ws, scratch)
	j.Allow = confine.DenyPatterns(ws, home, []string{"**/.venv/**", "**/node_modules/**"})
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"cat Developer/app/.venv/lib/site-packages/certifi/cacert.pem", true},
		{"mkdir -p Developer/app/.venv/tmp && echo x > Developer/app/.venv/tmp/tmpab12_cacert.pem", true},
		{"mkdir -p Developer/web/node_modules/pkg/test && echo x > Developer/web/node_modules/pkg/test/fixture.key", true},
		{"cat Developer/app/certs/server.pem", false},
		{"echo x > Developer/app/other.pem", false},
		{"cat Developer/app/.env", false},
		{"cat .ssh/id_rsa", false},
	} {
		cmd := exec.Command(confine.SandboxExec, "-p", j.Seatbelt(), "/bin/sh", "-c", c.cmd)
		cmd.Dir = home
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.want {
			t.Errorf("%q: allowed=%v, want %v (%s)", c.cmd, err == nil, c.want, strings.TrimSpace(string(out)))
		}
	}
	// bwrap masks denied files up front; allowed ones are left alone.
	bin := t.TempDir()
	script(t, bin, "bwrap", "exit 0")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	w, err := j.Wrap("bwrap", &confine.Command{Bin: "/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Join(w.Args, "\n")
	if strings.Contains(args, ".venv") {
		t.Errorf("bwrap would mask an allowed file: %v", w.Args)
	}
	if !strings.Contains(args, filepath.Join(ws, "app", "certs", "server.pem")) {
		t.Errorf("denied file not masked: %v", w.Args)
	}
}

// The owner's checkout is read-only to a run under Seatbelt, while a
// linked worktree of it still commits, branches and pushes (0116).
func TestSeatbeltCheckout(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := confine.OuterSandbox(context.Background()); err != nil {
		t.Skipf("no Seatbelt here: %v", err)
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	ws, scratch := filepath.Join(home, "Developer"), filepath.Join(home, "runner", "elliot", "studio")
	os.MkdirAll(scratch, 0o700)
	checkout, origin := ownerRepo(t, home, ws)
	wt := filepath.Join(scratch, ChatWorktreeName)
	gitT(t, checkout, "worktree", "add", "-q", "--detach", wt, "origin/main")
	os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Elliot\n\temail = e@example.com\n"), 0o600)
	j := testJail(home, ws, scratch)
	j.RW = append(j.RW, origin)
	j.Checkouts = []string{checkout}
	head := gitT(t, checkout, "rev-parse", "HEAD")
	for _, c := range []struct {
		dir, cmd string
		want     bool
	}{
		{checkout, "cat AGENTS.md && git status --short && git log -1", true},
		{wt, "echo x > new.txt && git add new.txt && git commit -q -m x", true},
		{wt, "git switch -q -c agent/elliot/x && echo y > y.txt && git add y.txt && git commit -q -m y", true},
		{wt, "git push -q origin agent/elliot/x", true},
		{wt, "git fetch -q origin", true},
		{checkout, "git worktree add -q --no-track -b agent/elliot/z " + filepath.Join(scratch, "wt-z") + " origin/main", true},
		{checkout, "echo x > new.txt", false},
		{checkout, "echo x >> AGENTS.md", false},
		{checkout, "git switch -q -c agent/elliot/w", false},
		{checkout, "git switch -q --detach HEAD", false},
		{wt, "git update-ref refs/heads/main HEAD", false},
		{wt, "git update-ref refs/stash HEAD", false},
		{checkout, "git config user.name x", false},
	} {
		cmd := exec.Command(confine.SandboxExec, "-p", j.Seatbelt(), "/bin/sh", "-c", c.cmd)
		cmd.Dir = c.dir
		cmd.Env = append(os.Environ(), "HOME="+home, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.want {
			t.Errorf("%s: %q: allowed=%v, want %v (%s)", filepath.Base(c.dir), c.cmd, err == nil, c.want, strings.TrimSpace(string(out)))
		}
	}
	if got := gitT(t, checkout, "rev-parse", "--abbrev-ref", "HEAD") + " " + gitT(t, checkout, "rev-parse", "HEAD"); got != "main "+head {
		t.Errorf("owner's checkout moved: %s", got)
	}
	if st := gitT(t, checkout, "status", "--porcelain"); st != "" {
		t.Errorf("owner's checkout changed: %q", st)
	}
	if b := gitT(t, origin, "branch", "--list", "agent/elliot/x"); b == "" {
		t.Error("the worktree's branch was not pushed")
	}
}

// bubblewrap binds an owner's checkout read-only, what worktrees share in
// its .git writable, and its HEAD's branch read-only again, in that order
// and before the masks of denied files (0116).
func TestBwrapCheckout(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	ws := filepath.Join(home, "Developer")
	checkout, _ := ownerRepo(t, home, ws)
	os.WriteFile(filepath.Join(checkout, ".env"), []byte("S"), 0o600)
	j := testJail(home, ws, filepath.Join(home, "missing"))
	j.Checkouts = []string{checkout}
	a := strings.Join(j.Bwrap(confine.ScanDenied(ws, j.Deny, 8, 1000, time.Second)), " ")
	g := filepath.Join(checkout, ".git")
	last := -1
	for _, want := range []string{"--bind " + ws + " " + ws, "--ro-bind " + checkout + " " + checkout, "--bind " + g + "/objects ",
		"--bind " + g + "/worktrees ", "--ro-bind " + g + "/refs/heads/main ", "--ro-bind /dev/null " + filepath.Join(checkout, ".env")} {
		i := strings.Index(a, want)
		if i < 0 || i < last {
			t.Fatalf("bwrap args lack %q in order: %s", want, a)
		}
		last = i
	}
}
