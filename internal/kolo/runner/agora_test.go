package runner

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/codexhome"
	"github.com/Kolonnade/Karyatid/confine"
)

// These tests follow Agora's names (agora.go) through the runner's own
// paths: they fail when a path calls the library without them (0200).

// fakeKey looks like an Agora key; no other pattern knows it.
const fakeKey = "agora_AbCdEfGh0123456789"

// koloNames are kolo's own variables as a runner's environment may hold them.
var koloNames = map[string]string{"AGORA_KEY": "leakkey", "AGORA_URL": "leakurl", "KOLO_PROFILE": "leakprofile", "AGORA_RUN_TOKEN": "leaktoken"}

func koloEnviron(environ ...string) []string {
	for n, v := range koloNames {
		environ = append(environ, n+"="+v)
	}
	return environ
}

func checkNoKoloEnv(t *testing.T, where, env string) {
	t.Helper()
	if !strings.Contains(env, "PATH=") {
		t.Fatalf("%s: no environment captured: %q", where, env)
	}
	for n, v := range koloNames {
		if strings.Contains(env, v) {
			t.Errorf("%s got %s", where, n)
		}
	}
}

// fakeSandbox replaces sandbox-exec by a script that saves the profile and
// runs the command unconfined; it returns a reader of the last profile.
func fakeSandbox(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "profile")
	old := confine.SandboxExec
	confine.SandboxExec = script(t, dir, "sandbox-exec", `printf '%s' "$2" > '`+out+`'; shift 2; exec "$@"`)
	t.Cleanup(func() { confine.SandboxExec = old })
	return func() string {
		b, _ := os.ReadFile(out)
		os.Remove(out)
		return string(b)
	}
}

func checkKoloHomeDenied(t *testing.T, where, profile, home string) {
	t.Helper()
	if want := `(deny file-read* file-write* (subpath "` + filepath.Join(home, ".config/kolo") + `"))`; !strings.Contains(profile, want) {
		t.Errorf("%s: the sandbox leaves kolo's configuration open:\n%.3000s", where, profile)
	}
}

// agoraFolderRE is how a profile write-protects .agora in a workspace.
const agoraFolderRE = `\.[aA][gG][oO][rR][aA](/.*)?$`

func agoraProtected(profile string) bool {
	for _, l := range strings.Split(profile, "\n") {
		if strings.HasPrefix(l, "(deny file-write* (regex") && strings.Contains(l, agoraFolderRE) {
			return true
		}
	}
	return false
}

// specHosts takes a live run's specs (the first is the run's own; a resume
// that fails is tried again fresh) and starts nothing.
type specHosts struct{ specs []LiveSpec }

func (h *specHosts) first(t *testing.T) LiveSpec {
	t.Helper()
	if len(h.specs) == 0 {
		t.Fatal("no live process")
	}
	return h.specs[0]
}

func (h *specHosts) Supports(string) bool { return true }
func (h *specHosts) Open(_ context.Context, s LiveSpec) (LiveHost, error) {
	h.specs = append(h.specs, s)
	return nil, errors.New("not started")
}

func liveTask(run *Run) {
	h := run.Agent.Handle
	run.TaskID = "11111111-0da6-4f30-a90e-d4eb226849e4"
	run.Task = &TaskInfo{ID: run.TaskID, Title: "T", Status: "claimed", Assignee: &h}
}

var fakeAnswers = map[string]string{
	cli.Claude:   `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`,
	cli.Codex:    `echo '{"type":"thread.started","thread_id":"t"}'; echo '{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}'`,
	cli.OpenCode: `echo '{"type":"text","sessionID":"s","part":{"messageID":"m","text":"ok"}}'`,
}

