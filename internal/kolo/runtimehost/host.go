package runtimehost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/runtime"
)

// Host serves one runtime to one controller (the runner) over a Unix
// socket. It ends when the runtime exits, or when the controller goes away
// (the runner stopped or crashed): then it stops the runtime at its turn
// boundary, so the next runner resumes the saved session.
type Host struct {
	// Out gets the readable, redacted view of the session.
	Out io.Writer
	// Logf logs the host's own side (nil: to Out).
	Logf func(format string, args ...any)
	// IdleGrace is how long the host waits for a running turn when its
	// controller goes away (default 30s), before interrupting it.
	IdleGrace time.Duration

	mu       sync.Mutex
	rt       runtime.Runtime
	spec     *runner.LiveSpec
	narrowed atomic.Bool
	wmu      sync.Mutex
	conn     net.Conn
	done     chan struct{} // closed once the runtime has exited
	doneOnce sync.Once
	viewMu   sync.Mutex
}

func (h *Host) finish() { h.doneOnce.Do(func() { close(h.done) }) }

func (h *Host) logf(format string, args ...any) {
	if h.Logf != nil {
		h.Logf(format, args...)
		return
	}
	h.view("kolo: " + fmt.Sprintf(format, args...))
}

// alert shows a problem with the runtime's process in the view and tells
// the runner, which logs it (0189).
func (h *Host) alert(msg string) {
	h.view("⚠ " + msg)
	h.send(Message{Op: OpEvent, Event: &runner.LiveEvent{Kind: runner.LiveNotice, Err: msg}})
}

// view writes one line of the session's view.
func (h *Host) view(line string) {
	if h.Out == nil {
		return
	}
	h.viewMu.Lock()
	defer h.viewMu.Unlock()
	fmt.Fprintf(h.Out, "%s %s\n", time.Now().Format("15:04:05"), clean(line))
}

// Serve accepts the controller on ln and serves it until the runtime has
// exited or the controller is gone (and the runtime stopped). Connections
// from another user are refused, as is a second controller.
func (h *Host) Serve(ln net.Listener) error {
	h.done = make(chan struct{})
	uid := os.Getuid()
	conns := make(chan net.Conn)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				close(conns)
				return
			}
			uc, ok := c.(*net.UnixConn)
			if !ok {
				c.Close()
				continue
			}
			if peer, err := peerUID(uc); err != nil || peer != uid {
				h.logf("refused a connection from uid %d (%v)", peer, err)
				c.Close()
				continue
			}
			conns <- c
		}
	}()
	var c net.Conn
	select {
	case c = <-conns:
	case <-time.After(time.Minute):
		return errors.New("runtime host: no controller connected within a minute")
	}
	if c == nil {
		return errors.New("runtime host: the socket closed")
	}
	// A second controller is refused while this one is connected.
	go func() {
		for extra := range conns {
			h.logf("refused a second controller")
			extra.Close()
		}
	}()
	h.conn = c
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		h.read(c)
	}()
	select {
	case <-h.done:
		c.Close()
		<-gone
	case <-gone:
		h.controllerGone()
	}
	return nil
}

// controllerGone stops the runtime: the runner that started it is gone.
func (h *Host) controllerGone() {
	h.mu.Lock()
	rt := h.rt
	h.mu.Unlock()
	if rt == nil {
		return
	}
	h.view("■ the runner disconnected: stopping at the turn boundary (the session is saved and resumes in the next process)")
	grace := h.IdleGrace
	if grace <= 0 {
		grace = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if !rt.Idle() {
		go func() {
			<-ctx.Done()
			_ = rt.Interrupt(context.Background())
		}()
	}
	_ = rt.Stop(ctx)
	<-h.done
}

// Signalled stops the host for a signal (0179). The runner is told first
// (a closing event), so it treats the end as a stop, not a failure. A
// hangup is a person closing the host's terminal in Belfry or Batty,
// which sends SIGTERM two seconds later and SIGKILL two after that: a
// running turn is interrupted at once (its session is saved up to there)
// and the runtime stopped within that time. Other signals wait up to 30
// seconds for the turn's end.
func (h *Host) Signalled(hangup bool, name string) {
	why := "stopped by " + name
	if hangup {
		why = "its terminal was closed"
	}
	h.view("■ " + why + ": stopping at the turn boundary (the session is saved and resumes in the next process)")
	h.send(Message{Op: OpEvent, Event: &runner.LiveEvent{Kind: runner.LiveClosing, Err: why}})
	h.mu.Lock()
	rt := h.rt
	h.mu.Unlock()
	if rt == nil {
		return
	}
	grace := 30 * time.Second
	if hangup {
		grace = 1500 * time.Millisecond
		if !rt.Idle() {
			ictx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = rt.Interrupt(ictx)
			cancel()
		}
	}
	h.Stop(grace)
}

// Stop stops the runtime (a signal to the host process: SIGTERM, or
// SIGHUP when a person closes its terminal).
func (h *Host) Stop(grace time.Duration) {
	h.mu.Lock()
	rt := h.rt
	h.mu.Unlock()
	if rt == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	_ = rt.Stop(ctx)
}

func (h *Host) send(m Message) {
	b, err := encodeLine(m)
	if err != nil {
		return
	}
	h.wmu.Lock()
	defer h.wmu.Unlock()
	if h.conn != nil {
		_ = h.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
		_, _ = h.conn.Write(b)
	}
}

func (h *Host) read(c net.Conn) {
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			h.send(Message{Op: OpResult, Error: "bad request: " + err.Error()})
			continue
		}
		go h.handle(req)
	}
}

