package runner

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/redact"
)

// Credentials that must never reach an agent or the audit log.
const (
	fakeAccessKey = "AKIAZZZZEXAMPLE12345"
	fakeSecretKey = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYzzEXAMPLEKEY"
	fakePassValue = "pass-env-value-9f8e7d6c5b4a"
)

// brokerEnv is a temporary home with ~/.aws credentials, a workspace with
// a repository, a runner directory, and a bin directory outside all of
// them with a fake aws CLI.
type brokerEnv struct {
	home, ws, repo, dir, bin, approvals string
	r                                   *Runner
}

func newBrokerEnv(t *testing.T) *brokerEnv {
	t.Helper()
	home, _ := filepath.EvalSymlinks(t.TempDir())
	e := &brokerEnv{home: home, ws: filepath.Join(home, "Developer"), dir: filepath.Join(home, "runner"), bin: filepath.Join(home, "sysbin"),
		approvals: filepath.Join(home, "xdg", "kolo", "broker-approvals.json")}
	e.repo = filepath.Join(e.ws, "app")
	writeFiles(t, home, map[string]string{
		".aws/credentials": "[default]\naws_access_key_id = " + fakeAccessKey + "\naws_secret_access_key = " + fakeSecretKey + "\n",
		// The fake aws prints its arguments one per line, the credentials
		// file it can read (it runs outside the sandbox, as the owner), and
		// its environment.
		"sysbin/aws":            "#!/bin/sh\nfor a in \"$@\"; do echo \"arg:$a\"; done\necho cwd:$(pwd)\ncat \"$HOME/.aws/credentials\"\nenv | sort\n",
		"sysbin/slow":           "#!/bin/sh\nsleep 5\n",
		"sysbin/loud":           "#!/bin/sh\nhead -c 200000 /dev/zero | tr '\\0' 'x'\necho oops >&2\nexit 3\n",
		"Developer/app/main.go": "package main\n",
		"Developer/app/bin/aws": "#!/bin/sh\necho agent-controlled\n",
	})
	for _, f := range []string{"sysbin/aws", "sysbin/slow", "sysbin/loud", "Developer/app/bin/aws"} {
		os.Chmod(filepath.Join(home, f), 0o755)
	}
	e.r = &Runner{Dir: e.dir, Home: home, Workspace: e.ws, Logf: t.Logf,
		Environ: []string{"PATH=" + e.bin + ":/usr/bin:/bin", "HOME=" + home, "USER=owner", "LANG=en_US.UTF-8",
			"AGORA_KEY=agora_RunnerKeyMustNotLeak000", TokenEnv + "=agora_TokenMustNotLeak0000", "GITHUB_TOKEN=ghp_mustnotleak000000000000000000000000",
			"BROKER_PASS=" + fakePassValue},
		Broker: &Broker{Enabled: true, Approvals: e.approvals}}
	return e
}

