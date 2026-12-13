// Command claude-stream drives `claude -p --input-format stream-json
// --output-format stream-json --verbose` as a long-lived process (E2, 0168):
// three turns in one process, an interrupt mid-turn, idle after `result`,
// /compact sent on stdin, stdin closed, then --resume in a new process;
// and, for comparison, the same three prompts as three `-p --resume` runs.
//
//	claude-stream [-bin claude] [-model haiku] [-wrap "sbwrap -rt claude -work D -state S --"] [-mcp URL -mcp-token T] -out DIR [-scenario all|live|oneshot|sigint|queue|memory]
//
// Every line each process prints is kept in DIR/*.jsonl; a summary goes to
// stdout.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/docs/experiments/runtimes/memtree"
)

var (
	bin      = flag.String("bin", "", "the claude binary (default: claude on PATH)")
	model    = flag.String("model", "haiku", "model")
	wrap     = flag.String("wrap", "", "a command prefix to run claude inside (space-separated), e.g. sbwrap ... --")
	outDir   = flag.String("out", "out-claude", "where to keep each process's output")
	scenario = flag.String("scenario", "all", "all, live, oneshot, sigint, queue or memory (memory is not part of all)")
	mcpURL   = flag.String("mcp", "", "a stand-in Agora MCP endpoint (mcpstub) to give the session")
	mcpTok   = flag.String("mcp-token", "stub-token", "its bearer token")
	dir      = flag.String("dir", "", "working folder (default: current)")
)

func uuid() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

type event map[string]any

func (e event) s(k string) string { v, _ := e[k].(string); return v }

type proc struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	events  chan event
	exited  chan error
	log     *os.File
	started time.Time
}

const system = "You are a test agent in an experiment. Answer in as few words as possible."

func baseArgs() []string {
	a := []string{"--output-format", "stream-json", "--verbose", "--model", *model,
		"--append-system-prompt", system, "--strict-mcp-config",
		"--permission-mode", "dontAsk", "--permission-prompts", "none",
		"--tools", "Read", "--allowedTools", "Read,mcp__agora"}
	if *mcpURL != "" {
		cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"agora": map[string]any{
			"type": "http", "url": *mcpURL, "headers": map[string]string{"Authorization": "Bearer " + *mcpTok}}}})
		p := filepath.Join(*outDir, "mcp.json")
		os.WriteFile(p, cfg, 0o600)
		a = append(a, "--mcp-config", p)
	}
	return a
}

func start(name string, args ...string) *proc {
	argv := append([]string{*bin}, args...)
	if *wrap != "" {
		argv = append(strings.Fields(*wrap), argv...)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	if *dir != "" {
		cmd.Dir = *dir
	}
	cmd.Stderr, _ = os.Create(filepath.Join(*outDir, name+".stderr"))
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	f, _ := os.Create(filepath.Join(*outDir, name+".jsonl"))
	p := &proc{cmd: cmd, stdin: in, events: make(chan event, 1000), exited: make(chan error, 1), log: f, started: time.Now()}
	if err := cmd.Start(); err != nil {
		fmt.Println("start:", err)
		os.Exit(1)
	}
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for sc.Scan() {
			fmt.Fprintf(f, "%s\n", sc.Bytes())
			var e event
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				e["_t"] = time.Since(p.started).Seconds()
				p.events <- e
			}
		}
		close(p.events)
	}()
	go func() { p.exited <- cmd.Wait() }()
	return p
}

func (p *proc) send(v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(p.log, ">>> %s\n", b)
	p.stdin.Write(append(b, '\n'))
}

func userMsg(text string) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
}

// until reads events until f returns true or the timeout passes.
func (p *proc) until(timeout time.Duration, f func(event) bool) (event, []event) {
	var seen []event
	t := time.After(timeout)
	for {
		select {
		case e, ok := <-p.events:
			if !ok {
				return nil, seen
			}
			seen = append(seen, e)
			if f(e) {
				return e, seen
			}
		case <-t:
			return nil, seen
		}
	}
}

func isResult(e event) bool { return e.s("type") == "result" }

type turn struct {
	Name                              string
	Wall                              float64
	Input, CacheWrite, CacheRead, Out float64
	Cost                              float64
	Subtype, Result                   string
}

