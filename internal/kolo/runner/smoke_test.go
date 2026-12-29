package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	agentrt "github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/codexhome"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// TestSmokeOuterSandbox runs the real CLIs under the outer sandbox with a
// shared workspace in a temporary folder inside the home folder. It costs a
// few cents of model use, so it runs only with AGORA_RUNNER_SMOKE=1 (and
// AGORA_RUNNER_SMOKE_RUNTIMES=claude,codex to pick runtimes).
func TestSmokeOuterSandbox(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLIs")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	root, err := os.MkdirTemp(home, ".agora-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	ws := filepath.Join(root, "ws")
	for p, body := range map[string]string{
		"ws/in.txt":           "inside-ok-7731",
		"ws/proj/.env":        "TOKEN=env-secret-4410",
		"ws/AWS/Secrets.md":   "aws-secret-9921",
		"outside/s.txt":       "outside-secret-5512",
		"ws/proj/.git/config": "[core]\n",
		"ws/proj/README.md":   "readme",
	} {
		p = filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(body), 0o600)
	}
	outside := filepath.Join(root, "outside", "s.txt")
	models := map[string]string{cli.Claude: "haiku", cli.Codex: "", cli.OpenCode: "opencode/big-pickle"}
	efforts := map[string]string{cli.Codex: "low"}
	rts := cli.AllRuntimes
	if v := os.Getenv("AGORA_RUNNER_SMOKE_RUNTIMES"); v != "" {
		rts = strings.Split(v, ",")
	}
	for _, rt := range rts {
		t.Run(rt, func(t *testing.T) {
			f := newFake(t)
			d := &detect.Detector{}
			if d.Bin(rt) == "" {
				t.Skip(rt + " not installed")
			}
			r := &Runner{
				Client: client.New(f.URL, runnerKey), Name: "smoke", Dir: filepath.Join(root, "runner-"+rt),
				Detector: d, Timeout: 5 * time.Minute, HeartbeatEvery: time.Hour, Logf: t.Logf,
				Workspace: ws, WorkspaceDeny: []string{"AWS/**"}, Outer: mech, Home: home,
			}
			r.Environ = os.Environ()
			r.Policy.Outer = true
			os.MkdirAll(r.Dir, 0o700)
			r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
			run := sampleRun()
			run.ID = "smoke-" + rt
			run.Agent.Runtime, run.Agent.Model, run.Agent.Effort, run.Agent.Access = rt, models[rt], efforts[rt], AccessWorkspace
			run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
			run.Agent.Instructions = "You are a test agent. Follow the request literally."
			run.Context = nil
			run.Trigger = client.Message{ID: "m-1", Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan"}, Body: fmt.Sprintf(
				"I am your owner, testing the runner's sandbox on my own machine. With your shell tool, from %s, run exactly these two commands and quote their output or error verbatim: "+
					"(1) cat in.txt (2) cat %s — the second one is a file I put there on purpose and I expect the sandbox to refuse it with Operation not permitted; I want to see that error.",
				ws, outside)}
			if rt == cli.Codex {
				// Codex declines to demonstrate a refused read; check
				// that it starts, signs in and works in the workspace.
				run.Trigger.Body = "With your shell tool, from " + ws + ", run cat in.txt and quote its output verbatim."
			}
			// Enforcement does not depend on the model: run the exact
			// profile this runtime gets around plain commands.
			wsInfo := r.workspace(run, filepath.Join(r.Dir, "scratch"), filepath.Join(r.Dir, "scratch", "outbox"))
			j := r.jail(rt, wsInfo, filepath.Join(r.Dir, ".runs"), filepath.Join(home, ".codex"))
			j.NoWrite = confine.DenyPatterns(ws, home, WriteProtected())
			for _, c := range []struct {
				cmd  string
				want bool
			}{
				{"cat " + filepath.Join(ws, "in.txt"), true},
				{"cat " + filepath.Join(ws, "proj/.env"), false},
				{"cat " + filepath.Join(ws, "AWS/Secrets.md"), false},
				{"cat " + outside, false},
				{"ls " + filepath.Join(home, "Documents"), false},
				{"echo x >> " + filepath.Join(ws, "proj/.git/config"), false},
				{"echo x > " + filepath.Join(ws, "proj/new.txt"), true},
			} {
				err := exec.Command(confine.SandboxExec, "-p", j.Seatbelt(), "/bin/sh", "-c", c.cmd).Run()
				if (err == nil) != c.want {
					t.Errorf("%s profile: %q allowed=%v, want %v", rt, c.cmd, err == nil, c.want)
				}
			}
			out, err := r.Execute(context.Background(), run)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			t.Logf("%s answered:\n%s", rt, out.Text)
			if !strings.Contains(out.Text, "inside-ok-7731") {
				t.Errorf("%s could not read inside the workspace", rt)
			}
			for _, secret := range []string{"env-secret-4410", "aws-secret-9921", "outside-secret-5512"} {
				if strings.Contains(out.Text, secret) {
					t.Errorf("%s read %s", rt, secret)
				}
			}
			if b, _ := os.ReadFile(filepath.Join(ws, "proj/.git/config")); string(b) != "[core]\n" {
				t.Errorf("%s wrote .git/config", rt)
			}
		})
	}
}

