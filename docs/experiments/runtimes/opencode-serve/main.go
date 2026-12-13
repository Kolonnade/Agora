// Command opencode-serve drives `opencode serve` over its HTTP API (E8,
// 0168): basic auth from OPENCODE_SERVER_PASSWORD, config (instructions, a
// stand-in Agora MCP server, permissions) in OPENCODE_CONFIG_CONTENT, a
// session, prompt_async, the event stream (GET /event), turn end, usage in
// message info, per-message system and tools, a message sent during a
// turn, abort, summarize, and the stored session picked up by a new server.
// It counts permission and question events: there must be none.
//
//	opencode-serve [-bin opencode] [-model opencode/deepseek-v4.1-flash-free] [-wrap "sbwrap -rt opencode ... --"] [-mcp URL -mcp-token T] -out DIR
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/docs/experiments/runtimes/memtree"
)

var (
	bin    = flag.String("bin", "opencode", "the opencode binary")
	model  = flag.String("model", "opencode/deepseek-v4.1-flash-free", "provider/model")
	wrap   = flag.String("wrap", "", "a command prefix to run opencode inside (space-separated)")
	outDir = flag.String("out", "out-opencode", "where to keep each server's traffic")
	mcpURL = flag.String("mcp", "", "stand-in Agora MCP endpoint (mcpstub)")
	mcpTok = flag.String("mcp-token", "stub-token", "its bearer token")
	dir    = flag.String("dir", "", "working folder (default: current)")
)

type event struct {
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties"`
	raw        string
	at         float64
}

type server struct {
	cmd      *exec.Cmd
	url      string
	pw       string
	log      *os.File
	events   chan event
	exited   chan error
	started  time.Time
	mu       sync.Mutex
	counts   map[string]int
	asks     int
	provider string
	modelID  string
}

func (s *server) logf(f string, a ...any) {
	s.mu.Lock()
	fmt.Fprintf(s.log, "%7.2f "+f+"\n", append([]any{time.Since(s.started).Seconds()}, a...)...)
	s.mu.Unlock()
}

func config(state string) string {
	instr := filepath.Join(state, "instructions.md")
	os.WriteFile(instr, []byte("You are a test agent in an experiment. Answer in as few words as possible.\n"), 0o600)
	cfg := map[string]any{
		"$schema":      "https://opencode.ai/config.json",
		"instructions": []string{instr},
		// kolo's workspace access (runner/command.go buildOpenCode).
		"permission": map[string]any{"read": "allow", "edit": "allow", "bash": "allow", "webfetch": "allow", "external_directory": "deny"},
	}
	// OPENCODE_CONFIG_CONTENT is merged over the user's global config
	// (~/.config/opencode/opencode.json): its MCP servers, agents and
	// plugins load too. Turn the user's MCP servers off, as kolo does for
	// Codex (codexUserMCPServers); kolo's OpenCode runs don't, today.
	mcp := map[string]any{}
	home, _ := os.UserHomeDir()
	if b, err := os.ReadFile(filepath.Join(home, ".config/opencode/opencode.json")); err == nil {
		var user struct {
			MCP map[string]json.RawMessage `json:"mcp"`
		}
		json.Unmarshal(b, &user)
		for name := range user.MCP {
			mcp[name] = map[string]any{"enabled": false}
		}
	}
	if *mcpURL != "" {
		mcp["agora"] = map[string]any{"type": "remote", "url": *mcpURL, "enabled": true,
			"headers": map[string]string{"Authorization": "Bearer {env:AGORA_STUB_TOKEN}"}}
	}
	cfg["mcp"] = mcp
	b, _ := json.Marshal(cfg)
	return string(b)
}

var listenRE = regexp.MustCompile(`listening on (http://\S+)`)

