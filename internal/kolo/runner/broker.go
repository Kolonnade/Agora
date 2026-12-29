package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/redact"
)

// The command broker (0022) runs a few commands the machine's owner has
// allowed, outside the sandbox, on an agent's behalf: credentialed CLIs
// such as aws or gh, which never get their credentials inside the sandbox,
// and scripts a repository lists in .agora/config.json once the owner has
// approved them with `kolo broker allow`. The agent asks through two MCP
// tools on the run's local MCP server (list_authorized, run_authorized).
//
// Every call is checked against a fixed argument template (no shell, no
// free-form flags), runs with a small environment, a fixed working
// directory, a timeout and capped output, and is written to an append-only
// audit log under the runner directory, refused calls included. Nothing
// runs unless the owner turned the broker on (--broker) and configured a
// command or approved a repository. See docs/broker.md.

// BrokerCommand is one command the owner allows, as given to
// --broker-command (JSON) and saved with kolo config set
// --runner-broker-command.
type BrokerCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Argv is the program and its arguments. An element "{name}" is
	// replaced by the agent's value for name, which must match Args[name].
	Argv []string `json:"argv"`
	// Args are the patterns (regular expressions, matched in full) for the
	// placeholders in Argv.
	Args map[string]string `json:"args,omitempty"`
	// Env sets non-secret variables (AWS_PROFILE, AWS_REGION).
	Env map[string]string `json:"env,omitempty"`
	// PassEnv names variables passed from the runner's own environment
	// (credentials); their values are redacted from the output.
	PassEnv []string `json:"pass_env,omitempty"`
	// Agents are the handles that may call it; empty means every agent
	// this runner serves (all the owner's).
	Agents []string `json:"agents,omitempty"`
	// Timeout is a Go duration (default 60s, at most 10m).
	Timeout string `json:"timeout,omitempty"`
	// Cwd is the working directory, relative to the run's workspace
	// (default: the workspace itself).
	Cwd string `json:"cwd,omitempty"`
	// Mode must be empty or "auto": approve mode (the owner approves each
	// call in Agora) is not built yet.
	Mode string `json:"mode,omitempty"`
}

const (
	brokerDefaultTimeout = 60 * time.Second
	brokerMaxTimeout     = 10 * time.Minute
	// BrokerOutputCap bounds what one call returns from stdout and from
	// stderr (each); the rest is counted, hashed and dropped.
	BrokerOutputCap = 64 << 10
	// DefaultBrokerMaxCalls bounds the calls one run may make.
	DefaultBrokerMaxCalls = 30
	brokerMaxValue        = 1024
)

var (
	brokerNameRE  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	brokerParamRE = regexp.MustCompile(`^\{([a-z][a-z0-9_]{0,31})\}$`)
	// brokerPartialRE is a placeholder inside a longer argument, which is
	// refused ("--bucket={b}"): values are always whole arguments.
	brokerPartialRE = regexp.MustCompile(`\{[a-z][a-z0-9_]*\}`)
)

// brokerTool is a command ready to run: from the runner's configuration
// or from an approved repository's .agora/config.json.
type brokerTool struct {
	name, desc string
	source     string // "runner" or "repo"
	// program is argv[0] for a runner command, the script's path relative
	// to the repository for a repo script.
	program string
	argv    []argSpec // the arguments after the program
	params  map[string]*regexp.Regexp
	pattern map[string]string // as written, for list_authorized
	env     []string          // NAME=VALUE
	passEnv []string
	agents  []string
	timeout time.Duration
	cwd     string // runner: relative to the workspace
	repo    string // repo: the repository's root (absolute)
}

type argSpec struct{ lit, param string }