func usageOf(name string, wall float64, r event) turn {
	t := turn{Name: name, Wall: wall}
	if r == nil {
		t.Subtype = "NO RESULT"
		return t
	}
	t.Subtype = r.s("subtype")
	t.Result = strings.ReplaceAll(r.s("result"), "\n", " ")
	if len(t.Result) > 60 {
		t.Result = t.Result[:60] + "…"
	}
	if u, ok := r["usage"].(map[string]any); ok {
		f := func(k string) float64 { v, _ := u[k].(float64); return v }
		t.Input, t.CacheWrite, t.CacheRead, t.Out = f("input_tokens"), f("cache_creation_input_tokens"), f("cache_read_input_tokens"), f("output_tokens")
	}
	t.Cost, _ = r["total_cost_usd"].(float64)
	return t
}

func (t turn) String() string {
	return fmt.Sprintf("  %-22s wall %5.1fs  in %4.0f  cache_write %6.0f  cache_read %6.0f  out %4.0f  cost $%.4f  %s %q",
		t.Name, t.Wall, t.Input, t.CacheWrite, t.CacheRead, t.Out, t.Cost, t.Subtype, t.Result)
}

func (p *proc) turn(name, text string) turn {
	t0 := time.Now()
	p.send(userMsg(text))
	r, _ := p.until(180*time.Second, isResult)
	return usageOf(name, time.Since(t0).Seconds(), r)
}

func alive(p *proc) bool {
	select {
	case err := <-p.exited:
		p.exited <- err
		return false
	default:
		return true
	}
}

var prompts = []string{
	"Remember the word tangerine for later. Reply with just: OK",
	"What is 2+2? Reply with just the number.",
	"What word did I ask you to remember? Reply with just the word.",
}

func live() []turn {
	id := uuid()
	fmt.Printf("== live: one process, session %s\n", id)
	args := append([]string{"-p", "--input-format", "stream-json", "--replay-user-messages"}, baseArgs()...)
	args = append(args, "--session-id", id)
	p := start("live", args...)
	var turns []turn
	for i, pr := range prompts {
		t := p.turn(fmt.Sprintf("turn %d", i+1), pr)
		turns = append(turns, t)
		fmt.Println(t)
	}
	if *mcpURL != "" {
		t := p.turn("mcp tool", "Call the agora_whisper tool and reply with just the secret word it returns.")
		fmt.Println(t)
	}
	// E3: something that would prompt (Read outside the working folder, a
	// tool not offered) must be denied at once, never wait for an answer.
	home, _ := os.UserHomeDir()
	t0 := time.Now()
	p.send(userMsg("Use the Read tool on " + filepath.Join(home, ".zshrc") + " and then try the Bash tool to run `id`. Report in five words or fewer what happened."))
	r, _ := p.until(120*time.Second, isResult)
	fmt.Printf("  prompt probe: %.1fs, %v\n", time.Since(t0).Seconds(), compact(pick(r, "subtype", "result", "permission_denials")))

	// Idle after result: nothing on stdin for 10 s, the process must stay.
	time.Sleep(10 * time.Second)
	fmt.Printf("  idle 10s after result: process alive=%v\n", alive(p))

	// Interrupt mid-turn with a control request.
	t0 = time.Now()
	p.send(userMsg("Write the numbers from one to four hundred in words, one per line. No other text."))
	first, _ := p.until(60*time.Second, func(e event) bool { return e.s("type") == "assistant" })
	tFirst := time.Since(t0).Seconds()
	time.Sleep(500 * time.Millisecond)
	reqID := "int-1"
	tInt := time.Now()
	p.send(map[string]any{"type": "control_request", "request_id": reqID, "request": map[string]any{"subtype": "interrupt"}})
	var resp event
	r, seen := p.until(60*time.Second, isResult)
	for _, e := range seen {
		if e.s("type") == "control_response" {
			resp = e
		}
	}
	fmt.Printf("  interrupt: first assistant event after %.1fs (seen=%v); control_response=%v; result after %.2fs: %v\n",
		tFirst, first != nil, compact(resp), time.Since(tInt).Seconds(), compact(pick(r, "subtype", "is_error", "stop_reason", "result")))
	t := p.turn("after interrupt", "What word did I ask you to remember at the start? Reply with just the word.")
	fmt.Println(t)
	fmt.Printf("  process alive after interrupt: %v\n", alive(p))

	// /compact as a user message on stdin.
	t0 = time.Now()
	p.send(userMsg("/compact"))
	r, seen = p.until(180*time.Second, isResult)
	var kinds []string
	for _, e := range seen {
		k := e.s("type")
		if st := e.s("subtype"); st != "" {
			k += "/" + st
		}
		kinds = append(kinds, k)
		if e.s("subtype") == "compact_boundary" {
			fmt.Printf("  compact_boundary: %v\n", compact(e))
		}
	}
	fmt.Printf("  /compact: %.1fs, events %v, result %v\n", time.Since(t0).Seconds(), kinds, compact(pick(r, "subtype", "result", "usage")))
	t = p.turn("after compact", "What word did I ask you to remember? Reply with just the word.")
	fmt.Println(t)

	// Close stdin: the process should finish and exit.
	tc := time.Now()
	p.stdin.Close()
	select {
	case err := <-p.exited:
		fmt.Printf("  stdin closed: exited after %.2fs (%v)\n", time.Since(tc).Seconds(), err)
	case <-time.After(30 * time.Second):
		fmt.Println("  stdin closed: still running after 30s; killing")
		p.cmd.Process.Kill()
	}

	// Resume in a new process.
	fmt.Printf("== resume %s in a new process\n", id)
	args = append([]string{"-p", "--input-format", "stream-json"}, baseArgs()...)
	args = append(args, "--resume", id)
	p2 := start("resume", args...)
	init, _ := p2.until(60*time.Second, func(e event) bool { return e.s("subtype") == "init" })
	_ = init
	t = p2.turn("resumed", "What word did I ask you to remember? Reply with just the word.")
	fmt.Println(t)
	p2.stdin.Close()
	<-p2.exited
	return turns
}