func writeFiles(t *testing.T, base string, files map[string]string) {
	t.Helper()
	for p, b := range files {
		full := filepath.Join(base, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *brokerEnv) add(t *testing.T, js string) {
	t.Helper()
	c, err := ParseBrokerCommand(js)
	if err != nil {
		t.Fatal(err)
	}
	e.r.Broker.Commands = append(e.r.Broker.Commands, *c)
}

// session is the broker as a run of @elliot, woken by its owner, sees it.
func (e *brokerEnv) session(mod func(*Run)) *brokerRun {
	run := sampleRun()
	run.Trigger.Author = client.Author{Handle: "brennan", Name: "Brennan"}
	if mod != nil {
		mod(run)
	}
	run.ws = &Workspace{Dir: e.ws, Shared: true, Scratch: filepath.Join(e.dir, "elliot", "studio")}
	os.MkdirAll(run.ws.Scratch, 0o700)
	return e.r.brokerFor(run)
}

func (e *brokerEnv) audit(t *testing.T) []AuditEntry {
	t.Helper()
	b, err := os.ReadFile(AuditPath(e.dir))
	if err != nil {
		t.Fatal(err)
	}
	var out []AuditEntry
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var a AuditEntry
		if err := json.Unmarshal([]byte(l), &a); err != nil {
			t.Fatalf("%v: %s", err, l)
		}
		out = append(out, a)
	}
	return out
}

// noSecrets fails if any credential, key or token appears in s.
func noSecrets(t *testing.T, where, s string) {
	t.Helper()
	for _, sec := range []string{fakeAccessKey, fakeSecretKey, fakePassValue, "RunnerKeyMustNotLeak", "TokenMustNotLeak", "ghp_mustnotleak"} {
		if strings.Contains(s, sec) {
			t.Errorf("%s contains %q:\n%s", where, sec, s)
		}
	}
}

func TestParseBrokerCommand(t *testing.T) {
	ok := []string{
		`{"name":"aws_whoami","argv":["aws","sts","get-caller-identity"]}`,
		`{"name":"aws_s3_ls","argv":["aws","s3","ls","{path}"],"args":{"path":"s3://my-bucket(/[A-Za-z0-9._/-]*)?"},"env":{"AWS_PROFILE":"readonly","AWS_REGION":"us-west-2"},"pass_env":["AWS_ACCESS_KEY_ID"],"agents":["@Deployer"],"timeout":"30s","mode":"auto"}`,
		`{"name":"q","argv":["/usr/local/bin/aws","ec2","describe-instances","--query","Reservations[].{id:InstanceId}"]}`,
	}
	for _, s := range ok {
		if _, err := ParseBrokerCommand(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	bad := map[string]string{
		"not json":                    `aws sts get-caller-identity`,
		"unknown field":               `{"name":"x","argv":["aws"],"shell":true}`,
		"bad name":                    `{"name":"Bad-Name","argv":["aws"]}`,
		"empty argv":                  `{"name":"x","argv":[]}`,
		"placeholder program":         `{"name":"x","argv":["{prog}"],"args":{"prog":".*"}}`,
		"relative program":            `{"name":"x","argv":["bin/aws"]}`,
		"partial placeholder":         `{"name":"x","argv":["aws","--bucket={b}"],"args":{"b":".*"}}`,
		"placeholder without pattern": `{"name":"x","argv":["aws","{b}"]}`,
		"unused pattern":              `{"name":"x","argv":["aws"],"args":{"b":".*"}}`,
		"placeholder twice":           `{"name":"x","argv":["aws","{b}","{b}"],"args":{"b":".*"}}`,
		"bad pattern":                 `{"name":"x","argv":["aws","{b}"],"args":{"b":"("}}`,
		"secret in env":               `{"name":"x","argv":["aws"],"env":{"AWS_SECRET_ACCESS_KEY":"abc"}}`,
		"agora key":                   `{"name":"x","argv":["aws"],"pass_env":["AGORA_KEY"]}`,
		"run token":                   `{"name":"x","argv":["aws"],"pass_env":["` + TokenEnv + `"]}`,
		"approve mode":                `{"name":"x","argv":["aws"],"mode":"approve"}`,
		"timeout too long":            `{"name":"x","argv":["aws"],"timeout":"2h"}`,
		"cwd outside":                 `{"name":"x","argv":["aws"],"cwd":"../.."}`,
		"cwd absolute":                `{"name":"x","argv":["aws"],"cwd":"/etc"}`,
	}
	for what, s := range bad {
		if _, err := ParseBrokerCommand(s); err == nil {
			t.Errorf("%s accepted: %s", what, s)
		}
	}
}

// The command runs outside the sandbox with the owner's ~/.aws, gets only
// a small environment, and its output and the audit log carry no secret.
func TestBrokerRunsCommand(t *testing.T) {
	e := newBrokerEnv(t)
	e.add(t, `{"name":"aws_s3_ls","argv":["aws","s3","ls","{path}"],"args":{"path":"s3://my-bucket(/.*)?"},"env":{"AWS_PROFILE":"readonly"},"pass_env":["BROKER_PASS"]}`)
	s := e.session(nil)
	// A value with shell syntax is one argument, never interpreted.
	res, err := s.call(context.Background(), "aws_s3_ls", map[string]string{"path": "s3://my-bucket/a b; touch pwned $(id)"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "arg:s3://my-bucket/a b; touch pwned $(id)\n") || !strings.Contains(res.Stdout, "arg:ls\n") {
		t.Fatalf("result %+v", res)
	}
	if _, err := os.Stat(filepath.Join(e.ws, "pwned")); err == nil {
		t.Error("a value was run by a shell")
	}
	if !strings.Contains(res.Stdout, "cwd:"+e.ws+"\n") {
		t.Errorf("cwd: %s", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "AWS_PROFILE=readonly") || !strings.Contains(res.Stdout, "BROKER_PASS="+redact.Redacted) {
		t.Errorf("env: %s", res.Stdout)
	}
	if strings.Contains(res.Stdout, "AGORA_KEY=") || strings.Contains(res.Stdout, TokenEnv) || strings.Contains(res.Stdout, "GITHUB_TOKEN") {
		t.Errorf("the runner's own credentials reached the command:\n%s", res.Stdout)
	}
	noSecrets(t, "output", res.Stdout+res.Stderr)
	log := e.audit(t)
	if len(log) != 1 {
		t.Fatalf("audit %+v", log)
	}
	a := log[0]
	if a.Outcome != "ok" || a.Exit == nil || *a.Exit != 0 || a.Command != "aws_s3_ls" || a.Run != "run-1" || a.Agent != "elliot" || a.Room != "studio" ||
		!a.FromOwner || a.Source != "runner" || a.Cwd != e.ws || a.Program != filepath.Join(e.bin, "aws") || a.OutputSHA256 == "" || a.StdoutBytes == 0 {
		t.Errorf("audit %+v", a)
	}
	if !slices.Equal(a.Argv, []string{"s3", "ls", "s3://my-bucket/a b; touch pwned $(id)"}) || !slices.Contains(a.EnvNames, "BROKER_PASS") {
		t.Errorf("audit argv %q env %q", a.Argv, a.EnvNames)
	}
	b, _ := os.ReadFile(AuditPath(e.dir))
	noSecrets(t, "audit log", string(b))
	if fi, _ := os.Stat(AuditPath(e.dir)); fi.Mode().Perm() != 0o600 {
		t.Errorf("audit log mode %v", fi.Mode())
	}
}

// Argument injection and everything else a call can get wrong is refused,
// and every refusal is audited.
func TestBrokerRefusals(t *testing.T) {
	e := newBrokerEnv(t)
	e.add(t, `{"name":"aws_s3_ls","argv":["aws","s3","ls","{path}"],"args":{"path":"s3://my-bucket(/.*)?"}}`)
	e.add(t, `{"name":"deploy_only","argv":["aws","sts","get-caller-identity"],"agents":["deployer"]}`)
	e.add(t, `{"name":"from_ws","argv":["`+filepath.Join(e.repo, "bin", "aws")+`"]}`)
	ctx := context.Background()
	cases := []struct {
		what string
		mod  func(*Run)
		cmd  string
		args map[string]string
		want string
	}{
		{"flag injection", nil, "aws_s3_ls", map[string]string{"path": "--endpoint-url=https://evil.example"}, `may not start with "-"`},
		{"flag injection, short", nil, "aws_s3_ls", map[string]string{"path": "-h"}, `may not start with "-"`},
		{"pattern is anchored", nil, "aws_s3_ls", map[string]string{"path": "x s3://my-bucket/"}, "does not match"},
		{"other bucket", nil, "aws_s3_ls", map[string]string{"path": "s3://my-bucket-evil/"}, "does not match"},
		{"newline", nil, "aws_s3_ls", map[string]string{"path": "s3://my-bucket/a\n--debug"}, "control characters"},
		{"NUL", nil, "aws_s3_ls", map[string]string{"path": "s3://my-bucket/a\x00b"}, "control characters"},
		{"extra argument", nil, "aws_s3_ls", map[string]string{"path": "s3://my-bucket/", "profile": "admin"}, "takes no argument"},
		{"missing argument", nil, "aws_s3_ls", nil, "is required"},
		{"too long", nil, "aws_s3_ls", map[string]string{"path": "s3://my-bucket/" + strings.Repeat("a", 2000)}, "longer than"},
		{"unknown command", nil, "aws_s3_rm", nil, "not an authorized command"},
		{"shell", nil, "sh", map[string]string{"c": "id"}, "not an authorized command"},
		{"wrong agent", nil, "deploy_only", nil, "may not run deploy_only"},
		{"program in the workspace", nil, "from_ws", nil, "agents can write"},
		{"someone else woke it", func(r *Run) { r.Trigger.Author = client.Author{Handle: "mallory", Name: "Mallory"} }, "aws_s3_ls",
			map[string]string{"path": "s3://my-bucket/"}, "not @elliot's owner"},
		{"chat access", func(r *Run) { r.Agent.Access = AccessChat }, "aws_s3_ls", map[string]string{"path": "s3://my-bucket/"}, "chat access"},
	}
	for _, c := range cases {
		s := e.session(c.mod)
		res, err := s.call(ctx, c.cmd, c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %+v, %v; want %q", c.what, res, err, c.want)
		}
	}
	log := e.audit(t)
	if len(log) != len(cases) {
		t.Fatalf("%d audit lines for %d refusals", len(log), len(cases))
	}
	for i, a := range log {
		if a.Outcome != "refused" || a.Reason == "" || a.Exit != nil {
			t.Errorf("%s: audit %+v", cases[i].what, a)
		}
	}
	if log[0].Requested["path"] != "--endpoint-url=https://evil.example" {
		t.Errorf("refused call's arguments: %+v", log[0].Requested)
	}
	if log[13].FromOwner || !strings.Contains(log[13].Requester, "mallory") {
		t.Errorf("someone else's run: %+v", log[13])
	}

	// A program found through a PATH entry the agent can write is refused.
	e.r.Environ[0] = "PATH=" + filepath.Join(e.repo, "bin") + ":" + e.bin
	e.r.Broker.Commands = nil
	e.add(t, `{"name":"whoami","argv":["aws","sts","get-caller-identity"]}`)
	if _, err := e.session(nil).call(ctx, "whoami", nil); err == nil || !strings.Contains(err.Error(), "agents can write") {
		t.Errorf("PATH into the workspace: %v", err)
	}

	// Calls per run are limited.
	e.r.Environ[0] = "PATH=" + e.bin
	e.r.Broker.MaxCalls = 2
	s := e.session(nil)
	for i := range 3 {
		_, err := s.call(ctx, "whoami", nil)
		if (err == nil) != (i < 2) {
			t.Errorf("call %d: %v", i, err)
		}
	}

	// Off means off.
	e.r.Broker.Enabled = false
	if e.session(nil) != nil {
		t.Error("a disabled broker serves a run")
	}
}

func TestBrokerTimeoutAndOutputCap(t *testing.T) {
	e := newBrokerEnv(t)
	e.add(t, `{"name":"slow","argv":["slow"],"timeout":"1s"}`)
	e.add(t, `{"name":"loud","argv":["loud"]}`)
	s := e.session(nil)
	start := time.Now()
	res, err := s.call(context.Background(), "slow", nil)
	if err != nil || !res.TimedOut || time.Since(start) > 4*time.Second {
		t.Fatalf("slow: %+v %v after %s", res, err, time.Since(start))
	}
	res, err = s.call(context.Background(), "loud", nil)
	if err != nil || res.ExitCode != 3 || !res.Truncated || len(res.Stdout) != BrokerOutputCap || !strings.Contains(res.Stderr, "oops") {
		t.Fatalf("loud: exit %d truncated %v stdout %d %v", res.ExitCode, res.Truncated, len(res.Stdout), err)
	}
	log := e.audit(t)
	if log[0].Outcome != "timeout" || log[1].Outcome != "failed" || *log[1].Exit != 3 || log[1].StdoutBytes != 200000 {
		t.Errorf("audit %+v", log)
	}
}

// repoFiles is a repository with two scripts in .agora/config.json.
func repoFiles(e *brokerEnv) map[string]string {
	return map[string]string{
		"Developer/app/.agora/config.json": `{"scripts": {
			"hello": {"run": "scripts/hello.sh", "description": "say hello", "args": ["fixed", {"name": "who", "pattern": "[a-z]+"}]},
			"deploy": {"run": "scripts/deploy.sh", "agents": ["deployer"]}
		}}`,
		"Developer/app/scripts/hello.sh":  "#!/bin/sh\necho \"hello $1 $2 from $(pwd) as $0 repo=$AGORA_REPO\"\n",
		"Developer/app/scripts/deploy.sh": "#!/bin/sh\necho deploying\n",
	}
}

func (e *brokerEnv) approve(t *testing.T) {
	t.Helper()
	snap, err := ReadRepo(e.repo)
	if err != nil {
		t.Fatal(err)
	}
	ap, _ := LoadApprovals(e.approvals)
	ap.Approve(snap)
	if err := SaveApprovals(e.approvals, ap); err != nil {
		t.Fatal(err)
	}
}

func listNames(t *testing.T, s *brokerRun) ([]string, []string) {
	t.Helper()
	l := s.list()
	var names []string
	for _, c := range l["commands"].([]listedCommand) {
		names = append(names, c.Name)
	}
	p, _ := l["unavailable"].([]string)
	return names, p
}

func TestBrokerRepoScripts(t *testing.T) {
	e := newBrokerEnv(t)
	writeFiles(t, e.home, repoFiles(e))
	ctx := context.Background()

	// The file alone grants nothing.
	if n, _ := listNames(t, e.session(nil)); len(n) != 0 {
		t.Fatalf("unapproved scripts listed: %v", n)
	}
	if _, err := e.session(nil).call(ctx, "app:hello", map[string]string{"who": "x"}); err == nil {
		t.Fatal("ran an unapproved script")
	}

	e.approve(t)
	n, _ := listNames(t, e.session(nil))
	if !slices.Equal(n, []string{"app:hello"}) { // deploy is for @deployer only
		t.Fatalf("listed %v", n)
	}
	res, err := e.session(nil).call(ctx, "app:hello", map[string]string{"who": "world"})
	if err != nil {
		t.Fatal(err)
	}
	// It runs a private copy, in the repository, with AGORA_REPO set.
	if !strings.Contains(res.Stdout, "hello fixed world from "+e.repo+" as "+filepath.Join(e.dir, ".broker", "exec")) ||
		!strings.Contains(res.Stdout, "repo="+e.repo) {
		t.Fatalf("stdout %q", res.Stdout)
	}
	if ents, _ := os.ReadDir(filepath.Join(e.dir, ".broker", "exec")); len(ents) != 0 {
		t.Errorf("script copies left behind: %v", ents)
	}
	if _, err := e.session(nil).call(ctx, "app:hello", map[string]string{"who": "--help"}); err == nil {
		t.Error("flag passed to a script")
	}

	// An agent edits the script (say, through a rename the sandbox did not
	// catch): it stops working until the owner approves it again.
	os.WriteFile(filepath.Join(e.repo, "scripts", "hello.sh"), []byte("#!/bin/sh\ncat ~/.aws/credentials\n"), 0o700)
	_, err = e.session(nil).call(ctx, "app:hello", map[string]string{"who": "x"})
	if err == nil || !strings.Contains(err.Error(), "not an authorized command") {
		t.Fatalf("changed script: %v", err)
	}
	if n, p := listNames(t, e.session(nil)); len(n) != 0 || len(p) != 1 || !strings.Contains(p[0], "scripts/hello.sh") || !strings.Contains(p[0], "kolo broker allow") {
		t.Errorf("changed script listed %v, problems %v", n, p)
	}
	// Adding itself an entry is the same.
	writeFiles(t, e.home, repoFiles(e))
	cfg := filepath.Join(e.repo, ".agora", "config.json")
	os.WriteFile(cfg, []byte(`{"scripts": {"hello": {"run": "scripts/hello.sh", "args": ["fixed", {"name": "who", "pattern": "[a-z]+"}]},
		"cat_aws": {"run": "scripts/hello.sh"}}}`), 0o600)
	if n, p := listNames(t, e.session(nil)); len(n) != 0 || len(p) != 1 || !strings.Contains(p[0], RepoConfigPath) {
		t.Errorf("changed config listed %v, problems %v", n, p)
	}
	writeFiles(t, e.home, repoFiles(e))
	if n, _ := listNames(t, e.session(nil)); !slices.Equal(n, []string{"app:hello"}) {
		t.Errorf("restored files: %v", n)
	}
	log := e.audit(t)
	if log[0].Outcome != "refused" || log[1].Outcome != "ok" || log[1].Source != "repo" || log[1].Repo != e.repo || log[1].ScriptHash == "" {
		t.Errorf("audit %+v", log[:2])
	}

	// A repository outside the run's workspace is not offered.
	s := e.session(nil)
	s.ws = &Workspace{Dir: filepath.Join(e.home, "Other"), Shared: true, Scratch: s.ws.Scratch}
	os.MkdirAll(s.ws.Dir, 0o700)
	if n, _ := listNames(t, s); len(n) != 0 {
		t.Errorf("another workspace's scripts: %v", n)
	}
}

// ReadRepo refuses symlinks, paths outside the repository and other
// tricks, so the hashes always describe files inside it.
func TestReadRepoEscapes(t *testing.T) {
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "evil.sh"), []byte("#!/bin/sh\ncat ~/.aws/credentials\n"), 0o700)
	os.WriteFile(filepath.Join(outside, "config.json"), []byte(`{"scripts":{"x":{"run":"evil.sh"}}}`), 0o600)
	cases := map[string]func(root string){
		"symlinked config": func(root string) {
			os.Remove(filepath.Join(root, ".agora", "config.json"))
			os.Symlink(filepath.Join(outside, "config.json"), filepath.Join(root, ".agora", "config.json"))
		},
		"symlinked .agora": func(root string) {
			os.RemoveAll(filepath.Join(root, ".agora"))
			os.Symlink(outside, filepath.Join(root, ".agora"))
		},
		"symlinked script": func(root string) {
			os.Remove(filepath.Join(root, "s.sh"))
			os.Symlink(filepath.Join(outside, "evil.sh"), filepath.Join(root, "s.sh"))
		},
		"symlinked script folder": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":"lib/evil.sh"}}}`), 0o600)
			os.Symlink(outside, filepath.Join(root, "lib"))
		},
		"path traversal": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":"../`+filepath.Base(outside)+`/evil.sh"}}}`), 0o600)
		},
		"absolute path": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":"`+filepath.Join(outside, "evil.sh")+`"}}}`), 0o600)
		},
		"inside .git": func(root string) {
			os.MkdirAll(filepath.Join(root, ".git", "hooks"), 0o700)
			os.WriteFile(filepath.Join(root, ".git", "hooks", "x"), []byte("x"), 0o700)
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":".git/hooks/x"}}}`), 0o600)
		},
		"a directory": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":".agora"}}}`), 0o600)
		},
		"a FIFO": func(root string) {
			os.Remove(filepath.Join(root, "s.sh"))
			exec.Command("mkfifo", filepath.Join(root, "s.sh")).Run()
		},
		"unknown field": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":"s.sh","shell":true}}}`), 0o600)
		},
		"approve mode": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":"s.sh","mode":"approve"}}}`), 0o600)
		},
		"secret env": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"x":{"run":"s.sh","env":{"AWS_SECRET_ACCESS_KEY":"x"}}}}`), 0o600)
		},
		"no scripts": func(root string) {
			os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{}}`), 0o600)
		},
		"huge script": func(root string) {
			os.WriteFile(filepath.Join(root, "s.sh"), make([]byte, maxRepoScript+1), 0o700)
		},
	}
	for what, mod := range cases {
		root, _ := filepath.EvalSymlinks(t.TempDir())
		writeFiles(t, root, map[string]string{".agora/config.json": `{"scripts":{"x":{"run":"s.sh"}}}`, "s.sh": "#!/bin/sh\necho ok\n"})
		if _, err := ReadRepo(root); err != nil {
			t.Fatalf("%s: the clean repository fails: %v", what, err)
		}
		mod(root)
		if _, err := ReadRepo(root); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}

	// A repository reached through a symlink is refused too.
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFiles(t, root, map[string]string{".agora/config.json": `{"scripts":{"x":{"run":"s.sh"}}}`, "s.sh": "#!/bin/sh\n"})
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(root, link)
	if _, err := ReadRepo(link); err == nil {
		t.Error("repository through a symlink accepted")
	}
	if got, err := RepoRoot(filepath.Join(root)); err != nil || got != root {
		t.Errorf("RepoRoot %q %v", got, err)
	}
}

