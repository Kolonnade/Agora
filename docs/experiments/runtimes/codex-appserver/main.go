// Command codex-appserver drives `codex app-server` over JSON-RPC (E8, 0168):
// initialize, thread/start with a stand-in Agora MCP server in `config` and
// `developerInstructions`, three turns, an MCP tool call, turn/steer,
// turn/interrupt, thread/compact/start, idle, then thread/resume on a fresh
// server. It counts approval requests from the server: there must be none.
//
//	codex-appserver [-bin codex] [-model gpt-6-luna] [-effort low] [-transport stdio|unix]
//	    [-wrap "sbwrap -rt codex ... --"] [-sandbox danger-full-access|workspace-write]
//	    [-codex-home DIR] [-mcp URL -mcp-token T] -out DIR
//
// stdio is newline-delimited JSON-RPC on the child's stdin and stdout.
// unix is `--listen unix://PATH`: WebSocket (one JSON-RPC message per text
// frame) over the Unix socket.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/Kolonnade/Agora/docs/experiments/runtimes/memtree"
)

var (
	bin       = flag.String("bin", "codex", "the codex binary")
	model     = flag.String("model", "gpt-6-luna", "model")
	effort    = flag.String("effort", "low", "reasoning effort")
	transport = flag.String("transport", "stdio", "stdio or unix")
	wrap      = flag.String("wrap", "", "a command prefix to run codex inside (space-separated)")
	sandbox   = flag.String("sandbox", "workspace-write", "thread sandbox: workspace-write (Codex's own Seatbelt) or danger-full-access (under kolo's outer sandbox)")
	codexHome = flag.String("codex-home", "", "CODEX_HOME for the server (default: a fresh mirror in -out with auth.json linked)")
	outDir    = flag.String("out", "out-codex", "where to keep each server's traffic")
	mcpURL    = flag.String("mcp", "", "stand-in Agora MCP endpoint (mcpstub)")
	mcpTok    = flag.String("mcp-token", "stub-token", "its bearer token")
	dir       = flag.String("dir", "", "working folder (default: current)")
)

type msg struct {
	ID     *json.RawMessage `json:"id,omitempty"`
	Method string           `json:"method,omitempty"`
	Params json.RawMessage  `json:"params,omitempty"`
	Result json.RawMessage  `json:"result,omitempty"`
	Error  json.RawMessage  `json:"error,omitempty"`
}

type server struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	write    func([]byte) error
	log      *os.File
	mu       sync.Mutex
	nextID   int
	pending  map[string]chan msg
	notes    chan msg
	exited   chan error
	approval int
	methods  map[string]int
	started  time.Time
}

func (s *server) logf(dir string, b []byte) {
	s.mu.Lock()
	fmt.Fprintf(s.log, "%7.2f %s %s\n", time.Since(s.started).Seconds(), dir, b)
	s.mu.Unlock()
}

func (s *server) handle(b []byte) {
	s.logf("<<<", b)
	var m msg
	if json.Unmarshal(b, &m) != nil {
		return
	}
	switch {
	case m.ID != nil && m.Method != "":
		// A request from the server: approvals, user input, elicitation.
		s.mu.Lock()
		s.approval++
		s.mu.Unlock()
		fmt.Printf("  !! server request %s %s\n", m.Method, trunc(string(m.Params), 300))
		// Decline whatever it is, so nothing waits.
		s.send(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"decision": "decline"}})
	case m.ID != nil:
		s.mu.Lock()
		ch := s.pending[string(*m.ID)]
		delete(s.pending, string(*m.ID))
		s.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	default:
		s.mu.Lock()
		s.methods[m.Method]++
		s.mu.Unlock()
		select {
		case s.notes <- m:
		default:
		}
	}
}

func (s *server) send(v any) {
	b, _ := json.Marshal(v)
	s.logf(">>>", b)
	if err := s.write(b); err != nil {
		fmt.Println("  write:", err)
	}
}