// ParseBrokerCommand reads and checks one --broker-command value.
func ParseBrokerCommand(s string) (*BrokerCommand, error) {
	var c BrokerCommand
	d := json.NewDecoder(strings.NewReader(s))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return nil, fmt.Errorf("not a broker command (want JSON like {\"name\":\"aws_whoami\",\"argv\":[\"aws\",\"sts\",\"get-caller-identity\"]}): %v", err)
	}
	if _, err := c.compile(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *BrokerCommand) compile() (*brokerTool, error) {
	if !brokerNameRE.MatchString(c.Name) {
		return nil, fmt.Errorf("broker command name %q: use lower-case letters, digits and _ (starting with a letter)", c.Name)
	}
	fail := func(f string, a ...any) (*brokerTool, error) {
		return nil, fmt.Errorf("broker command %s: "+f, append([]any{c.Name}, a...)...)
	}
	if len(c.Argv) == 0 {
		return fail("argv is empty")
	}
	prog := c.Argv[0]
	if prog == "" || brokerParamRE.MatchString(prog) || strings.ContainsAny(prog, "{}") {
		return fail("the program (argv[0]) must be fixed")
	}
	if strings.Contains(prog, "/") && !filepath.IsAbs(prog) {
		return fail("the program %q must be a name looked up in the runner's PATH or an absolute path", prog)
	}
	t := &brokerTool{name: c.Name, desc: c.Description, source: "runner", program: prog, agents: normHandles(c.Agents)}
	if err := t.setArgs(c.Argv[1:], c.Args); err != nil {
		return fail("%v", err)
	}
	var err error
	if t.env, err = checkBrokerEnv(c.Env); err != nil {
		return fail("%v", err)
	}
	for _, n := range c.PassEnv {
		if neverPassed(n) {
			return fail("pass_env %q: not a variable kolo may pass", n)
		}
		t.passEnv = append(t.passEnv, n)
	}
	if t.timeout, err = brokerTimeout(c.Timeout); err != nil {
		return fail("%v", err)
	}
	if c.Cwd != "" {
		if !filepath.IsLocal(c.Cwd) {
			return fail("cwd %q must be a path inside the workspace", c.Cwd)
		}
		t.cwd = filepath.Clean(c.Cwd)
	}
	if err := checkMode(c.Mode); err != nil {
		return fail("%v", err)
	}
	return t, nil
}

func checkMode(m string) error {
	switch m {
	case "", "auto":
		return nil
	case "approve":
		return errors.New(`mode "approve" (the owner approves each call in Agora) is not available yet; leave mode out, and allow only commands that are safe to run whenever an agent asks`)
	}
	return fmt.Errorf("unknown mode %q", m)
}

// setArgs compiles the arguments after the program: literals, and
// whole-argument placeholders, each with a pattern. Every pattern must be
// used, and every placeholder must have one.
func (t *brokerTool) setArgs(argv []string, patterns map[string]string) error {
	t.params, t.pattern = map[string]*regexp.Regexp{}, map[string]string{}
	used := map[string]bool{}
	for _, a := range argv {
		if m := brokerParamRE.FindStringSubmatch(a); m != nil {
			p, ok := patterns[m[1]]
			if !ok {
				return fmt.Errorf("argument {%s} has no pattern in args", m[1])
			}
			if used[m[1]] {
				return fmt.Errorf("argument {%s} is used twice", m[1])
			}
			used[m[1]] = true
			re, err := regexp.Compile(`^(?:` + p + `)$`)
			if err != nil {
				return fmt.Errorf("pattern for %s: %v", m[1], err)
			}
			t.params[m[1]], t.pattern[m[1]] = re, p
			t.argv = append(t.argv, argSpec{param: m[1]})
			continue
		}
		if brokerPartialRE.MatchString(a) {
			return fmt.Errorf("argument %q: a placeholder must be a whole argument, like \"{bucket}\"", a)
		}
		if strings.ContainsRune(a, 0) {
			return errors.New("an argument contains a NUL byte")
		}
		t.argv = append(t.argv, argSpec{lit: a})
	}
	for n := range patterns {
		if !used[n] {
			return fmt.Errorf("args.%s is not used in argv", n)
		}
	}
	return nil
}