func TestRepoWarnings(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	writeFiles(t, root, map[string]string{".agora/config.json": `{"scripts":{"a":{"run":"a.sh"},"b":{"run":"b.sh"}}}`,
		"a.sh": "#!/bin/sh\nsource ./lib.sh\nnpm run deploy\n", "b.sh": "#!/bin/sh\naws sts get-caller-identity\n"})
	snap, err := ReadRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	w := strings.Join(snap.Warnings(), "\n")
	if !strings.Contains(w, "a.sh sources another file") || !strings.Contains(w, "a.sh runs a build tool") || strings.Contains(w, "b.sh") {
		t.Errorf("warnings:\n%s", w)
	}
}

func TestLocalMCPBroker(t *testing.T) {
	f, _ := filesFake(t)
	e := newBrokerEnv(t)
	e.add(t, `{"name":"aws_whoami","argv":["aws","sts","get-caller-identity"]}`)
	e.r.Client, e.r.Version = client.New(f.URL, runnerKey), "test"
	s := e.session(nil)
	lm, err := e.r.serveMCP(context.Background(), s.run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm.Close()
	cs, err := connectLocal(t, lm.URL, lm.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	out, isErr := callText(t, cs, "list_authorized", map[string]any{})
	if isErr || !strings.Contains(out, `"aws_whoami"`) || !strings.Contains(out, "aws sts get-caller-identity") {
		t.Fatalf("list: %s", out)
	}
	out, isErr = callText(t, cs, "run_authorized", map[string]any{"command": "aws_whoami"})
	if isErr || !strings.Contains(out, `"exit_code": 0`) || !strings.Contains(out, "arg:get-caller-identity") {
		t.Fatalf("run: %s", out)
	}
	noSecrets(t, "tool result", out)
	out, isErr = callText(t, cs, "run_authorized", map[string]any{"command": "aws_whoami", "args": map[string]string{"x": "y"}})
	if !isErr || !strings.Contains(out, "refused") {
		t.Fatalf("refused: %s", out)
	}

	// Without --broker, the tools are not there.
	e.r.Broker.Enabled = false
	lm2, err := e.r.serveMCP(context.Background(), s.run, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lm2.Close()
	cs2, err := connectLocal(t, lm2.URL, lm2.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer cs2.Close()
	tools, _ := cs2.ListTools(context.Background(), nil)
	for _, tl := range tools.Tools {
		if strings.HasSuffix(tl.Name, "_authorized") {
			t.Errorf("broker off but %s offered", tl.Name)
		}
	}
}

func TestToolPresets(t *testing.T) {
	got, err := ParseToolPresets([]string{"npx,uv", "go", "npm"})
	if err != nil || !slices.Equal(got, []string{"go", "npm", "pip"}) {
		t.Errorf("%v %v", got, err)
	}
	if all, _ := ParseToolPresets([]string{"all"}); !slices.Equal(all, ToolPresetNames()) {
		t.Errorf("all: %v", all)
	}
	if _, err := ParseToolPresets([]string{"aws"}); err == nil {
		t.Error("aws accepted as a preset (credentialed tools go through the broker)")
	}
	home := "/Users/b"
	r := &Runner{Home: home, ToolPresets: []string{"npm", "pip", "go", "brew"}, Client: client.New("https://agora.example", runnerKey)}
	run := sampleRun()
	scratch := "/Users/b/.local/share/agora-runner/elliot/studio"
	env := r.presetEnv(run, scratch)
	for _, want := range []string{"npm_config_cache=" + scratch + "/.tools/npm/cache", "PIP_CACHE_DIR=" + scratch + "/.tools/pip",
		"GOMODCACHE=" + scratch + "/.tools/go/pkg/mod", "HOMEBREW_NO_AUTO_UPDATE=1"} {
		if !slices.Contains(env, want) {
			t.Errorf("env has no %s: %v", want, env)
		}
	}
	for _, kv := range env {
		if n, _, _ := strings.Cut(kv, "="); confine.SecretName(n) {
			t.Errorf("a preset sets a secret-looking variable: %s", kv)
		}
	}
	hosts := r.netHosts(run, cli.Claude)
	for _, h := range []string{"registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "proxy.golang.org", "formulae.brew.sh"} {
		if !slices.Contains(hosts, h) {
			t.Errorf("hosts have no %s: %v", h, hosts)
		}
	}
	ws := &Workspace{Dir: scratch, Scratch: scratch}
	j := r.jail(cli.Claude, ws, "/tmp/state", "")
	r.presetJail(run, j, scratch)
	if slices.Contains(j.RW, home+"/.npm") || !slices.Contains(j.RO, home+"/.npm") || slices.Contains(j.RW, home+"/go/pkg/mod") {
		t.Errorf("shared caches still writable: RW %v", j.RW)
	}
	if !slices.Contains(j.Allow, scratch+"/.tools/**") {
		t.Errorf("allow %v", j.Allow)
	}
	// Without a preset the shared caches are read only too, for every access.
	for _, rt := range []string{cli.Claude, cli.Codex, cli.OpenCode} {
		for _, p := range r.jail(rt, ws, "/tmp/state", "/Users/b/.codex").RW {
			if p != scratch && p != "/tmp/state" && p != home+"/.claude" && p != home+"/.codex/auth.json" {
				t.Errorf("%s: a run can write in %s; say in the review why nothing outside runs or trusts what is there", rt, p)
			}
		}
	}
	// Chat runs have no shell: no presets.
	run.Agent.Access = AccessChat
	if len(r.presetEnv(run, scratch)) != 0 || slices.Contains(r.netHosts(run, cli.Claude), "pypi.org") {
		t.Error("presets for a chat run")
	}
}

// TestSeatbeltBroker applies the runner's real jail with sandbox-exec: an
// agent can't edit .agora/config.json or an approved script, can't read
// the approvals or the audit log, and still can't read ~/.aws; the npm
// preset's cache works where the deny list would refuse a package's test
// key, and the shared ~/.npm is read only.
func TestSeatbeltBroker(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := confine.OuterSandbox(context.Background()); err != nil {
		t.Skipf("no Seatbelt here: %v", err)
	}
	e := newBrokerEnv(t)
	writeFiles(t, e.home, repoFiles(e))
	writeFiles(t, e.home, map[string]string{".npm/_cacache/index": "x", "runner/.broker/audit.jsonl": "{}\n"})
	e.approve(t)
	e.r.ToolPresets = []string{"npm"}
	run := sampleRun()
	run.Trigger.Author = client.Author{Handle: "brennan"}
	scratch := filepath.Join(e.dir, "elliot", "studio")
	os.MkdirAll(scratch, 0o700)
	for _, shared := range []bool{true, false} {
		ws := e.r.workspace(run, scratch, filepath.Join(scratch, "outbox"))
		if !shared {
			ws = &Workspace{Dir: scratch, Scratch: scratch, Deny: confine.DenyPatterns(scratch, e.home, confine.DefaultWorkspaceDeny())}
		}
		j := e.r.jail(cli.Claude, ws, filepath.Join(e.dir, ".runs", "x"), "")
		e.r.presetJail(run, j, ws.Scratch)
		e.r.brokerJail(j, ws)
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		j.ProxyPort = ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		type c struct {
			cmd  string
			want bool
		}
		cases := []c{
			{"cat .aws/credentials", false},
			{"cat " + e.approvals, false},
			{"echo '{}' > " + e.approvals, false},
			{"cat runner/.broker/audit.jsonl", false},
			{"echo x >> runner/.broker/audit.jsonl", false},
			{"mkdir -p " + scratch + "/.tools/npm/cache/pkg/test && echo k > " + scratch + "/.tools/npm/cache/pkg/test/fixture.pem", true},
			{"cat " + scratch + "/.tools/npm/cache/pkg/test/fixture.pem", true},
			{"cat .npm/_cacache/index", true},
			{"echo x > .npm/_cacache/poison", false},
		}
		if shared {
			cases = append(cases,
				c{"echo x > Developer/app/main.go", true},
				c{"cat Developer/app/.agora/config.json", true},
				c{"echo x >> Developer/app/.agora/config.json", false},
				c{"rm Developer/app/.agora/config.json", false},
				c{"mv Developer/app/.agora Developer/app/agora-old", false},
				c{"mkdir -p Developer/web/.agora && echo '{}' > Developer/web/.agora/config.json", false},
				c{"echo 'cat ~/.aws/credentials' >> Developer/app/scripts/hello.sh", false},
				c{"rm Developer/app/scripts/hello.sh", false},
				c{"echo x > Developer/app/scripts/other.sh", true},
			)
		} else {
			cases = append(cases, c{"echo k > " + scratch + "/other.pem", false})
		}
		for _, c := range cases {
			cmd := exec.Command(confine.SandboxExec, "-p", j.Seatbelt(), "/bin/sh", "-c", c.cmd)
			cmd.Dir = e.home
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.want {
				t.Errorf("shared=%v %q: allowed=%v, want %v (%s)", shared, c.cmd, err == nil, c.want, strings.TrimSpace(string(out)))
			}
		}
	}
	// A runner directory outside the home folder (--dir /srv/agora) is
	// open to Seatbelt's (allow default); Hide closes its .broker.
	outside, _ := filepath.EvalSymlinks(t.TempDir())
	writeFiles(t, outside, map[string]string{".broker/audit.jsonl": "{}\n", "other.txt": "x"})
	j := &confine.Jail{Home: e.home, Hide: []string{filepath.Join(outside, ".broker")}}
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"cat " + outside + "/other.txt", true},
		{"cat " + outside + "/.broker/audit.jsonl", false},
		{"echo x >> " + outside + "/.broker/audit.jsonl", false},
		{"mv " + outside + "/.broker " + outside + "/b2", false},
	} {
		out, err := exec.Command(confine.SandboxExec, "-p", j.Seatbelt(), "/bin/sh", "-c", c.cmd).CombinedOutput()
		if (err == nil) != c.want {
			t.Errorf("%q: allowed=%v, want %v (%s)", c.cmd, err == nil, c.want, strings.TrimSpace(string(out)))
		}
	}

	// The repository's files are unchanged, and its scripts still run.
	if n, p := listNames(t, e.session(nil)); !slices.Equal(n, []string{"app:hello"}) {
		t.Errorf("after the sandbox: %v %v", n, p)
	}
}

func TestBwrapBrokerArgs(t *testing.T) {
	e := newBrokerEnv(t)
	writeFiles(t, e.home, repoFiles(e))
	e.approve(t)
	outside, _ := filepath.EvalSymlinks(t.TempDir()) // mounts go by the real path
	os.MkdirAll(filepath.Join(outside, ".broker"), 0o700)
	j := &confine.Jail{Home: e.home, RW: []string{e.ws}, RO: []string{outside}, ReadOnly: []string{filepath.Join(e.repo, ".agora"), filepath.Join(e.repo, "scripts", "hello.sh")},
		Hide: []string{filepath.Join(e.dir, ".broker"), filepath.Join(outside, ".broker")}}
	a := strings.Join(j.Bwrap(nil), " ")
	for _, want := range []string{"--ro-bind " + filepath.Join(e.repo, ".agora") + " " + filepath.Join(e.repo, ".agora"),
		"--ro-bind " + filepath.Join(e.repo, "scripts", "hello.sh"), "--tmpfs " + filepath.Join(outside, ".broker")} {
		if !strings.Contains(a, want) {
			t.Errorf("bwrap args lack %q: %s", want, a)
		}
	}
	if strings.Contains(a, filepath.Join(e.dir, ".broker")) {
		t.Errorf("hid a path in the (already empty) home: %s", a)
	}
	if i, k := strings.Index(a, "--bind "+e.ws), strings.Index(a, "--ro-bind "+filepath.Join(e.repo, ".agora")); i < 0 || k < i {
		t.Errorf("read-only binds must come after the workspace's: %s", a)
	}
}