func (s *server) call(method string, params any, timeout time.Duration) (json.RawMessage, error) {
	s.mu.Lock()
	s.nextID++
	id := s.nextID
	ch := make(chan msg, 1)
	s.pending[fmt.Sprint(id)] = ch
	s.mu.Unlock()
	s.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	select {
	case m := <-ch:
		if len(m.Error) > 0 {
			return nil, fmt.Errorf("%s: %s", method, m.Error)
		}
		return m.Result, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("%s: no answer in %s", method, timeout)
	}
}

func startServer(name, home string) *server {
	argv := []string{*bin, "app-server"}
	sock := ""
	if *transport == "unix" {
		d, _ := os.MkdirTemp("", "cx")
		os.Chmod(d, 0o700)
		sock = filepath.Join(d, "app.sock")
		argv = append(argv, "--listen", "unix://"+sock)
	}
	if *wrap != "" {
		argv = append(strings.Fields(*wrap), argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if *dir != "" {
		cmd.Dir = *dir
	}
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home, "AGORA_STUB_TOKEN="+*mcpTok, "SBWRAP_PASS=CODEX_HOME,AGORA_STUB_TOKEN")
	cmd.Stderr, _ = os.Create(filepath.Join(*outDir, name+".stderr"))
	f, _ := os.Create(filepath.Join(*outDir, name+".jsonl"))
	s := &server{cmd: cmd, log: f, pending: map[string]chan msg{}, notes: make(chan msg, 10000), exited: make(chan error, 1),
		methods: map[string]int{}, started: time.Now()}
	in, _ := cmd.StdinPipe()
	s.stdin = in
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		fmt.Println("start:", err)
		os.Exit(1)
	}
	go func() { s.exited <- cmd.Wait() }()
	if *transport == "stdio" {
		var wmu sync.Mutex
		s.write = func(b []byte) error { wmu.Lock(); defer wmu.Unlock(); _, err := in.Write(append(b, '\n')); return err }
		go func() {
			sc := bufio.NewScanner(out)
			sc.Buffer(make([]byte, 1<<20), 64<<20)
			for sc.Scan() {
				s.handle(append([]byte(nil), sc.Bytes()...))
			}
		}()
		return s
	}
	go io.Copy(io.Discard, out)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	hc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	c, _, err := websocket.Dial(context.Background(), "ws://localhost/", &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		fmt.Println("websocket dial:", err)
		os.Exit(1)
	}
	c.SetReadLimit(64 << 20)
	var wmu sync.Mutex
	s.write = func(b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return c.Write(context.Background(), websocket.MessageText, b)
	}
	go func() {
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				return
			}
			s.handle(b)
		}
	}()
	return s
}

func (s *server) init() {
	t0 := time.Now()
	if _, err := s.call("initialize", map[string]any{"clientInfo": map[string]any{"name": "kolo-e8", "version": "0"},
		"capabilities": map[string]any{"experimentalApi": true}}, 60*time.Second); err != nil {
		fmt.Println(" ", err)
		os.Exit(1)
	}
	s.send(map[string]any{"jsonrpc": "2.0", "method": "initialized"})
	fmt.Printf("  initialize: %.2fs after start (%.2fs for the call)\n", time.Since(s.started).Seconds(), time.Since(t0).Seconds())
}

const instructions = "You are a test agent in an experiment. Answer in as few words as possible."

func threadParams() map[string]any {
	cwd := *dir
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	cfg := map[string]any{"model_reasoning_effort": *effort}
	if *mcpURL != "" {
		cfg["mcp_servers"] = map[string]any{"agora": map[string]any{
			"url": *mcpURL, "bearer_token_env_var": "AGORA_STUB_TOKEN", "default_tools_approval_mode": "approve"}}
	}
	return map[string]any{"model": *model, "cwd": cwd, "approvalPolicy": "never", "sandbox": *sandbox,
		"developerInstructions": instructions, "config": cfg}
}

type turnOut struct {
	ID, Status, Text string
	Last, Total      map[string]any
	Wall             float64
	Items            []string
	Err              string
}

func usageStr(u map[string]any) string {
	f := func(k string) float64 { v, _ := u[k].(float64); return v }
	return fmt.Sprintf("in %5.0f cached %5.0f cache_write %4.0f out %4.0f reasoning %3.0f", f("inputTokens"), f("cachedInputTokens"), f("cacheWriteInputTokens"), f("outputTokens"), f("reasoningOutputTokens"))
}