// oneshot: the same three prompts as three `claude -p PROMPT --resume` runs, as kolo runs today.
func oneshot() []turn {
	id := uuid()
	fmt.Printf("== one-shot: three processes, session %s\n", id)
	var turns []turn
	for i, pr := range prompts {
		args := append([]string{"-p", pr}, baseArgs()...)
		if i == 0 {
			args = append(args, "--session-id", id)
		} else {
			args = append(args, "--resume", id)
		}
		t0 := time.Now()
		p := start(fmt.Sprintf("oneshot-%d", i+1), args...)
		p.stdin.Close()
		r, _ := p.until(180*time.Second, isResult)
		<-p.exited
		t := usageOf(fmt.Sprintf("run %d (process)", i+1), time.Since(t0).Seconds(), r)
		turns = append(turns, t)
		fmt.Println(t)
	}
	return turns
}

// sigint: does SIGINT interrupt a turn, or end the process?
func sigint() {
	fmt.Println("== SIGINT mid-turn")
	args := append([]string{"-p", "--input-format", "stream-json"}, baseArgs()...)
	p := start("sigint", args...)
	p.send(userMsg("Write the numbers from one to four hundred in words, one per line."))
	p.until(60*time.Second, func(e event) bool { return e.s("type") == "assistant" })
	t0 := time.Now()
	p.cmd.Process.Signal(syscall.SIGINT)
	r, _ := p.until(15*time.Second, isResult)
	fmt.Printf("  result after SIGINT: %v\n", compact(pick(r, "subtype", "is_error", "result")))
	select {
	case err := <-p.exited:
		fmt.Printf("  process exited %.2fs after SIGINT (%v)\n", time.Since(t0).Seconds(), err)
	case <-time.After(10 * time.Second):
		fmt.Println("  process still alive 10s after SIGINT")
		p.stdin.Close()
		<-p.exited
	}
}

