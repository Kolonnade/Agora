package runtimehost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/belfry/belfrytest"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

// belfryManager is a Manager whose hosts run in the fake Belfry's
// terminals (as processes: this test binary).
func belfryManager(t *testing.T, f *belfrytest.Fake) *Manager {
	m := testManager(t, false)
	m.Belfry = belfry.New(f.Socket)
	m.WatchOrigin = f.Origin
	return m
}

func belfrySpec(t *testing.T) runner.LiveSpec {
	spec := testSpec(t, "ag1/queue:r1")
	spec.Agent, spec.Room, spec.Proc, spec.Role = "elliot", "studio", "queue", "coder"
	spec.Description = "Agora · @elliot in #studio\x1b[31m · coder\n"
	return spec
}

// TestBelfryHost (0179): the host runs in a Belfry terminal created with
// kolo's argv, client, purpose, policy, tags, labels, display name and
// description; its view is the terminal's output; the description
// follows a claim; the watch link is the web origin's observer link.
func TestBelfryHost(t *testing.T) {
	f := belfrytest.New(t)
	f.Origin = "https://mac.tail1234.ts.net:8443"
	m := belfryManager(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, err := m.Open(ctx, belfrySpec(t))
	if err != nil {
		t.Fatal(err)
	}
	terms := f.Terminals()
	if len(terms) != 1 {
		t.Fatalf("%d terminals, want 1", len(terms))
	}
	term := terms[0]
	req := term.Request
	argv := req["arguments"].([]any)
	if len(argv) < 3 || argv[len(argv)-2] != "--socket" || !strings.HasPrefix(argv[len(argv)-1].(string), m.Dir+"/") {
		t.Errorf("argv %v: want … --socket <hosts>/…", argv)
	}
	want := map[string]any{"purpose": "agent", "controllerPolicy": "creatorOnly", "kind": "terminal", "displayName": "claude @elliot",
		"description": "Agora · @elliot in #studio [31m · coder", "workingDirectory": m.Dir}
	for k, v := range want {
		if req[k] != v {
			t.Errorf("create %s = %q, want %q", k, req[k], v)
		}
	}
	if term.Client != "kolo" {
		t.Errorf("Belfry-Client %q, want kolo", term.Client)
	}
	if s := req["exportSecrets"].([]any); len(s) != 0 {
		t.Errorf("exportSecrets %v: no Belfry secret should enter the host", s)
	}
	var tags []string
	for _, x := range req["tags"].([]any) {
		tags = append(tags, x.(string))
	}
	if !slices.Equal(tags, []string{"agora", "agent.claude"}) {
		t.Errorf("tags %v", tags)
	}
	labels := req["labels"].(map[string]any)
	for k, v := range map[string]string{"agora.agent": "elliot", "agora.room": "studio", "agora.proc": "queue", "runtime": "claude"} {
		if labels[k] != v {
			t.Errorf("label %s = %v, want %s", k, labels[k], v)
		}
	}
	env := req["environment"].(map[string]any)
	if env[hostEnv] != "1" {
		t.Error("the host's environment lacks the manager's Env")
	}

	end := turn(t, h, "turn-1", "Say hello")
	if end.Status != "completed" {
		t.Fatalf("turn: %+v", end)
	}
	lt, ok := h.(runner.LiveTerminal)
	if !ok || lt.TerminalID() != term.ID {
		t.Fatalf("not a LiveTerminal for %s", term.ID)
	}
	if got, want := lt.WatchURL(), "https://mac.tail1234.ts.net:8443/#/t/"+term.ID+"/observer"; got != want {
		t.Errorf("watch %q, want %q", got, want)
	}
	if err := lt.Describe(ctx, "Agora · @elliot in #studio · coder · 1a2b3c4d Upload\tretries"); err != nil {
		t.Fatal(err)
	}
	// The same text again sends nothing.
	_ = lt.Describe(ctx, "Agora · @elliot in #studio · coder · 1a2b3c4d Upload retries")
	if d := term.Descriptions(); !slices.Equal(d, []string{"Agora · @elliot in #studio · coder · 1a2b3c4d Upload retries"}) {
		t.Errorf("descriptions %q", d)
	}
	out := term.Output()
	for _, w := range []string{"@elliot in #studio (queue): claude", "▶ turn turn-1 (started)", "■ turn turn-1 completed"} {
		if !strings.Contains(out, w) {
			t.Errorf("view lacks %q:\n%s", w, out)
		}
	}
	sctx, scancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer scancel()
	if err := h.Stop(sctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-term.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("the terminal's host did not exit after Stop")
	}
	if term.Code() != 0 {
		t.Errorf("host exit %d", term.Code())
	}
}

// TestBelfryWatchLocalOnly: a local-only Belfry (a loopback origin) gives
// no watch link; Agora links only to tailnet hosts.
func TestBelfryWatchLocalOnly(t *testing.T) {
	for origin, want := range map[string]string{
		"http://localhost:7631":          "",
		"http://127.0.0.1:7631":          "",
		"":                               "",
		"https://mac.tail1.ts.net:8443/": "https://mac.tail1.ts.net:8443/#/t/abc/observer",
		"https://mac:8443":               "https://mac:8443/#/t/abc/observer",
		"javascript:alert(1)":            "",
	} {
		if got := belfry.WatchURL(origin, "abc"); got != want {
			t.Errorf("WatchURL(%q) = %q, want %q", origin, got, want)
		}
	}
}

// TestBelfryLimits (0180): a full usage or a spent create rate is
// refused before any create; 429 of every scope (and an unknown one) and
// 503 come back as runner.LiveLimitError, the create rate with its wait.
func TestBelfryLimits(t *testing.T) {
	f := belfrytest.New(t)
	m := belfryManager(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	open := func() error {
		h, err := m.Open(ctx, belfrySpec(t))
		if err == nil {
			_ = h.Stop(ctx)
		}
		return err
	}
	limit := func(err error) *runner.LiveLimitError {
		t.Helper()
		var le *runner.LiveLimitError
		if !errors.As(err, &le) {
			t.Fatalf("got %v, want a LiveLimitError", err)
		}
		return le
	}

	f.Usage = map[string]any{"active": 16, "activeLimit": 32, "agentActive": 16, "agentLimit": 16, "createsRemaining": 3, "server": map[string]any{"active": 20, "limit": 128}}
	if le := limit(open()); le.RetryAfter != 0 || !strings.Contains(le.Why, "16 of 16") {
		t.Errorf("full: %+v", le)
	}
	f.Usage = map[string]any{"active": 1, "activeLimit": 32, "agentActive": 1, "agentLimit": 16, "createsRemaining": 0, "refillSeconds": 7, "server": map[string]any{"active": 2, "limit": 128}}
	if le := limit(open()); le.RetryAfter != 7*time.Second {
		t.Errorf("rate: %+v", le)
	}
	if f.Creates() != 0 {
		t.Fatalf("%d creates sent past a full usage", f.Creates())
	}
	f.Usage = nil
	for _, scope := range []string{"device", "agent", "server", "client", "memory-pressure-v9"} {
		f.Refuse(belfrytest.Refusal{Status: 429, Body: `{"error":"terminal limit reached","limit":16,"active":16,"scope":"` + scope + `","usage":{}}`})
		le := limit(open())
		if le.RetryAfter != 0 || !strings.Contains(le.Why, "terminal limit reached") || !strings.Contains(le.Why, scope) {
			t.Errorf("429 %s: %+v", scope, le)
		}
	}
	f.Refuse(belfrytest.Refusal{Status: 429, Body: `{"error":"create rate limit","retryAfterSeconds":4,"usage":{}}`})
	if le := limit(open()); le.RetryAfter != 4*time.Second {
		t.Errorf("429 rate: %+v", le)
	}
	f.Refuse(belfrytest.Refusal{Status: 503, Body: `{"error":"server at capacity"}`})
	if le := limit(open()); le.RetryAfter != 0 || !strings.Contains(le.Why, "server at capacity") {
		t.Errorf("503: %+v", le)
	}
	// And then it creates.
	if err := open(); err != nil {
		t.Fatalf("after the refusals: %v", err)
	}
}

// TestBelfrySIGHUP (0179): a person ending the terminal (SIGHUP, then
// TERM and KILL two seconds apart) stops the host: idle, it exits at
// once; in a turn, the turn is interrupted at once and the session kept.
// The runner hears "closing" first, so it can treat the end as a stop.
func TestBelfrySIGHUP(t *testing.T) {
	for _, busy := range []bool{false, true} {
		name := "idle"
		if busy {
			name = "busy"
		}
		t.Run(name, func(t *testing.T) {
			f := belfrytest.New(t)
			// Belfry sends SIGTERM 2 s after the hangup; here 5 s, so a
			// race-enabled binary's slower exit still comes before it.
			f.Grace = 5 * time.Second
			m := belfryManager(t, f)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			h, err := m.Open(ctx, belfrySpec(t))
			if err != nil {
				t.Fatal(err)
			}
			sid := h.SessionID()
			term := f.Terminals()[0]
			if busy {
				if d, err := h.Send(ctx, "turn-1", "count from 1 to 2000"); err != nil || d != runner.LiveStarted {
					t.Fatalf("send: %v %v", d, err)
				}
				time.Sleep(300 * time.Millisecond)
			}
			start := time.Now()
			f.End(term.ID)
			var kinds []string
			var turnEnd runner.LiveEvent
			for ev := range h.Events() {
				kinds = append(kinds, ev.Kind)
				if ev.Kind == runner.LiveTurnEnd {
					turnEnd = ev
				}
			}
			select {
			case <-term.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("the host did not exit")
			}
			took := time.Since(start)
			if len(kinds) == 0 || kinds[0] != runner.LiveClosing && !(busy && slices.Contains(kinds, runner.LiveClosing)) {
				t.Errorf("events %v: want closing first", kinds)
			}
			if !slices.Contains(kinds, runner.LiveClosing) {
				t.Errorf("events %v: no closing", kinds)
			}
			if busy && turnEnd.Status != "interrupted" {
				t.Errorf("the running turn ended %q, want interrupted (%v)", turnEnd.Status, kinds)
			}
			// Before the SIGTERM: the host stopped on the hangup.
			if took > f.Grace || term.Code() != 0 {
				t.Errorf("exited with %d after %s: want 0 before the SIGTERM\n%s", term.Code(), took, term.Output())
			}
			if h.SessionID() != sid {
				t.Errorf("session %q changed from %q", h.SessionID(), sid)
			}
			if out := term.Output(); !strings.Contains(out, "its terminal was closed") {
				t.Errorf("view lacks the close:\n%s", out)
			}
		})
	}
}

// TestNoBelfryIsChild: without Belfry the host is the runner's child, as
// in 0173 (its view in <dir>/<key>.log), and has no terminal.
func TestNoBelfryIsChild(t *testing.T) {
	m := testManager(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, err := m.Open(ctx, testSpec(t, "ag1/queue:r1"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(ctx)
	if lt, ok := h.(runner.LiveTerminal); ok && (lt.TerminalID() != "" || lt.WatchURL() != "") {
		t.Errorf("a child host has terminal %q", lt.TerminalID())
	}
	if lt, ok := h.(runner.LiveTerminal); ok && lt.Describe(ctx, "x") != nil {
		t.Error("Describe on a child should do nothing")
	}
}

// TestBelfryGoneFallsBack (0196): with Belfry set but its socket gone
// (Belfry quit after the runner started), the host runs as the runner's
// child instead of failing the run, and that is logged once; when Belfry
// answers again, hosts go back to its terminals.
func TestBelfryGoneFallsBack(t *testing.T) {
	f := belfrytest.New(t)
	m := belfryManager(t, f)
	m.Belfry = belfry.New(f.Socket + ".gone")
	var logs []string
	m.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for i := range 2 {
		h, err := m.Open(ctx, testSpec(t, fmt.Sprintf("ag1/queue:r%d", i)))
		if err != nil {
			t.Fatalf("open %d without Belfry: %v", i, err)
		}
		if end := turn(t, h, "turn-1", "Say hello"); end.Status != "completed" {
			t.Fatalf("turn: %+v", end)
		}
		if lt, ok := h.(runner.LiveTerminal); ok && lt.TerminalID() != "" {
			t.Errorf("host %d is in terminal %q, want a child", i, lt.TerminalID())
		}
		if err := h.Stop(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var down []string
	for _, l := range logs {
		if strings.Contains(l, "Belfry isn't running") {
			down = append(down, l)
		}
	}
	if len(down) != 1 {
		t.Errorf("%d \"Belfry isn't running\" lines, want 1: %q", len(down), logs)
	}
	if f.Creates() != 0 {
		t.Errorf("%d creates reached Belfry", f.Creates())
	}
	// Belfry is back.
	m.Belfry = belfry.New(f.Socket)
	h, err := m.Open(ctx, belfrySpec(t))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(ctx)
	if lt, ok := h.(runner.LiveTerminal); !ok || lt.TerminalID() == "" {
		t.Error("with Belfry back, the host should run in a terminal")
	}
	if !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "Belfry is back") }) {
		t.Errorf("no \"Belfry is back\" line: %q", logs)
	}
}

// A refusal from a running Belfry is not "unreachable": only a missing or
// dead socket falls back.
func TestIsUnreachable(t *testing.T) {
	c := belfry.New(t.TempDir() + "/none.sock")
	_, err := c.Info(context.Background())
	if !belfry.IsUnreachable(err) {
		t.Errorf("missing socket: %v is not unreachable", err)
	}
	if belfry.IsUnreachable(&belfry.StatusError{Status: 409}) || belfry.IsUnreachable(errors.New("x")) || belfry.IsUnreachable(nil) {
		t.Error("a refusal or other error counted as unreachable")
	}
}

// TestBelfryMovedSocket (0196, the actual cause): the runner found Belfry
// at its old socket (Belfry/run), and Belfry.app later moved it to
// co.sstools.Belfry/run. The next host looks for Belfry again, finds it
// at the new socket and runs in its terminal; nothing fails. A runner
// that found no Belfry at startup picks it up once it is there.
func TestBelfryMovedSocket(t *testing.T) {
	f := belfrytest.New(t)
	m := belfryManager(t, f)
	m.Belfry = belfry.New(f.Socket + ".old")
	var logs []string
	m.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	finds := 0
	m.Find = func(context.Context) (*belfry.Client, string, error) {
		finds++
		return belfry.New(f.Socket), f.Origin, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, err := m.Open(ctx, belfrySpec(t))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(ctx)
	if lt, ok := h.(runner.LiveTerminal); !ok || lt.TerminalID() == "" || f.Creates() != 1 {
		t.Fatalf("not in a terminal at the new socket (creates %d)", f.Creates())
	}
	if finds != 1 || !slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "Belfry found at "+f.Socket) }) ||
		slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "isn't running") }) {
		t.Errorf("finds %d, logs %q", finds, logs)
	}

	// No Belfry at startup: found on a later open.
	m2 := belfryManager(t, f)
	m2.Belfry = nil
	m2.Find = func(context.Context) (*belfry.Client, string, error) { return belfry.New(f.Socket), f.Origin, nil }
	h2, err := m2.Open(ctx, testSpec(t, "ag2/queue:r1"))
	if err != nil {
		t.Fatal(err)
	}
	defer h2.Stop(ctx)
	if lt, ok := h2.(runner.LiveTerminal); !ok || lt.TerminalID() == "" {
		t.Error("a Belfry that appeared after startup was not used")
	}
}

// A host's environment has no key of the runner's (0261), started directly or
// in Belfry.
func TestHostEnvHasNoKeys(t *testing.T) {
	secrets := []string{"AGORA_KEY", "OPENROUTER_API_KEY", "GITHUB_TOKEN", "AWS_SECRET_ACCESS_KEY"}
	for _, k := range secrets {
		t.Setenv(k, "made-up")
	}
	m := &Manager{Env: []string{"FOR_TEST=1"}}
	env := m.createRequest(belfrySpec(t), "/x/kolo", nil, "/x/s").Environment
	for _, kv := range m.hostEnv(belfrySpec(t)) {
		k, v, _ := strings.Cut(kv, "=")
		if env[k] != v {
			t.Errorf("%s differs in Belfry", k)
		}
	}
	for _, k := range secrets {
		if _, ok := env[k]; ok {
			t.Errorf("the host gets %s", k)
		}
	}
	if env["PATH"] == "" || env["HOME"] == "" || env["FOR_TEST"] != "1" {
		t.Errorf("missing: %v", env)
	}
}