// Every run, one-shot and live, of every runtime at every access level:
// kolo's own variables stay out whatever the flags grant, kolo's folder is
// closed, and .agora is write-protected in a shared workspace.
func TestAgoraNamesReachEveryRun(t *testing.T) {
	profile := fakeSandbox(t)
	names := slices.Collect(func(yield func(string) bool) {
		for n := range koloNames {
			if !yield(n) {
				return
			}
		}
	})
	for _, rt := range cli.AllRuntimes {
		for _, access := range []string{AccessChat, AccessWorkspace, AccessFull} {
			for _, live := range []bool{false, true} {
				where := strings.Join([]string{rt, access, map[bool]string{true: "live", false: "one-shot"}[live]}, " ")
				s := newSetup(t, rt, fakeAnswers[rt])
				home, _ := filepath.EvalSymlinks(s.home)
				ws := filepath.Join(home, "Developer")
				os.MkdirAll(ws, 0o700)
				s.r.Home, s.r.Detector.Home, s.r.Workspace = home, home, ws
				s.r.Outer, s.r.Policy.Outer = "seatbelt", true
				s.r.Environ = koloEnviron("HOME="+home, "PATH=/usr/bin:/bin")
				s.r.ExtraEnv, s.r.PassEnv, s.r.AgentEnv = names, names, map[string][]string{"elliot": names}
				// Even a folder that holds kolo's, opened by the owner.
				s.r.SandboxRead = []string{filepath.Join(home, ".config")}
				UseState(s.r, filepath.Join(s.dir, "state.json"))
				run := sampleRun()
				run.Agent.Runtime, run.Agent.Access = rt, access
				run.Agent.Owner = Person{ID: "u1", Handle: "alex"}
				run.Trigger.Author.ID, run.Trigger.Author.Handle = "u1", "alex"

				var env, prof string
				if live {
					hosts := &specHosts{}
					s.r.LiveRuntimes, s.r.Live = true, hosts
					liveTask(run)
					_, _ = s.r.Execute(context.Background(), run)
					spec := hosts.first(t)
					if spec.Sandbox == nil {
						t.Fatalf("%s: no sandbox", where)
					}
					env, prof = strings.Join(spec.Env, "\n"), spec.Sandbox.Jail().Seatbelt()
				} else {
					if _, err := s.r.Execute(context.Background(), run); err != nil {
						t.Fatalf("%s: %v", where, err)
					}
					b, _ := os.ReadFile(s.argsF + ".env")
					env, prof = string(b), profile()
				}
				checkNoKoloEnv(t, where, env)
				checkKoloHomeDenied(t, where, prof, home)
				if got, want := agoraProtected(prof), access != AccessFull; got != want {
					t.Errorf("%s: .agora write-protected: %v, want %v", where, got, want)
				}
			}
		}
	}
}

// Every one-shot command: Agora's MCP server has its name and gets the run
// token by the right variable, the token is in no argument, and the CLI's
// own rules close kolo's folder where no outer sandbox does.
func TestAgoraNamesInEveryCommand(t *testing.T) {
	for _, rt := range cli.AllRuntimes {
		for _, access := range []string{AccessChat, AccessWorkspace, AccessFull} {
			where := rt + " " + access
			s := newSetup(t, rt, "")
			conf := filepath.Join(s.bin, "conf")
			s.r.Detector.Bins[rt] = script(t, s.bin, rt, `case "$1" in --version) echo 1.0.0; exit;; models) exit;; esac
printf '%s\n' "$@" > "`+s.argsF+`"; env > "`+s.argsF+`.env"
cat "`+s.dir+`"/.runs/*/mcp.json "$CODEX_HOME"/*-run-*.config.toml > "`+conf+`" 2>/dev/null
`+fakeAnswers[rt])
			s.r.Policy.UnsandboxedShell = true
			run := sampleRun()
			run.Agent.Runtime, run.Agent.Access = rt, access
			run.Agent.Owner = Person{ID: "u1", Handle: "alex"}
			run.Trigger.Author.ID, run.Trigger.Author.Handle = "u1", "alex"
			if fin := s.runOne(t, run); fin["status"] != "done" {
				t.Fatalf("%s: %v", where, fin)
			}
			read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
			args, env, conf := read(s.argsF), read(s.argsF+".env"), read(conf)
			if strings.Contains(args, run.Token) {
				t.Errorf("%s: the run token is an argument", where)
			}
			if !strings.Contains(env, "AGORA_RUN_TOKEN=kolo_live_") || strings.Contains(env, run.Token) {
				t.Errorf("%s: no run token in the environment", where)
			}
			has := func(what, text string, want ...string) {
				for _, w := range want {
					if !strings.Contains(text, w) {
						t.Errorf("%s: the %s lacks %s:\n%.3000s", where, what, w, text)
					}
				}
			}
			switch rt {
			case cli.Claude:
				has("MCP config", conf, `{"mcpServers":{"agora":{`, `"Bearer kolo_live_`)
				if access != AccessFull {
					has("command", args, "Skill,Agent,mcp__agora\n", "--restricted\n")
				}
				if access == AccessWorkspace {
					has("command", args, `"~/.config/kolo"`, `"failIfUnavailable":true`)
				}
			case cli.Codex:
				has("profile", conf, "[mcp_servers.agora]\n", "bearer_token_env_var = \"AGORA_RUN_TOKEN\"\n")
				if strings.Contains(conf, run.Token) {
					t.Errorf("%s: the run token is in the profile", where)
				}
				if (access == AccessFull) != strings.Contains(args, "--dangerously-bypass-approvals-and-sandbox") {
					t.Errorf("%s: %s", where, args)
				}
			case cli.OpenCode:
				has("config", env, `"mcp":{"agora":{`, `"Bearer {env:AGORA_RUN_TOKEN}"`)
				if got, want := strings.Contains(env, `"bash":"deny"`), access == AccessChat; got != want {
					t.Errorf("%s: shell denied: %v, want %v", where, got, want)
				}
			}
		}
	}
}

