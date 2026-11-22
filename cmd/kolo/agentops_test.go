package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/Kolonnade/Agora/internal/kolo/channel"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/mcp"
)

// Every command line in the invocation table parses its flags without
// running (0056), so help --json and the tests below never run a command.
func TestInvocationsParseOnly(t *testing.T) {
	for _, iv := range invocations {
		f, err := commandFlags(iv.args)
		if f == nil {
			t.Errorf("kolo %s: %v", iv.name(), err)
		}
	}
	// Every command is in the table.
	for _, n := range topicNames() {
		if !slices.ContainsFunc(invocations, func(iv invocation) bool { return iv.args[0] == n }) {
			t.Errorf("kolo %s is not in the invocation table (cmd_help.go)", n)
		}
	}
}

// The help of each command names every flag it defines (0056).
func TestHelpListsEveryFlag(t *testing.T) {
	for _, iv := range invocations {
		f, _ := commandFlags(iv.args)
		if f == nil {
			continue
		}
		help := iv.helpText()
		f.VisitAll(func(fl *flagSetFlag) {
			n := fl.Name
			if n == "profile" || (iv.name() == "config set" && strings.HasPrefix(n, "runner-") && n != "runner-unset") {
				return
			}
			re := regexp.MustCompile(`(^|[^A-Za-z0-9-])--?` + regexp.QuoteMeta(n) + `([^A-Za-z0-9-]|$)`)
			if !re.MatchString(help) {
				t.Errorf("kolo help for %q does not mention its flag -%s", iv.name(), n)
			}
		})
	}
}

// The commands that show state take --json (0056).
func TestStateCommandsTakeJSON(t *testing.T) {
	want := []string{"config show", "whoami", "broker list", "broker log", "runner status", "agents activity", "agents profiles",
		"rooms", "inbox", "team pipeline", "team instruction", "room pending", "update", "doctor", "pipeline check", "skill status", "help"}
	for _, iv := range invocations {
		if iv.state {
			want = append(want, iv.name())
		}
	}
	for _, n := range want {
		f, err := commandFlags(strings.Fields(n))
		if f == nil {
			t.Errorf("kolo %s: %v", n, err)
			continue
		}
		if f.Lookup("json") == nil {
			t.Errorf("kolo %s has no --json", n)
		}
	}
}

func TestHelpAllAndJSON(t *testing.T) {
	ta := newTestApp(t)
	if code := ta.do("help", "--all"); code != 0 {
		t.Fatalf("help --all: %d %s", code, ta.errb)
	}
	all := ta.out.String()
	for _, want := range []string{"usage: kolo runner", "usage: kolo doctor", "usage: kolo skill install", "kolo runner reload [--profile name] [--no-wait]", "usage: kolo pipeline check"} {
		if !strings.Contains(all, want) {
			t.Errorf("help --all lacks %q", want)
		}
	}
	if code := ta.do("help", "--json"); code != 0 {
		t.Fatalf("help --json: %d %s", code, ta.errb)
	}
	var out struct {
		Commands []struct {
			Name  string `json:"name"`
			JSON  bool   `json:"json"`
			Flags []struct {
				Name   string `json:"name"`
				Switch bool   `json:"switch"`
			} `json:"flags"`
		} `json:"commands"`
		Help map[string]string `json:"help"`
	}
	if err := json.Unmarshal(ta.out.Bytes(), &out); err != nil {
		t.Fatalf("help --json: %v\n%s", err, ta.out)
	}
	found := false
	for _, c := range out.Commands {
		if c.Name == "runner" {
			for _, fl := range c.Flags {
				if fl.Name == "pipeline" && fl.Switch {
					found = true
				}
			}
		}
	}
	if !found || len(out.Commands) != len(invocations) || out.Help["runner"] == "" {
		t.Errorf("help --json: %d commands, runner --pipeline switch %v", len(out.Commands), found)
	}
	// Nothing ran: no configuration was written.
	if _, err := os.Stat(filepath.Join(ta.dir, "config.json")); err == nil {
		t.Error("help --json wrote a configuration")
	}
}