func checkBrokerEnv(env map[string]string) ([]string, error) {
	var out []string
	for _, n := range slices.Sorted(maps.Keys(env)) {
		v := env[n]
		switch {
		case neverPassed(n):
			return nil, fmt.Errorf("env %q: not a variable kolo may set", n)
		case confine.SecretName(n) && !nonSecretAWS(n):
			return nil, fmt.Errorf("env %s looks like a secret: list it in pass_env so its value stays in the runner's environment, not in the configuration", n)
		case strings.ContainsRune(v, 0):
			return nil, fmt.Errorf("env %s contains a NUL byte", n)
		}
		out = append(out, n+"="+v)
	}
	return out, nil
}

// nonSecretAWS are AWS_* settings that name things rather than grant
// access: fine to write into the configuration.
func nonSecretAWS(n string) bool {
	switch n {
	case "AWS_PROFILE", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_DEFAULT_OUTPUT", "AWS_PAGER", "AWS_CONFIG_FILE",
		"AWS_SHARED_CREDENTIALS_FILE", "AWS_SDK_LOAD_CONFIG", "AWS_RETRY_MODE", "AWS_MAX_ATTEMPTS", "AWS_CLI_AUTO_PROMPT":
		return true
	}
	return false
}

func brokerTimeout(s string) (time.Duration, error) {
	if s == "" {
		return brokerDefaultTimeout, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("timeout %q: %v", s, err)
	}
	if d < time.Second || d > brokerMaxTimeout {
		return 0, fmt.Errorf("timeout %s: must be between 1s and %s", d, brokerMaxTimeout)
	}
	return d, nil
}

func normHandles(hs []string) []string {
	var out []string
	for _, h := range hs {
		if h = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(h), "@")); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// checkValue vets one value an agent gave for a placeholder. Values never
// start with "-" (no smuggled flags), have no control characters, and
// match the placeholder's pattern in full.
func checkValue(name, v string, re *regexp.Regexp) error {
	switch {
	case len(v) > brokerMaxValue:
		return fmt.Errorf("%s is longer than %d bytes", name, brokerMaxValue)
	case !utf8.ValidString(v):
		return fmt.Errorf("%s is not valid UTF-8", name)
	case strings.HasPrefix(v, "-"):
		return fmt.Errorf("%s may not start with \"-\" (values are never options)", name)
	case strings.IndexFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0:
		return fmt.Errorf("%s contains control characters", name)
	case !re.MatchString(v):
		return fmt.Errorf("%s does not match the allowed pattern %s", name, re.String())
	}
	return nil
}