func (h *Host) handle(req Request) {
	res := Message{Op: OpResult, ID: req.ID}
	fail := func(err error) {
		res.Error = err.Error()
		h.send(res)
	}
	h.mu.Lock()
	rt := h.rt
	h.mu.Unlock()
	ctx := context.Background()
	switch req.Op {
	case OpHello:
		res.Version, res.Pid = Version, os.Getpid()
		if req.Version != Version {
			res.Error = fmt.Sprintf("protocol version %d, this host speaks %d", req.Version, Version)
		}
	case OpStart:
		if req.Spec == nil {
			fail(errors.New("start: no spec"))
			return
		}
		if err := h.start(req.Spec, req.Adapter); err != nil {
			fail(err)
			return
		}
		h.mu.Lock()
		rt = h.rt
		h.mu.Unlock()
		res.SessionID, res.Steers = rt.SessionID(), rt.Capabilities().Steer
	case OpSend:
		if rt == nil || req.Turn == nil {
			fail(errors.New("send: not started, or no turn"))
			return
		}
		d, err := rt.Send(ctx, runtime.Turn{ID: req.Turn.ID, Text: req.Turn.Text})
		if err != nil {
			fail(err)
			return
		}
		res.Delivery = d.String()
		text, _ := runner.Redact(req.Turn.Text)
		h.view(fmt.Sprintf("▶ turn %s (%s): %s", shortID(req.Turn.ID), res.Delivery, firstLine(lastPart(text), 200)))
	case OpInterrupt, OpCompact, OpNarrow, OpStop, OpStatus:
		if rt == nil {
			fail(errors.New(req.Op + ": not started"))
			return
		}
		var err error
		switch req.Op {
		case OpInterrupt:
			err = rt.Interrupt(ctx)
		case OpCompact:
			err = rt.Compact(ctx)
		case OpNarrow:
			if !h.narrowed.Swap(true) {
				h.view("⚠ narrowed: the session read third-party content; network cut to the model provider and Agora for the rest of this process")
			}
		case OpStop:
			grace := time.Duration(req.GraceMS) * time.Millisecond
			if grace <= 0 {
				grace = time.Minute
			}
			sctx, cancel := context.WithTimeout(ctx, grace)
			err = rt.Stop(sctx)
			cancel()
		case OpStatus:
			res.Idle, res.SessionID = rt.Idle(), rt.SessionID()
		}
		if err != nil {
			fail(err)
			return
		}
	default:
		fail(fmt.Errorf("unknown op %q", req.Op))
		return
	}
	h.send(res)
}