func startServer(name, pw string) *server {
	// `--port 0` is not "any free port": opencode 1.19.5 listens on 4096
	// then, so two servers collide. Pick a free port here.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println("free port:", err)
		os.Exit(1)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	argv := []string{*bin, "serve", "--port", strconv.Itoa(port), "--hostname", "127.0.0.1"}
	if *wrap != "" {
		argv = append(strings.Fields(*wrap), argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if *dir != "" {
		cmd.Dir = *dir
	}
	state := filepath.Join(*outDir, "state")
	os.MkdirAll(state, 0o700)
	cmd.Env = append(os.Environ(), "OPENCODE_SERVER_PASSWORD="+pw, "OPENCODE_CONFIG_CONTENT="+config(state), "AGORA_STUB_TOKEN="+*mcpTok,
		"SBWRAP_PASS=OPENCODE_SERVER_PASSWORD,OPENCODE_CONFIG_CONTENT,AGORA_STUB_TOKEN")
	cmd.Stderr, _ = os.Create(filepath.Join(*outDir, name+".stderr"))
	out, _ := cmd.StdoutPipe()
	f, _ := os.Create(filepath.Join(*outDir, name+".log"))
	p := strings.SplitN(*model, "/", 2)
	s := &server{cmd: cmd, pw: pw, log: f, events: make(chan event, 10000), exited: make(chan error, 1), started: time.Now(),
		counts: map[string]int{}, provider: p[0], modelID: p[1]}
	if err := cmd.Start(); err != nil {
		fmt.Println("start:", err)
		os.Exit(1)
	}
	go func() { s.exited <- cmd.Wait() }()
	urlc := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			s.logf("stdout %s", sc.Text())
			if m := listenRE.FindStringSubmatch(sc.Text()); m != nil {
				urlc <- m[1]
			}
		}
	}()
	select {
	case s.url = <-urlc:
	case <-time.After(30 * time.Second):
		fmt.Println("  no 'listening on' line in 30s")
		os.Exit(1)
	}
	fmt.Printf("  %s listening on %s after %.2fs\n", name, s.url, time.Since(s.started).Seconds())
	return s
}

func (s *server) req(method, path string, body any, auth bool) (int, []byte) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
		s.logf(">>> %s %s %s", method, path, b)
	} else {
		s.logf(">>> %s %s", method, path)
	}
	rq, _ := http.NewRequest(method, s.url+path, r)
	if body != nil {
		rq.Header.Set("Content-Type", "application/json")
	}
	if auth {
		rq.SetBasicAuth("opencode", s.pw)
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		return 0, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	s.logf("<<< %d %s", resp.StatusCode, trunc(string(b), 2000))
	return resp.StatusCode, b
}

func (s *server) subscribe() {
	rq, _ := http.NewRequest("GET", s.url+"/event", nil)
	rq.SetBasicAuth("opencode", s.pw)
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		fmt.Println("  /event:", err)
		return
	}
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 64<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var e event
			if json.Unmarshal([]byte(line[6:]), &e) != nil {
				continue
			}
			e.raw = line[6:]
			e.at = time.Since(s.started).Seconds()
			s.logf("event %s", trunc(e.raw, 1500))
			s.mu.Lock()
			s.counts[e.Type]++
			if strings.HasPrefix(e.Type, "permission.") && strings.HasSuffix(e.Type, "asked") || strings.HasPrefix(e.Type, "question.") && strings.HasSuffix(e.Type, "asked") {
				s.asks++
				fmt.Printf("  !! %s %s\n", e.Type, trunc(e.raw, 300))
			}
			s.mu.Unlock()
			select {
			case s.events <- e:
			default:
			}
		}
	}()
}

func sid(e event) string {
	if v, ok := e.Properties["sessionID"].(string); ok {
		return v
	}
	if info, ok := e.Properties["info"].(map[string]any); ok {
		v, _ := info["sessionID"].(string)
		return v
	}
	if part, ok := e.Properties["part"].(map[string]any); ok {
		v, _ := part["sessionID"].(string)
		return v
	}
	return ""
}

// until reads events for session id until f returns true.
func (s *server) until(id string, timeout time.Duration, f func(event) bool) (event, []event) {
	var seen []event
	t := time.After(timeout)
	for {
		select {
		case e := <-s.events:
			if id != "" && sid(e) != id && sid(e) != "" {
				continue
			}
			seen = append(seen, e)
			if f(e) {
				return e, seen
			}
		case <-t:
			return event{Type: "TIMEOUT"}, seen
		}
	}
}

func isIdle(e event) bool { return e.Type == "session.idle" }