// expand builds the arguments after the program from the agent's values.
func (t *brokerTool) expand(args map[string]string) ([]string, error) {
	for k := range args {
		if _, ok := t.params[k]; !ok {
			return nil, fmt.Errorf("%s takes no argument %q", t.name, k)
		}
	}
	var out []string
	for _, a := range t.argv {
		if a.param == "" {
			out = append(out, a.lit)
			continue
		}
		v, ok := args[a.param]
		if !ok {
			return nil, fmt.Errorf("argument %s is required", a.param)
		}
		if err := checkValue(a.param, v, t.params[a.param]); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (t *brokerTool) allows(handle string) bool {
	return len(t.agents) == 0 || slices.Contains(t.agents, strings.ToLower(handle))
}

// Broker is the runner's command broker.
type Broker struct {
	// Enabled turns it on (--broker). Off, no broker tool is offered.
	Enabled bool
	// Commands are the owner's commands (--broker-command).
	Commands []BrokerCommand
	// Approvals is the file `kolo broker allow` writes
	// (~/.config/kolo/broker-approvals.json); "" means no repository
	// scripts.
	Approvals string
	// MaxCalls bounds the calls per run (default DefaultBrokerMaxCalls).
	MaxCalls int

	auditMu sync.Mutex
}

// AuditPath is the broker's audit log under a runner directory.
func AuditPath(runnerDir string) string { return filepath.Join(runnerDir, ".broker", "audit.jsonl") }

func (b *Broker) on() bool { return b != nil && b.Enabled }

// brokerRun is the broker as one run sees it.
type brokerRun struct {
	b   *Broker
	r   *Runner
	run *Run
	ws  *Workspace
	// dir is <runner dir>/.broker: the audit log and the private copies of
	// scripts being run. The sandbox hides it.
	dir     string
	mu      sync.Mutex
	calls   int
	secrets []string // values of pass_env variables, for redaction
}

func (r *Runner) brokerFor(run *Run) *brokerRun {
	if !r.Broker.on() {
		return nil
	}
	return &brokerRun{b: r.Broker, r: r, run: run, ws: run.ws, dir: filepath.Join(r.Dir, ".broker")}
}

// brokerJail closes the broker's own files to the sandbox: the audit log
// and script copies under <dir>/.broker and the approvals file are hidden
// (they are in the closed home folder by default; this holds wherever
// they are), and with the broker on, the approved repositories' .agora
// folders and scripts in the workspace are read only, for every access
// level.
func (r *Runner) brokerJail(j *confine.Jail, ws *Workspace) {
	if r.Dir != "" {
		j.Hide = append(j.Hide, filepath.Join(r.Dir, ".broker"))
	}
	if r.MCPKeysFile != "" {
		j.Hide = append(j.Hide, r.MCPKeysFile)
	}
	if r.Broker == nil || r.Broker.Approvals == "" {
		return
	}
	j.Hide = append(j.Hide, r.Broker.Approvals)
	if r.Broker.Enabled && ws != nil && ws.Shared {
		wsReal := ws.Dir
		if x, err := filepath.EvalSymlinks(ws.Dir); err == nil {
			wsReal = x
		}
		j.ReadOnly = append(j.ReadOnly, approvedScripts(r.Broker.Approvals, wsReal)...)
	}
}

// refusal says why this run may not use the broker at all, or "".
func (s *brokerRun) refusal() string {
	switch {
	case s.run.access() == AccessChat:
		return fmt.Sprintf("@%s runs with chat access (no commands)", s.run.Agent.Handle)
	case !s.run.FromOwner():
		return fmt.Sprintf("%s woke this run, not @%s's owner: authorized commands run only for the owner and the owner's own agents", s.run.Requester(), s.run.Agent.Handle)
	case s.ws == nil:
		return "the run has no workspace"
	}
	return ""
}

// tools are the commands this run may see: the owner's, and those of the
// approved repositories in the run's workspace. problems names
// repositories whose scripts changed since they were approved.
func (s *brokerRun) tools() (tools []*brokerTool, problems []string) {
	for i := range s.b.Commands {
		t, err := s.b.Commands[i].compile()
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		tools = append(tools, t)
	}
	if s.b.Approvals != "" && s.ws != nil && s.ws.Shared {
		rt, rp := repoTools(s.b.Approvals, s.ws.Dir)
		tools, problems = append(tools, rt...), append(problems, rp...)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].name < tools[j].name })
	return tools, problems
}

// AuditEntry is one line of the broker's audit log. It never holds an
// environment value or unredacted output.
type AuditEntry struct {
	Time        time.Time `json:"time"`
	Run         string    `json:"run"`
	Agent       string    `json:"agent"`
	Room        string    `json:"room"`
	Trigger     string    `json:"trigger,omitempty"`
	Requester   string    `json:"requester"`
	FromOwner   bool      `json:"from_owner"`
	Command     string    `json:"command"`
	Source      string    `json:"source,omitempty"`
	Repo        string    `json:"repo,omitempty"`
	ScriptHash  string    `json:"script_sha256,omitempty"`
	Program     string    `json:"program,omitempty"`
	Argv        []string  `json:"argv,omitempty"`
	Cwd         string    `json:"cwd,omitempty"`
	EnvNames    []string  `json:"env_names,omitempty"`
	Outcome     string    `json:"outcome"` // ok, failed, timeout, refused, error
	Reason      string    `json:"reason,omitempty"`
	Exit        *int      `json:"exit_code,omitempty"`
	DurationMS  int64     `json:"duration_ms"`
	StdoutBytes int64     `json:"stdout_bytes"`
	StderrBytes int64     `json:"stderr_bytes"`
	// Requested are the values the agent gave, for a refused call
	// (redacted, shortened).
	Requested map[string]string `json:"requested_args,omitempty"`
	// OutputSHA256 is the hash of what the agent was given (redacted).
	OutputSHA256 string `json:"output_sha256,omitempty"`
}