// kolo config set takes --runner-NAME true|false for switches, as well as
// the bare switch and =false, and says what it saved (0056).
func TestConfigSetBoolRunnerFlags(t *testing.T) {
	ta := newTestApp(t)
	saved := func() []string {
		f, err := ta.store.Load()
		if err != nil || f.Profiles["agora"] == nil || f.Profiles["agora"].Runner == nil {
			return nil
		}
		return f.Profiles["agora"].Runner.Flags["pipeline"]
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--runner-pipeline", "true"}, "true"},
		{[]string{"--runner-pipeline", "false"}, "false"},
		{[]string{"--runner-pipeline"}, "true"},
		{[]string{"--runner-pipeline=false"}, "false"},
		{[]string{"--runner-pipeline", "TRUE", "--runner-concurrency", "5"}, "true"},
	} {
		args := append([]string{"--profile", "agora", "config", "set", "--url", "https://agora.example", "--no-verify"}, c.args...)
		if code := ta.do(args...); code != 0 {
			t.Errorf("%q: exit %d %s", c.args, code, ta.errb)
			continue
		}
		if got := saved(); !slices.Equal(got, []string{c.want}) {
			t.Errorf("%q saved %q, want %q", c.args, got, c.want)
		}
		if !strings.Contains(ta.out.String(), "--pipeline "+c.want) || !strings.Contains(ta.out.String(), "kolo runner reload") {
			t.Errorf("%q: output %s", c.args, ta.out)
		}
	}
	if code := ta.do("--profile", "agora", "config", "set", "--runner-pipeline", "maybe"); code != 2 {
		t.Errorf("--runner-pipeline maybe: exit %d", code)
	}
	if code := ta.do("--profile", "agora", "config", "set", "--runner-unset", "pipeline"); code != 0 || !strings.Contains(ta.out.String(), "forgot --pipeline") {
		t.Errorf("unset: %d %s %s", code, ta.out, ta.errb)
	}
	// A value flag's value "true" is not taken for a switch's.
	f := newFlags("x")
	name := f.String("name", "", "")
	on := f.Bool("on", false, "")
	pos, err := f.parse([]string{"--name", "true", "--on", "false", "rest"})
	if err != nil || *name != "true" || *on || !slices.Equal(pos, []string{"rest"}) {
		t.Errorf("name %q on %v pos %q err %v", *name, *on, pos, err)
	}
}

func TestConfigShowJSON(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := configured(t, srv)
	ta.do("config", "set", "--runner-pipeline", "--runner-concurrency", "4")
	if code := ta.do("config", "show", "--json"); code != 0 {
		t.Fatalf("config show --json: %d %s", code, ta.errb)
	}
	if strings.Contains(ta.out.String(), kolotest.Key) || strings.Contains(ta.out.String(), "TestKey") {
		t.Fatalf("the key was printed: %s", ta.out)
	}
	var out struct {
		ConfigFile string `json:"config_file"`
		Profiles   []struct {
			Name, URL, Key, KeyStore string
			Current                  bool
			Flags                    string `json:"runner_flags"`
			Runner                   *config.Runner
		} `json:"profiles"`
	}
	if err := json.Unmarshal(ta.out.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Profiles) != 1 || out.Profiles[0].Key != "stored" || out.Profiles[0].URL != srv.URL || !out.Profiles[0].Current ||
		out.Profiles[0].Flags != "--concurrency 4 --pipeline true" || out.Profiles[0].Runner.Flags["pipeline"][0] != "true" {
		t.Errorf("config show --json: %s", ta.out)
	}
}

func TestBrokerListLogJSON(t *testing.T) {
	ta := newTestApp(t)
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	writeRepo(t, repo, "#!/bin/sh\necho ok\n")
	if code := ta.do("broker", "list", "--json"); code != 0 || !strings.Contains(ta.out.String(), `"repos": []`) {
		t.Errorf("empty list: %d %s", code, ta.out)
	}
	ta.do("broker", "allow", repo)
	if code := ta.do("broker", "list", "--json"); code != 0 {
		t.Fatalf("list: %d %s", code, ta.errb)
	}
	var out struct {
		Repos []approvalState `json:"repos"`
	}
	if err := json.Unmarshal(ta.out.Bytes(), &out); err != nil || len(out.Repos) != 1 || out.Repos[0].State != "ok" || !out.Repos[0].Verify {
		t.Errorf("list --json: %s %v", ta.out, err)
	}
	os.WriteFile(filepath.Join(repo, "scripts", "verify.sh"), []byte("#!/bin/sh\necho changed\n"), 0o700)
	ta.do("broker", "list", "--json")
	if !strings.Contains(ta.out.String(), `"state": "changed"`) {
		t.Errorf("after a change: %s", ta.out)
	}
	dir := t.TempDir()
	if code := ta.do("broker", "log", "--json", "--dir", dir); code != 0 || !strings.Contains(ta.out.String(), `"calls": []`) {
		t.Errorf("log without a file: %d %s %s", code, ta.out, ta.errb)
	}
	os.MkdirAll(filepath.Join(dir, ".broker"), 0o700)
	os.WriteFile(filepath.Join(dir, ".broker", "audit.jsonl"), []byte(`{"tool":"a"}`+"\n"+`{"tool":"b"}`+"\n"), 0o600)
	ta.do("broker", "log", "--json", "--dir", dir, "-n", "1")
	if !strings.Contains(ta.out.String(), `"tool": "b"`) || strings.Contains(ta.out.String(), `"tool": "a"`) {
		t.Errorf("log --json: %s", ta.out)
	}
}