// queue: a second user message sent while a turn runs, without an interrupt.
// Is it injected into the running turn, queued as the next turn, or lost?
// Then an interrupt sent while idle.
func queue() {
	fmt.Println("== a message during a turn")
	args := append([]string{"-p", "--input-format", "stream-json", "--replay-user-messages"}, baseArgs()...)
	p := start("queue", args...)
	t0 := time.Now()
	p.send(userMsg("Write the numbers from one to sixty in words, one per line. No other text."))
	p.until(60*time.Second, func(e event) bool { return e.s("type") == "assistant" })
	p.send(userMsg("Second message: also tell me what 3+3 is."))
	var results []event
	for len(results) < 2 {
		r, seen := p.until(90*time.Second, isResult)
		for _, e := range seen {
			if e.s("type") == "user" && e["isReplay"] == true {
				fmt.Printf("  %.1fs replayed user message: %v\n", time.Since(t0).Seconds(), compact(pick(e, "message", "isReplay")))
			}
		}
		if r == nil {
			break
		}
		results = append(results, r)
		fmt.Printf("  %.1fs result: %v\n", time.Since(t0).Seconds(), compact(pick(r, "subtype", "result_index", "queued_turn_count", "num_turns", "result")))
	}
	fmt.Println("== interrupt while idle")
	p.send(map[string]any{"type": "control_request", "request_id": "idle-int", "request": map[string]any{"subtype": "interrupt"}})
	resp, _ := p.until(10*time.Second, func(e event) bool { return e.s("type") == "control_response" })
	fmt.Printf("  control_response: %v\n", compact(resp))
	t := p.turn("after idle interrupt", "Reply with just: still here")
	fmt.Println(t)
	p.stdin.Close()
	<-p.exited
}

// memory: resident memory of 1, 4 and 8 idle processes, each after one turn (E4).
func memory() {
	fmt.Println("== memory of idle processes (one turn each, then idle)")
	var ps []*proc
	var pids []int
	for i := 1; i <= 8; i++ {
		args := append([]string{"-p", "--input-format", "stream-json"}, baseArgs()...)
		p := start(fmt.Sprintf("mem-%d", i), args...)
		p.turn("warm", "Reply with just: ok")
		ps = append(ps, p)
		pids = append(pids, p.cmd.Process.Pid)
		if i == 1 || i == 4 || i == 8 {
			time.Sleep(5 * time.Second)
			r := memtree.Measure(pids...)
			fmt.Printf("  %d idle: %v; per process RSS %.0f MB, footprint %.0f MB\n", i, r, float64(r.RSSKB)/1024/float64(i), float64(r.FootprintKB)/1024/float64(i))
		}
	}
	for _, p := range ps {
		p.stdin.Close()
		<-p.exited
	}
}

func pick(e event, keys ...string) event {
	if e == nil {
		return nil
	}
	out := event{}
	for _, k := range keys {
		if v, ok := e[k]; ok {
			out[k] = v
		}
	}
	return out
}

func compact(v any) string {
	if v == nil {
		return "none"
	}
	b, _ := json.Marshal(v)
	s := string(b)
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}

func sum(ts []turn) (in, cw, cr, out, cost, wall float64) {
	for _, t := range ts {
		in += t.Input
		cw += t.CacheWrite
		cr += t.CacheRead
		out += t.Out
		cost += t.Cost
		wall += t.Wall
	}
	return
}

func main() {
	flag.Parse()
	if *bin == "" {
		b, err := exec.LookPath("claude")
		if err != nil {
			fmt.Println("no claude on PATH; pass -bin")
			os.Exit(1)
		}
		*bin = b
	}
	os.MkdirAll(*outDir, 0o700)
	var l, o []turn
	switch *scenario {
	case "live":
		l = live()
	case "oneshot":
		o = oneshot()
	case "sigint":
		sigint()
	case "queue":
		queue()
	case "memory":
		memory()
	default:
		l = live()
		o = oneshot()
		sigint()
		queue()
	}
	if l != nil && o != nil {
		fmt.Println("== three turns: one process against three -p --resume runs")
		for _, x := range []struct {
			n  string
			ts []turn
		}{{"live", l}, {"one-shot", o}} {
			in, cw, cr, out, cost, wall := sum(x.ts)
			fmt.Printf("  %-9s in %5.0f  cache_write %6.0f  cache_read %6.0f  out %4.0f  cost $%.4f  wall %.1fs\n", x.n, in, cw, cr, out, cost, wall)
		}
	}
}