// audit appends e to the log (0600, O_APPEND, one JSON object a line) and
// logs a line without values.
func (s *brokerRun) audit(e AuditEntry) {
	e.Time = time.Now().UTC()
	e.Run, e.Agent, e.Room, e.Trigger = s.run.ID, s.run.Agent.Handle, s.run.roomRef(), s.run.Trigger.ID
	e.Requester, e.FromOwner = s.run.Requester(), s.run.FromOwner()
	e.Reason, _ = Redact(e.Reason)
	for i, a := range e.Argv {
		e.Argv[i] = s.redact(a)
	}
	b, err := json.Marshal(e)
	if err == nil {
		s.b.auditMu.Lock()
		err = appendLine(filepath.Join(s.dir, "audit.jsonl"), b)
		s.b.auditMu.Unlock()
	}
	if err != nil {
		s.r.logf("run %s: broker: writing the audit log: %v", short(s.run.ID), err)
	}
	what := e.Outcome
	if e.Exit != nil {
		what = fmt.Sprintf("%s (exit %d)", e.Outcome, *e.Exit)
	}
	if e.Reason != "" {
		what += ": " + e.Reason
	}
	s.r.logf("run %s: broker: @%s %s → %s", short(s.run.ID), s.run.Agent.Handle, orStr(e.Command, "?"), what)
}