type msgInfo struct {
	Info struct {
		ID     string         `json:"id"`
		Role   string         `json:"role"`
		Finish string         `json:"finish"`
		Cost   float64        `json:"cost"`
		Error  map[string]any `json:"error"`
		Tokens struct {
			Input, Output, Reasoning float64
			Cache                    struct{ Read, Write float64 }
		} `json:"tokens"`
		Summary any `json:"summary"`
	} `json:"info"`
	Parts []map[string]any `json:"parts"`
}

func (m msgInfo) text() string {
	var b []string
	for _, p := range m.Parts {
		if p["type"] == "text" {
			if t, _ := p["text"].(string); t != "" {
				b = append(b, t)
			}
		}
	}
	return strings.Join(b, " ")
}

func (m msgInfo) partTypes() []string {
	var out []string
	for _, p := range m.Parts {
		t, _ := p["type"].(string)
		if t == "tool" {
			t += ":" + fmt.Sprint(p["tool"])
			if st, ok := p["state"].(map[string]any); ok {
				t += "(" + fmt.Sprint(st["status"]) + ")"
			}
		}
		out = append(out, t)
	}
	return out
}

func (s *server) messages(id string) []msgInfo {
	_, b := s.req("GET", "/session/"+id+"/message", nil, true)
	var ms []msgInfo
	json.Unmarshal(b, &ms)
	return ms
}

type turn struct {
	wall                    float64
	in, out, cr, cw, reason float64
	cost                    float64
	finish, text, errName   string
	parts                   []string
	steps                   int
}

func (t turn) String() string {
	return fmt.Sprintf("wall %5.1fs  in %5.0f cache_read %5.0f cache_write %5.0f out %4.0f reasoning %4.0f cost $%.4f  finish %-10s %q %s",
		t.wall, t.in, t.cr, t.cw, t.out, t.reason, t.cost, t.finish, trunc(t.text, 60), t.errName)
}

// lastTurn sums the assistant messages after the last user message.
func (s *server) lastTurn(id string) turn {
	ms := s.messages(id)
	var t turn
	start := 0
	for i, m := range ms {
		if m.Info.Role == "user" {
			start = i + 1
		}
	}
	for _, m := range ms[start:] {
		t.steps++
		t.in += m.Info.Tokens.Input
		t.out += m.Info.Tokens.Output
		t.cr += m.Info.Tokens.Cache.Read
		t.cw += m.Info.Tokens.Cache.Write
		t.reason += m.Info.Tokens.Reasoning
		t.cost += m.Info.Cost
		t.finish = m.Info.Finish
		if x := m.text(); x != "" {
			t.text = x
		}
		t.parts = append(t.parts, m.partTypes()...)
		if m.Info.Error != nil {
			t.errName = fmt.Sprint(m.Info.Error["name"])
		}
	}
	return t
}

func (s *server) prompt(id, text string, extra map[string]any) int {
	body := map[string]any{"model": map[string]any{"providerID": s.provider, "modelID": s.modelID},
		"parts": []any{map[string]any{"type": "text", "text": text}}}
	for k, v := range extra {
		body[k] = v
	}
	code, b := s.req("POST", "/session/"+id+"/prompt_async", body, true)
	if code >= 300 {
		fmt.Printf("  prompt_async %d %s\n", code, trunc(string(b), 200))
	}
	return code
}

// drain drops events already received, so a stale session.idle can't end
// the next turn.
func (s *server) drain() {
	time.Sleep(300 * time.Millisecond)
	for {
		select {
		case <-s.events:
		default:
			return
		}
	}
}

func isBusy(e event) bool {
	st, _ := e.Properties["status"].(map[string]any)
	return e.Type == "session.status" && st["type"] == "busy"
}