// writeRepo makes a checkout with .agora/config.json naming a verify script.
func writeRepo(t *testing.T, repo, script string) {
	t.Helper()
	os.MkdirAll(filepath.Join(repo, ".agora"), 0o700)
	os.MkdirAll(filepath.Join(repo, "scripts"), 0o700)
	os.WriteFile(filepath.Join(repo, ".agora", "config.json"), []byte(`{"scripts":{"verify":{"run":"scripts/verify.sh","description":"tests"}}}`), 0o600)
	os.WriteFile(filepath.Join(repo, "scripts", "verify.sh"), []byte(script), 0o700)
}

var placeholderRE = regexp.MustCompile(`<[^<>]*>`)

// skillCommands extracts the kolo command lines of a Markdown document's
// code: placeholders (<room>) become a dummy value, the first of
// alternatives (a|b, [x | y]) is kept, optional [groups] are taken, shell
// comments and the rest of a shell line are dropped. Lines with a
// placeholder in a flag's name (--runner-<flag>) are left out.
func skillCommands(src []byte) [][]string {
	var lines []string
	for _, l := range fencedLines(src) {
		if n := len(lines); n > 0 && strings.HasSuffix(lines[n-1], "\\") {
			lines[n-1] = strings.TrimSuffix(lines[n-1], "\\") + " " + strings.TrimSpace(l)
			continue
		}
		lines = append(lines, l)
	}
	start := regexp.MustCompile(`(?:^\s*(?:\$\s+)?|[;|&]\s*|\$\(|\s--\s+)kolo\s+`)
	group := regexp.MustCompile(`\[([^\[\]]*)\]`)
	var out [][]string
	for _, line := range lines {
		for _, loc := range start.FindAllStringIndex(line, -1) {
			s := line[loc[1]:]
			if regexp.MustCompile(`-<|-…|-\.\.\.`).MatchString(s) {
				continue
			}
			s = placeholderRE.ReplaceAllString(s, "1")
			for group.MatchString(s) {
				s = group.ReplaceAllStringFunc(s, func(g string) string {
					alt, _, _ := strings.Cut(g[1:len(g)-1], " | ")
					return alt
				})
			}
			words := shellWords(s)
			var cmd []string
			for _, w := range words {
				if w.op {
					break
				}
				v := w.s
				if v == "…" || v == "..." {
					v = "1"
				}
				if len(cmd) < 3 && !strings.HasPrefix(v, "-") && strings.Contains(v, "|") {
					v, _, _ = strings.Cut(v, "|")
				}
				cmd = append(cmd, v)
			}
			if len(cmd) > 0 && !strings.HasSuffix(cmd[0], ":") {
				out = append(out, cmd)
			}
		}
	}
	return out
}

type shellWord struct {
	s  string
	op bool // |, ;, &&, #..., > end the command
}