func appendLine(path string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_ = os.Chmod(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *brokerRun) redact(v string) string {
	for _, sec := range s.secrets {
		if len(sec) >= 4 {
			v = strings.ReplaceAll(v, sec, redact.Redacted)
		}
	}
	v, _ = Redact(v)
	return v
}

// BrokerResult is what run_authorized returns.
type BrokerResult struct {
	Command    string   `json:"command"`
	Argv       []string `json:"argv"`
	ExitCode   int      `json:"exit_code"`
	TimedOut   bool     `json:"timed_out,omitempty"`
	DurationMS int64    `json:"duration_ms"`
	Stdout     string   `json:"stdout"`
	Stderr     string   `json:"stderr"`
	Truncated  bool     `json:"truncated,omitempty"`
}

// call runs one command for the agent. A refused call returns an error
// and is audited like the others.
func (s *brokerRun) call(ctx context.Context, name string, args map[string]string) (*BrokerResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := AuditEntry{Command: name, Outcome: "refused"}
	refuse := func(err error) (*BrokerResult, error) {
		e.Reason = err.Error()
		if e.Argv == nil && len(args) > 0 {
			e.Requested = map[string]string{}
			for k, v := range args {
				e.Requested[truncate(s.redact(k), 64)] = truncate(s.redact(v), 200)
			}
		}
		s.audit(e)
		return nil, err
	}
	if why := s.refusal(); why != "" {
		return refuse(errors.New(why))
	}
	max := s.b.MaxCalls
	if max <= 0 {
		max = DefaultBrokerMaxCalls
	}
	if s.calls >= max {
		return refuse(fmt.Errorf("this run has used its %d authorized command calls", max))
	}
	s.calls++
	tools, _ := s.tools()
	var t *brokerTool
	for _, x := range tools {
		if x.name == name {
			t = x
		}
	}
	if t == nil {
		return refuse(fmt.Errorf("%q is not an authorized command here (list_authorized shows them)", name))
	}
	e.Source, e.Repo = t.source, t.repo
	if !t.allows(s.run.Agent.Handle) {
		return refuse(fmt.Errorf("@%s may not run %s", s.run.Agent.Handle, name))
	}
	tail, err := t.expand(args)
	if err != nil {
		return refuse(err)
	}

	// Resolve what to run, and where.
	prog, cwd := "", ""
	var cleanup func()
	switch t.source {
	case "runner":
		prog, err = s.resolveProgram(t.program)
		if err != nil {
			return refuse(err)
		}
		cwd = s.ws.Dir
		if t.cwd != "" {
			cwd = filepath.Join(s.ws.Dir, t.cwd)
		}
		if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
			return refuse(fmt.Errorf("the command's directory %s does not exist", cwd))
		}
	case "repo":
		// Read the script again, check it against the approval, and run a
		// private copy of exactly those bytes: what the agent can change in
		// the workspace after this point does not matter.
		var hash string
		prog, hash, cleanup, err = s.scriptCopy(t)
		if err != nil {
			return refuse(err)
		}
		defer cleanup()
		e.ScriptHash = hash
		cwd = t.repo
	}
	e.Program, e.Argv, e.Cwd = prog, slices.Clone(tail), cwd
	env, names := s.env(t)
	e.EnvNames = names

	start := time.Now()
	cctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()
	// The agent can change its workspace, and what is in it.
	base := cwd
	for _, d := range []string{s.ws.Scratch, s.ws.Dir} {
		if d != "" && within(cwd, d) {
			base = d
		}
	}
	bin, argv, err := startIn(base, cwd, prog, tail)
	if err != nil {
		return refuse(err)
	}
	cmd := exec.CommandContext(cctx, bin, argv...)
	cmd.Dir, cmd.Env = "/", env
	stdout, stderr := &capWriter{max: BrokerOutputCap}, &capWriter{max: BrokerOutputCap}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()
	res := &BrokerResult{Command: name, Argv: append([]string{prog}, tail...), DurationMS: time.Since(start).Milliseconds()}
	e.DurationMS, e.StdoutBytes, e.StderrBytes = res.DurationMS, stdout.n, stderr.n
	res.Stdout, res.Stderr = s.redact(stdout.b.String()), s.redact(stderr.b.String())
	res.Truncated = stdout.n > int64(stdout.b.Len()) || stderr.n > int64(stderr.b.Len())
	h := sha256.New()
	h.Write([]byte(res.Stdout))
	h.Write([]byte{0})
	h.Write([]byte(res.Stderr))
	e.OutputSHA256 = hex.EncodeToString(h.Sum(nil))
	var ee *exec.ExitError
	switch {
	case cctx.Err() != nil && ctx.Err() == nil:
		res.TimedOut, res.ExitCode = true, -1
		e.Outcome, e.Reason = "timeout", fmt.Sprintf("stopped after %s", t.timeout)
	case runErr == nil:
		e.Outcome = "ok"
	case errors.As(runErr, &ee):
		res.ExitCode = ee.ExitCode()
		e.Outcome = "failed"
	default:
		e.Outcome, e.Reason = "error", runErr.Error()
		s.audit(e)
		return nil, fmt.Errorf("running %s: %v", name, runErr)
	}
	if !res.TimedOut {
		code := res.ExitCode
		e.Exit = &code
	}
	s.audit(e)
	return res, nil
}