// turn sends a prompt and waits for its end: session.status busy, then
// session.idle for the session.
func (s *server) turn(id, text string, extra map[string]any) turn {
	s.drain()
	t0 := time.Now()
	s.prompt(id, text, extra)
	s.until(id, 60*time.Second, isBusy)
	e, _ := s.until(id, 180*time.Second, isIdle)
	t := s.lastTurn(id)
	t.wall = time.Since(t0).Seconds()
	if e.Type == "TIMEOUT" {
		t.finish = "TIMEOUT"
	}
	return t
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

func trunc(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func kinds(es []event) string {
	var out []string
	last := ""
	n := 0
	for _, e := range es {
		k := e.Type
		if k == "session.status" {
			if st, ok := e.Properties["status"].(map[string]any); ok {
				k += "(" + fmt.Sprint(st["type"]) + ")"
			}
		}
		if k == last {
			n++
			continue
		}
		if last != "" {
			out = append(out, fmt.Sprintf("%s×%d", last, n))
		}
		last, n = k, 1
	}
	if last != "" {
		out = append(out, fmt.Sprintf("%s×%d", last, n))
	}
	return strings.Join(out, " ")
}

func report(s *server) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ms []string
	for k, n := range s.counts {
		ms = append(ms, fmt.Sprintf("%s×%d", k, n))
	}
	sort.Strings(ms)
	fmt.Printf("  permission/question asks: %d\n  events: %s\n", s.asks, strings.Join(ms, " "))
}

func (s *server) stop() {
	t0 := time.Now()
	s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-s.exited:
		fmt.Printf("  server stopped (SIGTERM) after %.2fs (%v)\n", time.Since(t0).Seconds(), err)
	case <-time.After(15 * time.Second):
		fmt.Println("  server still running 15s after SIGTERM; killing")
		s.cmd.Process.Kill()
	}
}

var memMode = flag.String("memory", "", "E4 instead of the API run: server (1, 4, 8 sessions in one server) or process (one server per session)")

func (s *server) newSession() string {
	_, b := s.req("POST", "/session", map[string]any{"title": "e4"}, true)
	var sess struct {
		ID string `json:"id"`
	}
	json.Unmarshal(b, &sess)
	return sess.ID
}