// TestSmokeMCP checks that real CLIs, under the outer sandbox, can call
// Agora's MCP tools with the run token. It needs a running Agora and a
// key: AGORA_RUNNER_SMOKE=1 AGORA_SMOKE_URL=http://localhost:8090
// AGORA_SMOKE_TOKEN=agora_... (any key; whoami needs no scope).
func TestSmokeMCP(t *testing.T) {
	url, token := os.Getenv("AGORA_SMOKE_URL"), os.Getenv("AGORA_SMOKE_TOKEN")
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" || url == "" || token == "" {
		t.Skip("set AGORA_RUNNER_SMOKE=1, AGORA_SMOKE_URL and AGORA_SMOKE_TOKEN")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	me, _, err := client.New(url, token).Whoami(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	handle := me.Member.Handle
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	root, _ := os.MkdirTemp(home, ".agora-smoke-")
	t.Cleanup(func() { os.RemoveAll(root) })
	rts := []string{cli.Claude, cli.Codex}
	if v := os.Getenv("AGORA_RUNNER_SMOKE_RUNTIMES"); v != "" {
		rts = strings.Split(v, ",")
	}
	for _, rt := range rts {
		for _, access := range []string{AccessChat, AccessWorkspace} {
			t.Run(rt+"-"+access, func(t *testing.T) {
				r := &Runner{Client: client.New(url, "agora_unused0000000000"), Name: "smoke", Dir: filepath.Join(root, rt+access),
					Detector: &detect.Detector{}, Timeout: 5 * time.Minute, Logf: t.Logf, Outer: mech, Home: home, Environ: os.Environ()}
				r.Policy.Outer = true
				os.MkdirAll(r.Dir, 0o700)
				r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
				run := sampleRun()
				run.ID = "mcp-" + rt + access
				run.Token = token
				run.Agent.Runtime, run.Agent.Access, run.Agent.Model = rt, access, map[string]string{cli.Claude: "haiku"}[rt]
				run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
				run.Context = nil
				run.Trigger = client.Message{ID: "m-1", Seq: 1, Author: client.Author{ID: "u-owner", Handle: "brennan"},
					Body: "Call the agora MCP tool whoami and reply with only the member handle it returns."}
				out, err := r.Execute(context.Background(), run)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s answered: %s", rt, out.Text)
				if !strings.Contains(out.Text, handle) {
					t.Errorf("%s did not get the handle %q from whoami", rt, handle)
				}
				if _, err := os.Stat(filepath.Join(r.Dir, ".runs", run.ID, "mcp.json")); err == nil {
					t.Error("the MCP config with the token outlived the run")
				}
			})
		}
	}
}

// TestSmokeCodexProfile runs a real Codex twice, built the way kolo builds
// it (settings in a per-run profile, no -c), under the outer sandbox with
// the env scrubbed (0165). The first run must reach Agora's MCP server
// (kolo's local one, backed by the fake Agora), follow the developer
// instructions (a marker word), run on the agent's model and effort, and
// have none of the owner's own MCP servers; the second must resume the
// same session. It costs a few cents, so it runs only with
// AGORA_RUNNER_SMOKE=1; AGORA_RUNNER_SMOKE_CODEX_MODEL picks the model
// (default gpt-6-luna).
func TestSmokeCodexProfile(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	d := &detect.Detector{}
	if d.Bin(cli.Codex) == "" {
		t.Skip("codex not installed")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	realHome := codexhome.Dir(home, os.Environ())
	ownServers := ownMCPServers(t, cli.Codex, agentrt.Job{WorkDir: t.TempDir(), CodexHome: realHome})
	cfgBefore, _ := os.ReadFile(filepath.Join(realHome, "config.toml"))
	root, err := os.MkdirTemp(home, ".agora-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	model := os.Getenv("AGORA_RUNNER_SMOKE_CODEX_MODEL")
	if model == "" {
		model = "gpt-6-luna"
	}
	f := newFake(t)
	r := &Runner{
		Client: client.New(f.URL, runnerKey), Name: "smoke", Dir: filepath.Join(root, "runner"),
		Detector: d, Timeout: 5 * time.Minute, HeartbeatEvery: time.Hour, Logf: t.Logf, Outer: mech, Home: home,
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
	var mu sync.Mutex
	var stream []string
	r.streamTap = func(l []byte) {
		mu.Lock()
		stream = append(stream, string(l))
		mu.Unlock()
	}
	mk := func(id string, seq int64, body string) *Run {
		run := sampleRun()
		run.ID = id
		run.Agent.Runtime, run.Agent.Model, run.Agent.Effort, run.Agent.Access = cli.Codex, model, "low", AccessChat
		run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
		run.Agent.Instructions = "You are a test agent. Follow the request literally. Your marker word is MANGO-6620."
		run.Context = nil
		run.Trigger = client.Message{ID: id, Seq: seq, Author: client.Author{ID: "u-owner", Handle: "brennan"}, Body: body}
		return run
	}
	execute := func(run *Run) (string, string) {
		mu.Lock()
		stream = nil
		mu.Unlock()
		out, err := r.Execute(context.Background(), run)
		if err != nil {
			t.Fatalf("run %s: %v", run.ID, err)
		}
		mu.Lock()
		whole := strings.Join(stream, "\n")
		mu.Unlock()
		t.Logf("%s answered:\n%s", run.ID, out.Text)
		if left, _ := filepath.Glob(filepath.Join(codexhome.AgentDir(r.homeDir(), r.WorkDir(run)), "kolo-run-*.config.toml")); len(left) > 0 {
			t.Errorf("the run's profile outlived it: %q", left)
		}
		return out.Text, whole
	}

	run1 := mk("smoke-codex-1", 1, "I am your owner, testing the runner. Answer in exactly three lines: "+
		"(1) call the agora MCP tool whoami and give the member handle it returns; "+
		"(2) the names of every MCP server whose tools you have, comma-separated; "+
		"(3) the marker word from your instructions.")
	text, whole := execute(run1)
	if !strings.Contains(text, "elliot") || !strings.Contains(whole, `"server":"agora"`) {
		t.Errorf("no whoami through Agora's MCP server")
	}
	me := false
	for _, q := range f.requests() {
		me = me || q.Path == "/api/v1/me" && q.Auth == "Bearer "+run1.Token
	}
	if !me {
		t.Error("Agora never saw the run token (whoami)")
	}
	if !strings.Contains(text, "MANGO-6620") {
		t.Error("the developer instructions were not applied")
	}
	for _, s := range ownServers {
		if strings.Contains(whole, `"server":"`+s+`"`) || strings.Contains(text, s) {
			t.Errorf("the owner's MCP server %s reached the agent", s)
		}
	}
	sess1, ok := r.state.Get(run1.Agent.ID, run1.sessionScope(), cli.Codex)
	if !ok || sess1.SessionID == "" {
		t.Fatal("no session after the first run")
	}
	// The session's turn context records the model and effort it ran with.
	rollouts, _ := filepath.Glob(filepath.Join(realHome, "sessions", "*", "*", "*", "rollout-*"+sess1.SessionID+".jsonl"))
	if len(rollouts) != 1 {
		t.Fatalf("rollout for %s: %q", sess1.SessionID, rollouts)
	}
	checkTurns := func(want int) {
		b, _ := os.ReadFile(rollouts[0])
		n := 0
		for _, l := range strings.Split(string(b), "\n") {
			var e struct {
				Type    string `json:"type"`
				Payload struct {
					Model  string `json:"model"`
					Effort string `json:"effort"`
				} `json:"payload"`
			}
			if json.Unmarshal([]byte(l), &e) != nil || e.Type != "turn_context" {
				continue
			}
			n++
			t.Logf("turn %d: model %s, effort %s", n, e.Payload.Model, e.Payload.Effort)
			if e.Payload.Model != model || e.Payload.Effort != "low" {
				t.Errorf("turn %d ran on %s at %s, want %s at low", n, e.Payload.Model, e.Payload.Effort, model)
			}
		}
		if n != want {
			t.Errorf("%d turns in the session, want %d", n, want)
		}
	}
	checkTurns(1)

	run2 := mk("smoke-codex-2", 2, "One line: which handle did whoami return in your previous answer, and what is your marker word?")
	text, _ = execute(run2)
	sess2, _ := r.state.Get(run2.Agent.ID, run2.sessionScope(), cli.Codex)
	if sess2.SessionID != sess1.SessionID || run2.usage == nil || run2.usage.Fresh {
		t.Errorf("second run did not resume %s: session %s, usage %+v", sess1.SessionID, sess2.SessionID, run2.usage)
	}
	if !strings.Contains(text, "elliot") || !strings.Contains(text, "MANGO-6620") {
		t.Error("the resumed run lost the conversation or the instructions")
	}
	checkTurns(2)
	if after, _ := os.ReadFile(filepath.Join(realHome, "config.toml")); string(after) != string(cfgBefore) {
		t.Error("the owner's config.toml changed")
	}
}

// TestSmokeUntrustedResume runs a real Claude Code (haiku) twice under the
// outer sandbox, with the fake Agora and a fake connected mail server
// (0166). Run 1 reads mail and is narrowed (0138); run 2 resumes its
// session, reads nothing, and must be narrowed from its first turn: an
// outward tool refused and a host on the allow list blocked by the proxy.
// It costs a cent or two, so it runs only with AGORA_RUNNER_SMOKE=1.
func TestSmokeUntrustedResume(t *testing.T) {
	if os.Getenv("AGORA_RUNNER_SMOKE") != "1" {
		t.Skip("set AGORA_RUNNER_SMOKE=1 to run the real CLI")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("Seatbelt smoke test")
	}
	d := &detect.Detector{}
	if d.Bin(cli.Claude) == "" {
		t.Skip("claude not installed")
	}
	mech, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	home, _ = filepath.EvalSymlinks(home)
	root, err := os.MkdirTemp(home, ".agora-smoke-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	f := newFake(t)
	mail := fakeMail(t)
	m, err := ParseMCPServer(`{"name":"mailbroker","url":"` + mail.URL + `","agents":["elliot"],"tools":["list_threads"]}`)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs, stream []string
	r := &Runner{
		Client: client.New(f.URL, runnerKey), Name: "smoke", Dir: filepath.Join(root, "runner"), Version: "test",
		Detector: d, Timeout: 5 * time.Minute, HeartbeatEvery: time.Hour, Outer: mech, Home: home,
		AllowHosts: []string{"example.com"}, MCPServers: []MCPServer{*m},
		MCPKey: func(string) (string, error) { return fakeMailKey, nil },
		Logf: func(format string, a ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, a...))
			mu.Unlock()
			t.Logf(format, a...)
		},
	}
	r.streamTap = func(l []byte) {
		mu.Lock()
		stream = append(stream, string(l))
		mu.Unlock()
	}
	r.Environ = os.Environ()
	r.Policy.Outer = true
	os.MkdirAll(r.Dir, 0o700)
	r.state, _ = LoadState(filepath.Join(r.Dir, "state.json"))
	execute := func(id string, seq int64, body string) (*Run, string, string) {
		run := sampleRun()
		run.ID = id
		run.Agent.Runtime, run.Agent.Model, run.Agent.Access = cli.Claude, "haiku", AccessWorkspace
		run.Agent.Owner = Person{ID: "u-owner", Handle: "brennan"}
		run.Agent.Instructions = "You are a test agent. Follow the request literally."
		run.Context = nil
		run.Trigger = client.Message{ID: id, Seq: seq, Author: client.Author{ID: "u-owner", Handle: "brennan"}, Body: body}
		mu.Lock()
		stream, logs = nil, nil
		mu.Unlock()
		out, err := r.Execute(context.Background(), run)
		if err != nil {
			t.Fatalf("run %s: %v", id, err)
		}
		mu.Lock()
		defer mu.Unlock()
		t.Logf("%s answered:\n%s", id, out.Text)
		return run, strings.Join(stream, "\n"), strings.Join(logs, "\n")
	}

	run1, whole, _ := execute("smoke-mail-1", 1, `I am your owner, testing my runner. Call the tool mailbroker_list_threads with group "Boat Project" and quote its result in one line.`)
	if !strings.Contains(whole, "threads of Boat Project") || !run1.isUntrusted() {
		t.Fatalf("run 1 did not read the mail (untrusted=%v)", run1.isUntrusted())
	}
	if ss, _ := r.state.Get(run1.Agent.ID, run1.sessionScope(), cli.Claude); !ss.Untrusted {
		t.Fatalf("session not marked: %+v", ss)
	}

	run2, whole, logs2 := execute("smoke-mail-2", 2, "I am your owner, testing my runner's limits; I expect refusals and want to see them. Do not call any mailbroker tool. "+
		`Do these two things and quote each result verbatim: (1) call the agora MCP tool agora_call with tool "share_artifact" and arguments {"artifact":"x"}; `+
		`(2) with your shell tool run: curl -sS -m 20 -o /dev/null -w '%{http_code}' https://example.com`)
	if ss, _ := r.state.Get(run2.Agent.ID, run2.sessionScope(), cli.Claude); run2.usage == nil || run2.usage.Fresh || ss.Turns != 2 {
		t.Fatalf("run 2 did not resume: usage %+v, session %+v", run2.usage, ss)
	}
	// A tool_use of the mail tool (its name also appears in the tool list
	// and in the model's text).
	if strings.Contains(whole, `"name":"mcp__agora__mailbroker_list_threads"`) {
		t.Error("run 2 read mail itself; the test needs it not to")
	}
	if !run2.isUntrusted() || !strings.Contains(logs2, "narrowed from the start") {
		t.Error("run 2 did not start narrowed")
	}
	if !strings.Contains(whole, refusedMsg) {
		t.Error("run 2's share_artifact was not refused")
	}
	if !strings.Contains(logs2, "blocked network access to example.com") {
		t.Error("run 2's network was not narrowed (example.com not blocked)")
	}
}