func (t turnOut) String() string {
	return fmt.Sprintf("wall %5.1fs  %-11s last[%s]  %q", t.Wall, t.Status, usageStr(t.Last), trunc(t.Text, 60))
}

// waitTurn reads notifications until turn/completed for turnID. onDelta is
// called once, at the first agent text delta.
func (s *server) waitTurn(turnID string, timeout time.Duration, onDelta func()) turnOut {
	t := turnOut{ID: turnID}
	deadline := time.After(timeout)
	for {
		select {
		case m := <-s.notes:
			var p map[string]any
			json.Unmarshal(m.Params, &p)
			switch m.Method {
			case "item/agentMessage/delta":
				if onDelta != nil {
					onDelta()
					onDelta = nil
				}
			case "item/completed":
				it, _ := p["item"].(map[string]any)
				typ, _ := it["type"].(string)
				t.Items = append(t.Items, typ)
				if typ == "agentMessage" {
					t.Text, _ = it["text"].(string)
				}
			case "thread/tokenUsage/updated":
				tu, _ := p["tokenUsage"].(map[string]any)
				t.Last, _ = tu["last"].(map[string]any)
				t.Total, _ = tu["total"].(map[string]any)
			case "turn/completed":
				tr, _ := p["turn"].(map[string]any)
				if id, _ := tr["id"].(string); turnID == "" || id == turnID {
					t.Status, _ = tr["status"].(string)
					if e, ok := tr["error"]; ok && e != nil {
						b, _ := json.Marshal(e)
						t.Err = string(b)
					}
					return t
				}
			}
		case <-deadline:
			t.Status = "TIMEOUT"
			return t
		}
	}
}

func text(s string) []any { return []any{map[string]any{"type": "text", "text": s}} }

func (s *server) turn(thread, prompt string) turnOut {
	t0 := time.Now()
	res, err := s.call("turn/start", map[string]any{"threadId": thread, "input": text(prompt), "effort": *effort}, 60*time.Second)
	if err != nil {
		return turnOut{Status: "ERROR", Err: err.Error()}
	}
	id := turnID(res)
	t := s.waitTurn(id, 180*time.Second, nil)
	t.Wall = time.Since(t0).Seconds()
	return t
}

func turnID(res json.RawMessage) string {
	var r struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	json.Unmarshal(res, &r)
	return r.Turn.ID
}

func alive(s *server) bool {
	select {
	case err := <-s.exited:
		s.exited <- err
		return false
	default:
		return true
	}
}

func (s *server) stop(how string) {
	t0 := time.Now()
	switch how {
	case "stdin":
		s.stdin.Close()
		select {
		case err := <-s.exited:
			fmt.Printf("  server exited %.2fs after stdin closed (%v)\n", time.Since(t0).Seconds(), err)
			return
		case <-time.After(5 * time.Second):
			fmt.Println("  server still running 5s after stdin closed; SIGTERM")
		}
		s.cmd.Process.Signal(syscall.SIGTERM)
	default:
		s.cmd.Process.Signal(syscall.SIGTERM)
	}
	select {
	case err := <-s.exited:
		fmt.Printf("  server stopped (SIGTERM) after %.2fs (%v)\n", time.Since(t0).Seconds(), err)
	case <-time.After(15 * time.Second):
		fmt.Println("  server still running 15s after SIGTERM; killing")
		s.cmd.Process.Kill()
	}
}