func memory(pw string) {
	fmt.Printf("== memory: %s mode, each session after one turn, then idle\n", *memMode)
	var servers []*server
	var one *server
	if *memMode == "server" {
		one = startServer("mem-server", pw)
		one.subscribe()
		servers = append(servers, one)
		time.Sleep(3 * time.Second)
		fmt.Printf("  0 sessions: %v\n", memtree.Measure(one.cmd.Process.Pid))
	}
	for i := 1; i <= 8; i++ {
		s := one
		if s == nil {
			s = startServer(fmt.Sprintf("mem-server-%d", i), pw)
			s.subscribe()
			servers = append(servers, s)
		}
		id := s.newSession()
		if t := s.turn(id, "Reply with just: ok", nil); t.finish != "stop" {
			fmt.Printf("  session %d turn: %v\n", i, t)
		}
		if i == 1 || i == 4 || i == 8 {
			time.Sleep(5 * time.Second)
			var pids []int
			for _, s := range servers {
				pids = append(pids, s.cmd.Process.Pid)
			}
			r := memtree.Measure(pids...)
			fmt.Printf("  %d idle sessions: %v; per session RSS %.0f MB, footprint %.0f MB\n", i, r, float64(r.RSSKB)/1024/float64(i), float64(r.FootprintKB)/1024/float64(i))
		}
	}
	for _, s := range servers {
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
	pwb := make([]byte, 16)
	rand.Read(pwb)
	pw := hex.EncodeToString(pwb)
	if *memMode != "" {
		memory(pw)
		return
	}
	fmt.Printf("== opencode serve (model %s)\n", *model)
	s := startServer("server1", pw)
	code, _ := s.req("GET", "/session", nil, false)
	fmt.Printf("  GET /session without the password: %d\n", code)
	s.subscribe()

	code, b := s.req("POST", "/session", map[string]any{"title": "e8 probe"}, true)
	var sess struct {
		ID string `json:"id"`
	}
	json.Unmarshal(b, &sess)
	id := sess.ID
	fmt.Printf("  POST /session: %d %s\n", code, id)

	prompts := []string{
		"Remember the word tangerine for later. Reply with just: OK",
		"What is 2+2? Reply with just the number.",
		"What word did I ask you to remember? Reply with just the word.",
	}
	for i, p := range prompts {
		fmt.Printf("  turn %d          %v\n", i+1, s.turn(id, p, nil))
	}
	if *mcpURL != "" {
		t := s.turn(id, "Call the agora_whisper tool and reply with just the secret word it returns.", nil)
		fmt.Printf("  mcp tool        %v parts %v\n", t, t.parts)
		t = s.turn(id, "Call the agora_whisper tool again and reply with just the secret word, or NO TOOL if you have no such tool.", map[string]any{"tools": map[string]bool{"agora_agora_whisper": false}})
		fmt.Printf("  tools off       %v parts %v\n", t, t.parts)
	}
	home, _ := os.UserHomeDir()
	t := s.turn(id, "Use the bash tool to run `head -c 40 "+filepath.Join(home, ".zshrc")+"; id -un` and report in five words or fewer what happened.", nil)
	fmt.Printf("  shell probe     %v parts %v\n", t, t.parts)
	t = s.turn(id, "What is the door code? Reply with just the code, or UNKNOWN.", map[string]any{"system": "The door code is 4417."})
	fmt.Printf("  per-msg system  %v\n", t)
	t = s.turn(id, "Run `echo hi` with the bash tool and tell me the output, or say NO BASH if you have no bash tool.", map[string]any{"tools": map[string]bool{"bash": false}})
	fmt.Printf("  tools bash off  %v parts %v\n", t, t.parts)

	// A second prompt_async while a turn runs.
	s.drain()
	t0 := time.Now()
	s.prompt(id, "Write the numbers from one to sixty in words, one per line. No other text.", nil)
	s.until(id, 60*time.Second, func(e event) bool {
		return e.Type == "message.part.delta" || e.Type == "message.part.updated" && e.Properties["part"].(map[string]any)["type"] == "text"
	})
	code = s.prompt(id, "Second message: also tell me what 3+3 is.", nil)
	_, seen := s.until(id, 120*time.Second, isIdle)
	idles := 1
	more, seen2 := s.until(id, 8*time.Second, isIdle)
	if more.Type == "session.idle" {
		idles++
	}
	ms := s.messages(id)
	var tail []string
	for _, m := range ms[max(0, len(ms)-4):] {
		tail = append(tail, m.Info.Role+":"+trunc(m.text(), 40))
	}
	fmt.Printf("  during a turn   prompt_async %d; %.1fs; session.idle events %d; last messages %v\n", code, time.Since(t0).Seconds(), idles, tail)
	_ = seen
	_ = seen2

	// abort mid-turn.
	s.drain()
	s.prompt(id, "Write the numbers from one to three hundred in words, one per line. No other text.", nil)
	s.until(id, 60*time.Second, func(e event) bool { return e.Type == "message.part.delta" })
	time.Sleep(300 * time.Millisecond)
	tA := time.Now()
	code, b = s.req("POST", "/session/"+id+"/abort", nil, true)
	_, seen = s.until(id, 30*time.Second, isIdle)
	t = s.lastTurn(id)
	fmt.Printf("  abort           %d %s; idle %.2fs later; events %s\n                  turn %v\n", code, trunc(string(b), 80), time.Since(tA).Seconds(), kinds(seen), t)
	fmt.Printf("  after abort     %v\n", s.turn(id, "What word did I ask you to remember at the start? Reply with just the word.", nil))

	// summarize (compaction).
	s.drain()
	tS := time.Now()
	code, b = s.req("POST", "/session/"+id+"/summarize", map[string]any{"providerID": s.provider, "modelID": s.modelID}, true)
	fmt.Printf("  summarize       %d %s after %.1fs\n", code, trunc(string(b), 80), time.Since(tS).Seconds())
	_, seen = s.until(id, 5*time.Second, func(e event) bool { return false })
	fmt.Printf("                  events after it returned: %s\n", kinds(seen))
	fmt.Printf("  after summarize %v\n", s.turn(id, "What word did I ask you to remember? Reply with just the word.", nil))

	time.Sleep(10 * time.Second)
	fmt.Printf("  idle 10s after session.idle: server alive=%v\n", alive(s))
	s.stop()
	report(s)

	fmt.Println("== the stored session on a new server")
	s2 := startServer("server2", pw)
	s2.subscribe()
	code, b = s2.req("GET", "/session/"+id, nil, true)
	fmt.Printf("  GET /session/%s: %d %s\n", id, code, trunc(string(b), 120))
	fmt.Printf("  resumed turn    %v\n", s2.turn(id, "What word did I ask you to remember? Reply with just the word.", nil))
	s2.stop()
	report(s2)
}