// shellWords splits a line into words, keeping quoted text together.
func shellWords(s string) []shellWord {
	var out []shellWord
	var cur strings.Builder
	in := false
	var q rune
	flush := func() {
		if in {
			out = append(out, shellWord{s: cur.String()})
			cur.Reset()
			in = false
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case q != 0:
			if r == q {
				q = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			q, in = r, true
		case r == ' ' || r == '\t':
			flush()
		case (r == '#' && !in) || r == ';' || ((r == '|' || r == '>') && !in) || (r == '&' && i+1 < len(rs) && rs[i+1] == '&'):
			flush()
			out = append(out, shellWord{op: true})
			return out
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	flush()
	return out
}

// Every kolo command the Agora skill shows parses with kolo's real flag
// parsing (0056), without running, and passes the docs checker (0054), so
// the skill can't drift from the CLI.
func TestSkillCommandsParse(t *testing.T) {
	rf, _ := newRunnerFlags()
	runnerBool := map[string]bool{}
	rf.VisitAll(func(fl *flagSetFlag) {
		if b, ok := fl.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			runnerBool[fl.Name] = true
		}
	})
	root := filepath.Join("..", "..", "skills", "agora")
	checked := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, cmd := range skillCommands(src) {
			checked++
			args := cmd
			switch args[0] {
			case "--version", "-v":
				args = append([]string{"version"}, args[1:]...)
			case "--help", "-h":
				args = append([]string{"help"}, args[1:]...)
			}
			if f, err := commandFlags(args); f == nil || err != nil {
				t.Errorf("%s: kolo %s: %v", p, strings.Join(cmd, " "), err)
			}
			if msg := checkKolo(cmd, runnerBool); msg != "" {
				t.Errorf("%s: kolo %s: %s", p, strings.Join(cmd, " "), msg)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 60 {
		t.Errorf("checked only %d kolo commands in the skill; is the pattern stale?", checked)
	}
}

func TestSkillCommandsExtraction(t *testing.T) {
	src := []byte("```\nkolo read <room> [--thread <id>] [--since <seq>]\n" +
		"kolo pin list|add|edit|remove <room> …\n" +
		"kolo connect <URL> [--workspace ~/Developer | --no-workspace] [--no-service]\n" +
		"kolo config set --runner-<flag> …\n" +
		"kolo config set --runner-pipeline && kolo runner reload\n" +
		"echo hi | kolo post <room> -   # comment\n" +
		"kolo team instruction <team> --set \"Wrap up; no new tasks\" --pause-at 19:00\n```\n")
	var got []string
	for _, c := range skillCommands(src) {
		got = append(got, strings.Join(c, " "))
	}
	want := []string{"read 1 --thread 1 --since 1", "pin list 1 1", "connect 1 --workspace ~/Developer --no-service",
		"config set --runner-pipeline", "runner reload", "post 1 -", "team instruction 1 --set Wrap up; no new tasks --pause-at 19:00"}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if f, err := commandFlags([]string{"read", "X", "--nope"}); err == nil || f == nil {
		t.Error("an unknown flag parsed")
	}
}

// kolo mcp's local tools are the classified read-only ones, annotated so,
// and config_show never returns the key (0056).
func TestMCPLocalTools(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := configured(t, srv)
	t.Setenv("HOME", t.TempDir())
	old := doctorEnv
	defer func() { doctorEnv = old }()
	doctorEnv.parents = func() ([]runner.ParentStatus, error) { return nil, nil }
	doctorEnv.services = func(string) []service { return nil }
	doctorEnv.home = func() (string, error) { return t.TempDir(), nil }
	f := newFlags("mcp")
	local := localTools(ta.app, f)
	var names []string
	for _, lt := range local {
		names = append(names, lt.Name)
		if !mcp.IsLocalReadOnly(lt.Name) {
			t.Errorf("%s is not classified read-only in internal/mcp/annotations.go", lt.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"broker_list", "config_show", "doctor", "runner_status"}) {
		t.Errorf("local tools %q", names)
	}
	s := &channel.Server{Client: client.New(srv.URL, kolotest.Key), Version: "test", Local: local, Logf: t.Logf}
	ct, st := sdk.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Run(ctx, st) }()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tl, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tool := range tl.Tools {
		if mcp.IsLocalReadOnly(tool.Name) {
			seen++
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s is not annotated readOnlyHint", tool.Name)
			}
		}
	}
	if seen != 4 {
		t.Errorf("kolo mcp lists %d of the 4 local tools", seen)
	}
	for _, name := range names {
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		text := res.Content[0].(*sdk.TextContent).Text
		if strings.Contains(text, kolotest.Key) || strings.Contains(text, "TestKey") {
			t.Errorf("%s returned the key: %s", name, text)
		}
		if name == "config_show" && (!strings.Contains(text, `"key": "stored"`) || res.IsError) {
			t.Errorf("config_show: %s", text)
		}
		if name == "doctor" && !strings.Contains(text, `"findings"`) {
			t.Errorf("doctor: %s", text)
		}
	}
}

// fencedLines returns the lines of a document's code blocks (not inline
// code, where "kolo task …" is prose).
func fencedLines(src []byte) []string {
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	var out []string
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			lines := n.Lines()
			for i := 0; i < lines.Len(); i++ {
				s := lines.At(i)
				out = append(out, strings.TrimRight(string(s.Value(src)), "\n"))
			}
		}
		return ast.WalkContinue, nil
	})
	return out
}