// Detecting the installed CLIs and checking the gateway's shells run
// without kolo's variables.
func TestAgoraNamesOutsideRuns(t *testing.T) {
	s := newSetup(t, cli.Claude, fakeAnswers[cli.Claude])
	envF := filepath.Join(s.bin, "detect.env")
	s.r.Detector.Bins[cli.Claude] = script(t, s.bin, "detected", `if [ "$1" = --version ]; then env > "`+envF+`"; echo 1.0.0; exit 0; fi
`+fakeAnswers[cli.Claude])
	s.r.Environ = koloEnviron("HOME="+s.home, "PATH=/usr/bin:/bin")
	s.runOne(t, sampleRun())
	b, _ := os.ReadFile(envF)
	checkNoKoloEnv(t, "detection", string(b))

	home := t.TempDir()
	r := grantRunner(t, home, "elliot")
	shEnv := filepath.Join(home, "shell.env")
	r.Environ = koloEnviron("HOME="+home, "PATH=/usr/bin:/bin", "SHELL="+script(t, home, "myshell", `env > "`+shEnv+`"`))
	if _, _, err := r.checkGatewayShells(context.Background(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(shEnv)
	checkNoKoloEnv(t, "the gateway's shell check", string(b))
}

// kolo's variables can't be granted to an agent or given to a broker command.
func TestAgoraNamesCannotBeGranted(t *testing.T) {
	for n := range koloNames {
		if CheckAgentEnv(n, true) == nil || CheckAgentEnv(n, false) == nil {
			t.Errorf("--agent-env takes %s", n)
		}
		if _, err := checkBrokerEnv(map[string]string{n: "x"}); err == nil {
			t.Errorf("a broker command sets %s", n)
		}
		e := newBrokerEnv(t)
		e.r.Environ = koloEnviron("HOME="+e.home, "PATH=/usr/bin:/bin")
		b := &brokerRun{r: e.r, run: sampleRun()}
		env, _ := b.env(&brokerTool{passEnv: []string{n}})
		checkNoKoloEnv(t, "a broker command with pass_env "+n, strings.Join(env, "\n"))
	}
	for _, n := range []string{"OPENCODE_CONFIG_CONTENT", "OPENCODE_PERMISSION"} {
		if !neverPassed(n) {
			t.Errorf("%s may be passed", n)
		}
	}
	for _, p := range []string{"~/.config/kolo", "~/.config/kolo/x"} {
		if err := (&UserTool{Name: "x", Read: []string{p}}).Check("/Users/someone"); err == nil {
			t.Errorf("a tool may open %s", p)
		}
	}
	if san := newStepExtractor("", "", nil, "/h").San; !san.IsDeniedPath("/h/.config/kolo/config.json") || !san.IsDeniedPath(".config/kolo/config.json") {
		t.Error("a step may name a file of kolo's configuration")
	}
}

// The pipeline's verify script and the owner's tool check run closed off
// from kolo's folder too.
func TestAgoraNamesInOtherSandboxes(t *testing.T) {
	profile := fakeSandbox(t)
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	home, ws := filepath.Join(tmp, "home"), filepath.Join(tmp, "ws")
	os.MkdirAll(home, 0o700)
	os.MkdirAll(ws, 0o700)
	approvals := filepath.Join(tmp, "approvals.json")
	checkout := pipelineRepo(t, ws, approvals)
	r := &Runner{Dir: filepath.Join(tmp, "runner"), Home: home, Environ: koloEnviron("PATH=" + os.Getenv("PATH")), PipelineApprovals: approvals, Outer: "seatbelt", Logf: testLogf(t)}
	if out, ok, err := r.verify(context.Background(), checkout, checkout); err != nil || !ok {
		t.Fatalf("verify: %v %v %s", ok, err, out)
	}
	checkKoloHomeDenied(t, "verify", profile(), home)

	r = toolRunner(t, home, []UserTool{{Name: "mytool", Hosts: []string{"x.dev"}, Probe: []string{script(t, tmp, "mytool", "env; echo "+fakeKey)}}}, nil)
	r.Outer, r.Environ, r.Logf = "seatbelt", koloEnviron("PATH=/usr/bin:/bin"), testLogf(t)
	res, err := r.CheckTool(context.Background(), "mytool", nil)
	if err != nil {
		t.Fatal(err)
	}
	checkKoloHomeDenied(t, "a tool's check", profile(), home)
	checkNoKoloEnv(t, "a tool's check", res.Output)
	if strings.Contains(res.Output, fakeKey) || !strings.Contains(res.Output, "[redacted]") {
		t.Errorf("a tool's output is not redacted: %s", res.Output)
	}
}

// An Agora key is redacted wherever a run's text leaves the computer: the
// reply, an attached file, the error, the steps, a broker command's output.
func TestAgoraKeysRedactedEverywhere(t *testing.T) {
	s := newSetup(t, cli.Claude, `mkdir -p outbox && echo "key `+fakeKey+`" > outbox/notes.txt
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"echo `+fakeKey+`"}}]}}'
sleep 1
echo '{"type":"result","is_error":false,"result":"it is `+fakeKey+` .","session_id":"s"}'`)
	s.runOne(t, sampleRun())
	s2 := newSetup(t, cli.Claude, `echo "bad key `+fakeKey+`" >&2; exit 1`)
	s2.runOne(t, sampleRun())
	seen, steps := 0, false
	for _, r := range append(s.f.requests(), s2.f.requests()...) {
		b, _ := json.Marshal(r.Body)
		if strings.Contains(string(b), fakeKey) {
			t.Errorf("%s %s has the key: %s", r.Method, r.Path, b)
		}
		if strings.Contains(string(b), "[redacted]") {
			seen++
		}
		// A step leaves a secret argument out.
		steps = steps || strings.HasSuffix(r.Path, "/steps") && strings.Contains(string(b), "Running echo")
	}
	// The reply, and the error's message and finish.
	if seen < 3 || !steps {
		t.Errorf("%d redacted requests, the step was sent: %v", seen, steps)
	}
	up, _, kinds, err := redactedBody(strings.NewReader("key "+fakeKey+"\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(up); err != nil || !slices.Equal(kinds, []string{"Agora key"}) || strings.Contains(string(b), fakeKey) {
		t.Errorf("file: %v %v %s", kinds, err, b)
	}
	if got := (&brokerRun{}).redact("x " + fakeKey); strings.Contains(got, fakeKey) {
		t.Errorf("broker: %s", got)
	}
	if got := redactText("x " + fakeKey); strings.Contains(got, fakeKey) {
		t.Errorf("verify: %s", got)
	}
	if got := redactKey("x "+fakeKey, "other"); strings.Contains(got, fakeKey) {
		t.Errorf("image error: %s", got)
	}
}

// A crashed run's Codex profile is removed from the mirror after a day,
// also one of a kolo from before 0201 (kolo-run-*); the owner's own files and a running run's profile stay.
func TestCodexProfileLeftoversSwept(t *testing.T) {
	s := newSetup(t, cli.Codex, fakeAnswers[cli.Codex])
	run := sampleRun()
	run.Agent.Runtime = cli.Codex
	dir := codexhome.AgentDir(s.home, (&Runner{Dir: s.dir}).WorkDir(run))
	os.MkdirAll(dir, 0o700)
	old := time.Now().Add(-25 * time.Hour)
	for _, n := range []string{"kolo-run-old.config.toml", "karyatid-run-old.config.toml", "mine.config.toml", "kolo-run-new.config.toml"} {
		os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600)
		if n != "kolo-run-new.config.toml" {
			os.Chtimes(filepath.Join(dir, n), old, old)
		}
	}
	s.runOne(t, run)
	for n, want := range map[string]bool{"kolo-run-old.config.toml": false, "karyatid-run-old.config.toml": false, "mine.config.toml": true, "kolo-run-new.config.toml": true} {
		if exists(filepath.Join(dir, n)) != want {
			t.Errorf("%s there: %v, want %v", n, !want, want)
		}
	}
}

// NewSandbox closes kolo's folder in a policy built without it too (one a
// runner older than the host sent).
func TestNewSandboxAddsToPrebuilt(t *testing.T) {
	given := &confine.Jail{Home: "/h"}
	sb := NewSandbox(confine.Sandbox{Mech: "seatbelt", Home: "/h", Prebuilt: given})
	checkKoloHomeDenied(t, "a prebuilt policy", sb.Jail().Seatbelt(), "/h")
	if len(given.DenyHome) != 0 {
		t.Error("changed the caller's policy")
	}
	if again := NewSandbox(*sb); len(again.Prebuilt.DenyHome) != 1 || len(again.Protect) != len(sb.Protect) {
		t.Errorf("not idempotent: %+v", again)
	}
}

// bare are the library's functions and types that need Agora's names, and
// so only agora.go may use. A literal of bareLiterals may also be the direct
// argument of the function in agora.go that adds the names (names).
var bare = map[string][]string{
	"github.com/Kolonnade/Karyatid/confine": {"CleanEnv", "CheckAgentEnv", "AlwaysDeny", "WriteProtected"},
	"github.com/Kolonnade/Karyatid/redact":  {"Redact", "New", "Redactor"},
	"github.com/Kolonnade/Karyatid/guard":   {"NewLoop"},
	"github.com/Kolonnade/Karyatid/runtime": {"NewStepSanitizer"},
}

var bareLiterals = map[string][]string{
	"github.com/Kolonnade/Karyatid/confine": {"Jail", "Sandbox"},
	"github.com/Kolonnade/Karyatid/runtime": {"Job", "Spec", "StepExtractor", "StepSanitizer"},
}

var names = []string{"NewJail", "NewSandbox", "newJob", "NewSpec"}

// bareUses lists a file's uses of the library that skip agora.go.
func bareUses(f *ast.File) []string {
	imports := map[string]string{}
	var out []string
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if im.Name != nil {
			name = im.Name.Name
		}
		if name == "." && bare[p] != nil {
			out = append(out, "a dot import of "+p)
		}
		imports[name] = p
	}
	sel := func(e ast.Expr, set map[string][]string) string {
		if s, ok := e.(*ast.SelectorExpr); ok {
			if x, ok := s.X.(*ast.Ident); ok && slices.Contains(set[imports[x.Name]], s.Sel.Name) {
				return x.Name + "." + s.Sel.Name
			}
		}
		return ""
	}
	wrapped := map[ast.Node]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			name := ""
			switch fn := n.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			if len(n.Args) == 1 && slices.Contains(names, name) {
				wrapped[n.Args[0]] = true
			}
			if name == "new" && len(n.Args) == 1 {
				if s := sel(n.Args[0], bareLiterals); s != "" {
					out = append(out, "new("+s+")")
				}
			}
		case *ast.CompositeLit:
			if s := sel(n.Type, bareLiterals); s != "" && !wrapped[n] {
				out = append(out, s+"{}")
			}
		case *ast.ValueSpec:
			if s := sel(n.Type, bareLiterals); s != "" {
				out = append(out, "var "+s)
			}
		case *ast.SelectorExpr:
			if s := sel(n, bare); s != "" {
				out = append(out, s)
			}
		}
		return true
	})
	return out
}