// start launches the runtime for spec.
func (h *Host) start(ls *runner.LiveSpec, adapter string) error {
	h.mu.Lock()
	if h.rt != nil {
		h.mu.Unlock()
		return runtime.ErrStarted
	}
	name := adapter
	if name == "" {
		name = ls.Runtime
	}
	f, ok := runtime.Lookup(name)
	if !ok {
		h.mu.Unlock()
		return fmt.Errorf("no live adapter for %s (have %s)", name, strings.Join(runtime.Registered(), ", "))
	}
	rt := f()
	h.rt, h.spec = rt, ls
	h.mu.Unlock()
	h.narrowed.Store(ls.Narrowed)
	spec := runner.NewSpec(runtime.Spec{
		Runtime: ls.Runtime, Bin: ls.Bin, Name: ls.Name,
		Home: ls.Home, WorkDir: ls.WorkDir, StartDir: ls.StartDir, Scratch: ls.Scratch, StateDir: ls.StateDir, Deny: ls.Deny,
		Outer: ls.Outer, UnsandboxedShell: ls.UnsandboxedShell, NetHosts: ls.NetHosts, CodexNetwork: ls.CodexNetwork, Access: ls.Access,
		System: ls.System, Model: ls.Model, Effort: ls.Effort, Compact: ls.Compact, Skills: ls.Skills,
		MCPURL: ls.MCPURL, MCPSecret: ls.MCPSecret, SessionID: ls.SessionID, ResumeID: ls.ResumeID,
		Env: ls.Env, CodexHome: ls.CodexHome, OpenCodePlugins: ls.OpenCodePlugins,
		Logf:      h.logf,
		Alert:     h.alert,
		StopGrace: time.Duration(ls.StopGraceMS) * time.Millisecond,
	})
	if ls.Sandbox != nil {
		// NewSandbox again, whatever the runner sent: one started before an
		// update leaves out what this host's policy needs (0200).
		sb := runner.NewSandbox(*ls.Sandbox)
		sb.Narrow = h.narrowed.Load
		sb.Logf = h.logf
		spec.Confine = sb
	}
	how := "a fresh session"
	if ls.ResumeID != "" {
		how = "resuming session " + ls.ResumeID
	}
	confined := "unconfined"
	if ls.Sandbox != nil {
		confined = "in kolo's " + ls.Sandbox.Mech + " sandbox"
	}
	h.view(fmt.Sprintf("● %s: %s %s, %s, %s (host pid %d)", ls.Name, ls.Runtime, orDash(ls.Model), how, confined, os.Getpid()))
	if ls.Narrowed {
		h.view("⚠ narrowed from the start: the session holds third-party content; network cut to the model provider and Agora")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// Events before Start: Events is valid before Start, and an adapter
	// blocks on a full channel.
	go h.pump(rt)
	if err := rt.Start(ctx, spec); err != nil {
		h.view("✗ start failed: " + firstLine(err.Error(), 300))
		h.mu.Lock()
		h.rt = nil
		h.mu.Unlock()
		h.finish()
		return err
	}
	return nil
}

// pump forwards the runtime's events to the controller and the view.
func (h *Host) pump(rt runtime.Runtime) {
	for ev := range rt.Events() {
		le := runner.LiveEvent{Kind: string(ev.Kind), TurnID: ev.TurnID, At: ev.At, Text: ev.Text, Usage: ev.Usage,
			Status: string(ev.Status), Err: ev.Err, SessionID: ev.SessionID, ExitCode: ev.ExitCode}
		if ev.Usage != nil {
			le.Context = ev.Usage.Context
		}
		if ev.Kind == runtime.KindStep {
			st := ev.Step
			le.Step = &st
		}
		h.viewEvent(le)
		h.send(Message{Op: OpEvent, Event: &le})
		if ev.Kind == runtime.KindExited {
			break
		}
	}
	h.finish()
}

// viewEvent writes an event's line in the view. Steps are already
// redacted; text is redacted here.
func (h *Host) viewEvent(ev runner.LiveEvent) {
	switch ev.Kind {
	case runner.LiveStep:
		if ev.Step != nil {
			h.view("  · " + ev.Step.Text)
		}
	case runner.LiveText:
		t, _ := runner.Redact(ev.Text)
		h.view("  ✎ " + firstLine(t, 240))
	case runner.LiveTurnEnd:
		line := fmt.Sprintf("■ turn %s %s", shortID(ev.TurnID), ev.Status)
		if u := ev.Usage; u != nil {
			line += fmt.Sprintf(" (%d in, %d cache read, %d cache write, %d out)", u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.OutputTokens)
		}
		if ev.Err != "" {
			e, _ := runner.Redact(ev.Err)
			line += ": " + firstLine(e, 200)
		}
		h.view(line)
	case runner.LiveCompacted:
		h.view("  ⇣ compacted")
	case runner.LiveExited:
		h.view(fmt.Sprintf("● exited (code %d) %s", ev.ExitCode, firstLine(ev.Err, 200)))
	}
}

// clean drops control characters (and the C1 range) from a view line:
// model and tool output can't drive the viewer's terminal (0179).
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s)
}

func shortID(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

func orDash(s string) string {
	if s == "" {
		return "(default model)"
	}
	return s
}

// lastPart is a turn's last section: the request, after the room's
// context.
func lastPart(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "\n## "); i >= 0 && i < len(s)-1 {
		return s[i+1:]
	}
	return s
}

func firstLine(s string, n int) string {
	s = strings.TrimSpace(s)
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > n {
		return string([]rune(s)[:n]) + "…"
	}
	return s
}