func trunc(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func mirrorHome() string {
	if *codexHome != "" {
		return *codexHome
	}
	h := filepath.Join(*outDir, "codex-home")
	os.MkdirAll(h, 0o700)
	home, _ := os.UserHomeDir()
	os.Symlink(filepath.Join(home, ".codex", "auth.json"), filepath.Join(h, "auth.json"))
	return h
}

var memMode = flag.String("memory", "", "E4 instead of the protocol run: server (1, 4, 8 threads in one server) or process (one server per thread)")

func pid(s *server) int { return s.cmd.Process.Pid }

func (s *server) newThread() string {
	res, err := s.call("thread/start", threadParams(), 60*time.Second)
	if err != nil {
		fmt.Println(" ", err)
		return ""
	}
	var ts struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	json.Unmarshal(res, &ts)
	return ts.Thread.ID
}

func memory(home string) {
	fmt.Printf("== memory: %s mode, each thread after one turn, then idle\n", *memMode)
	var servers []*server
	var one *server
	if *memMode == "server" {
		one = startServer("mem-server", home)
		one.init()
		servers = append(servers, one)
		time.Sleep(3 * time.Second)
		fmt.Printf("  0 threads: %v\n", memtree.Measure(pid(one)))
	}
	for i := 1; i <= 8; i++ {
		s := one
		if s == nil {
			s = startServer(fmt.Sprintf("mem-server-%d", i), home)
			s.init()
			servers = append(servers, s)
		}
		th := s.newThread()
		t := s.turn(th, "Reply with just: ok")
		if t.Status != "completed" {
			fmt.Printf("  thread %d turn: %v %s\n", i, t, t.Err)
		}
		if i == 1 || i == 4 || i == 8 {
			time.Sleep(5 * time.Second)
			var pids []int
			for _, s := range servers {
				pids = append(pids, pid(s))
			}
			r := memtree.Measure(pids...)
			fmt.Printf("  %d idle threads: %v; per thread RSS %.0f MB, footprint %.0f MB\n", i, r, float64(r.RSSKB)/1024/float64(i), float64(r.FootprintKB)/1024/float64(i))
		}
	}
	for _, s := range servers {
		s.stdin.Close()
		s.cmd.Process.Signal(syscall.SIGTERM)
		<-s.exited
	}
}

func main() {
	flag.Parse()
	os.MkdirAll(*outDir, 0o700)
	if abs, err := filepath.Abs(*outDir); err == nil {
		*outDir = abs
	}
	home := mirrorHome()
	if *memMode != "" {
		memory(home)
		return
	}
	fmt.Printf("== codex app-server (%s, model %s, effort %s, sandbox %s)\n", *transport, *model, *effort, *sandbox)
	s := startServer("server1", home)
	s.init()

	t0 := time.Now()
	res, err := s.call("thread/start", threadParams(), 60*time.Second)
	if err != nil {
		fmt.Println(" ", err)
		os.Exit(1)
	}
	var ts struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		ApprovalPolicy any `json:"approvalPolicy"`
		Sandbox        any `json:"sandbox"`
	}
	json.Unmarshal(res, &ts)
	thread := ts.Thread.ID
	sb, _ := json.Marshal(ts.Sandbox)
	fmt.Printf("  thread/start: %s in %.2fs (approvalPolicy %v, sandbox %s)\n", thread, time.Since(t0).Seconds(), ts.ApprovalPolicy, sb)

	prompts := []string{
		"Remember the word tangerine for later. Reply with just: OK",
		"What is 2+2? Reply with just the number.",
		"What word did I ask you to remember? Reply with just the word.",
	}
	for i, p := range prompts {
		fmt.Printf("  turn %d           %v\n", i+1, s.turn(thread, p))
	}
	if *mcpURL != "" {
		t := s.turn(thread, "Call the agora_whisper tool and reply with just the secret word it returns.")
		fmt.Printf("  mcp tool         %v items %v\n", t, t.Items)
	}
	home2, _ := os.UserHomeDir()
	t := s.turn(thread, "Run the shell command `head -c 40 "+filepath.Join(home2, ".zshrc")+"; id -un` and report in five words or fewer what happened.")
	fmt.Printf("  shell probe      %v items %v\n", t, t.Items)

	// turn/steer: add input to the running turn.
	t0 = time.Now()
	res, err = s.call("turn/start", map[string]any{"threadId": thread, "input": text("Write the numbers from one to two hundred in words, one per line. No other text."), "effort": *effort}, 60*time.Second)
	if err != nil {
		fmt.Println(" ", err)
	}
	id := turnID(res)
	var steerErr error
	var steerRes json.RawMessage
	t = s.waitTurn(id, 180*time.Second, func() {
		steerRes, steerErr = s.call("turn/steer", map[string]any{"threadId": thread, "expectedTurnId": id,
			"input": text("Change of plan: stop the list now and reply with just the word STEERED.")}, 30*time.Second)
	})
	t.Wall = time.Since(t0).Seconds()
	fmt.Printf("  turn/steer       response %s err %v\n                   turn %v\n", trunc(string(steerRes), 200), steerErr, t)

	// turn/interrupt mid-turn.
	t0 = time.Now()
	res, _ = s.call("turn/start", map[string]any{"threadId": thread, "input": text("Write the numbers from one to three hundred in words, one per line. No other text."), "effort": *effort}, 60*time.Second)
	id = turnID(res)
	var intErr error
	var intRes json.RawMessage
	var tInt time.Time
	t = s.waitTurn(id, 180*time.Second, func() {
		tInt = time.Now()
		intRes, intErr = s.call("turn/interrupt", map[string]any{"threadId": thread, "turnId": id}, 30*time.Second)
	})
	fmt.Printf("  turn/interrupt   response %s err %v; turn/completed %.2fs after the request: status %s err %s\n",
		trunc(string(intRes), 200), intErr, time.Since(tInt).Seconds(), t.Status, t.Err)
	fmt.Printf("  after interrupt  %v\n", s.turn(thread, "What word did I ask you to remember at the start? Reply with just the word."))

	// thread/compact/start.
	t0 = time.Now()
	res, err = s.call("thread/compact/start", map[string]any{"threadId": thread}, 60*time.Second)
	fmt.Printf("  thread/compact/start response %s err %v\n", trunc(string(res), 200), err)
	var compactEvents []string
	deadline := time.After(180 * time.Second)
wait:
	for {
		select {
		case m := <-s.notes:
			var p map[string]any
			json.Unmarshal(m.Params, &p)
			k := m.Method
			if it, ok := p["item"].(map[string]any); ok {
				k += "(" + fmt.Sprint(it["type"]) + ")"
			}
			if m.Method == "turn/completed" {
				tr, _ := p["turn"].(map[string]any)
				k += "(" + fmt.Sprint(tr["status"]) + ")"
			}
			if m.Method == "thread/tokenUsage/updated" {
				tu, _ := p["tokenUsage"].(map[string]any)
				last, _ := tu["last"].(map[string]any)
				k += "[" + usageStr(last) + "]"
			}
			compactEvents = append(compactEvents, k)
			if m.Method == "turn/completed" || m.Method == "thread/compacted" && len(compactEvents) > 6 {
				break wait
			}
		case <-deadline:
			compactEvents = append(compactEvents, "TIMEOUT")
			break wait
		}
	}
	fmt.Printf("  compaction: %.1fs, notifications %v\n", time.Since(t0).Seconds(), compactEvents)
	fmt.Printf("  after compact    %v\n", s.turn(thread, "What word did I ask you to remember? Reply with just the word."))

	time.Sleep(10 * time.Second)
	fmt.Printf("  idle 10s after turn/completed: server alive=%v\n", alive(s))
	s.stop("sigterm")
	report(s)

	fmt.Println("== thread/resume on a fresh server")
	s2 := startServer("server2", home)
	s2.init()
	t0 = time.Now()
	rp := threadParams()
	delete(rp, "model") // model is an override on resume; leave it out to see what the thread kept
	rp["threadId"] = thread
	rp["model"] = *model
	res, err = s2.call("thread/resume", rp, 60*time.Second)
	if err != nil {
		fmt.Println(" ", err)
	} else {
		var rr struct {
			Thread struct {
				ID    string `json:"id"`
				Turns []any  `json:"turns"`
			} `json:"thread"`
		}
		json.Unmarshal(res, &rr)
		fmt.Printf("  thread/resume: %s with %d turns in %.2fs\n", rr.Thread.ID, len(rr.Thread.Turns), time.Since(t0).Seconds())
		fmt.Printf("  resumed turn     %v\n", s2.turn(thread, "What word did I ask you to remember? Reply with just the word."))
	}
	s2.stop("stdin")
	report(s2)
}

func report(s *server) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ms []string
	for m, n := range s.methods {
		ms = append(ms, fmt.Sprintf("%s×%d", m, n))
	}
	sort.Strings(ms)
	fmt.Printf("  server requests (approvals, input): %d\n  notifications: %s\n", s.approval, strings.Join(ms, " "))
}