// resolveProgram finds a runner command's program in the runner's own
// PATH (never the agent's), and refuses one an agent could have written:
// inside a workspace, the runner directory or the agent's scratch.
func (s *brokerRun) resolveProgram(prog string) (string, error) {
	p := prog
	if !filepath.IsAbs(p) {
		p = ""
		for _, d := range filepath.SplitList(envValue(s.r.Environ, "PATH")) {
			if d == "" || !filepath.IsAbs(d) {
				continue
			}
			c := filepath.Join(d, prog)
			if fi, err := os.Stat(c); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
				p = c
				break
			}
		}
		if p == "" {
			return "", fmt.Errorf("%s is not installed in the runner's PATH", prog)
		}
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("%s: %v", prog, err)
	}
	for _, d := range s.agentWritable() {
		if within(real, d) || within(p, d) {
			return "", fmt.Errorf("%s resolves to %s, which agents can write; install it outside the workspace", prog, real)
		}
	}
	return p, nil
}

// agentWritable are the places the sandbox lets agents write that the
// broker must never run code from.
func (s *brokerRun) agentWritable() []string {
	out := []string{s.r.Dir}
	if s.ws != nil {
		out = append(out, s.ws.Dir, s.ws.Scratch)
	}
	for _, d := range append(slices.Clone(s.r.workspaces()), s.r.SandboxWrite...) {
		out = append(out, d)
	}
	var res []string
	for _, d := range out {
		if d == "" {
			continue
		}
		res = append(res, d)
		if r, err := filepath.EvalSymlinks(d); err == nil && r != d {
			res = append(res, r)
		}
	}
	return res
}

// workspaces lists every workspace the runner is configured with.
func (r *Runner) workspaces() []string {
	var out []string
	if r.Workspace != "" {
		out = append(out, r.Workspace)
	}
	for _, d := range r.WorkspaceFor {
		out = append(out, d)
	}
	return out
}

func within(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func envValue(environ []string, name string) string {
	for _, kv := range environ {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// brokerEnvBase are what a broker command gets from the runner's
// environment besides its own settings: a shell's basics, the proxies the
// runner itself uses, and HOME (so aws finds ~/.aws). No AGORA_KEY, no run
// token, no other credentials.
var brokerEnvBase = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "TZ", "TMPDIR",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

func (s *brokerRun) env(t *brokerTool) (env, names []string) {
	for _, kv := range s.r.Environ {
		k, _, _ := strings.Cut(kv, "=")
		if slices.Contains(brokerEnvBase, k) || strings.HasPrefix(k, "LC_") {
			env = append(env, kv)
		}
	}
	env = setEnv(env, t.env)
	s.secrets = s.secrets[:0]
	for _, n := range t.passEnv {
		if v := envValue(s.r.Environ, n); v != "" && !neverPassed(n) {
			env = setEnv(env, []string{n + "=" + v})
			s.secrets = append(s.secrets, v)
		}
	}
	s.secrets = append(s.secrets, awsCredentialValues(envValue(s.r.Environ, "HOME"))...)
	if t.source == "repo" {
		env = setEnv(env, []string{"AGORA_REPO=" + t.repo})
	}
	env = setEnv(env, []string{"AGORA_RUN_ID=" + s.run.ID, "AGORA_AGENT=" + s.run.Agent.Handle, "NO_COLOR=1", "AWS_PAGER="})
	for _, kv := range env {
		n, _, _ := strings.Cut(kv, "=")
		names = append(names, n)
	}
	sort.Strings(names)
	return env, names
}

// awsCredentialValues are the keys in ~/.aws/credentials, redacted from
// broker output by value: the pattern-based redaction misses keys that
// look like placeholders and formats it does not know.
func awsCredentialValues(home string) []string {
	if home == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(home, ".aws", "credentials"))
	if err != nil || len(b) > 1<<20 {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "aws_access_key_id", "aws_secret_access_key", "aws_session_token", "aws_security_token":
			if v = strings.TrimSpace(v); len(v) >= 8 {
				out = append(out, v)
			}
		}
	}
	return out
}

// capWriter keeps the first max bytes and counts the rest.
type capWriter struct {
	b   bytes.Buffer
	max int
	n   int64
}

func (c *capWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if room := c.max - c.b.Len(); room > 0 {
		c.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