func TestOnlyAgoraGoCallsKaryatidBare(t *testing.T) {
	root, _ := filepath.Abs("../../..")
	fset := token.NewFileSet()
	files := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || n == "node_modules" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || rel == filepath.Join("internal", "kolo", "runner", "agora.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		for _, u := range bareUses(f) {
			t.Errorf("%s uses %s without Agora's names: use package runner's (agora.go)", rel, u)
		}
		return nil
	})
	if err != nil || files < 100 {
		t.Fatalf("scanned %d files: %v", files, err)
	}

	// The scan itself: each forbidden form is seen.
	f, err := parser.ParseFile(fset, "x.go", `package x
import ("github.com/Kolonnade/Karyatid/confine"; r "github.com/Kolonnade/Karyatid/redact"; "github.com/Kolonnade/Karyatid/guard"; agentrt "github.com/Kolonnade/Karyatid/runtime")
var v confine.Jail
var _ = []any{agentrt.Spec{}, &agentrt.Job{}, agentrt.NewStepSanitizer("", "", "", "", nil, nil), &agentrt.StepExtractor{}, newJob(agentrt.Job{}), r.NewSpec(agentrt.Spec{})}
var _ = []any{confine.CleanEnv(nil, confine.EnvOptions{}), &confine.Jail{}, confine.Sandbox{}, new(confine.Sandbox), r.Redact(""), guard.NewLoop(""), NewJail(confine.Jail{})}
`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := bareUses(f); len(got) != 11 {
		t.Errorf("the scan found %d of 11: %v", len(got), got)
	}
}
