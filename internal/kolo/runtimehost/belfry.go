package runtimehost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

// Hosts in Belfry terminals (0179). The runner creates each host on
// Belfry's local tier: argv `kolo runtime-host --socket PATH`, purpose
// agent, creatorOnly, client kolo, with tags, labels, a display name and a
// description from Agora's names. The host's stdout, its readable and
// redacted view, is the terminal's output. Control stays on kolo's own
// socket, so the protocol and the runner's side are as for a child.

// terminal is one host's Belfry terminal.
type terminal struct {
	c      *belfry.Client
	id     string
	secret string // the control secret: kolo's terminals are creatorOnly
	watch  string

	mu   sync.Mutex
	desc string
}

// Labels and tags a host's terminal carries.
const (
	LabelAgent   = "agora.agent"
	LabelRoom    = "agora.room"
	LabelProc    = "agora.proc"
	LabelRuntime = "runtime"
	TagAgora     = "agora"
)

// createRequest is the local create for spec's host on socket sock.
func (m *Manager) createRequest(spec runner.LiveSpec, exe string, args []string, sock string) belfry.CreateRequest {
	argv := append(append([]string{exe}, args...), "--socket", sock)
	env := map[string]string{}
	for _, kv := range append(os.Environ(), m.Env...) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		// Another Belfry terminal's id and secrets never pass on.
		if k == "BELFRY_TERMINAL_ID" || strings.HasPrefix(k, "BELFRY_") && strings.HasSuffix(k, "_SECRET") {
			continue
		}
		env[k] = v
	}
	labels := map[string]string{}
	set := func(k, v string) {
		if v = belfry.LabelValue(v); v != "" {
			labels[k] = v
		}
	}
	set(LabelAgent, spec.Agent)
	set(LabelRoom, spec.Room)
	set(LabelProc, spec.Proc)
	set(LabelRuntime, spec.Runtime)
	tags := []string{TagAgora}
	if t := belfry.Tag("agent." + spec.Runtime); t != "" && t != "agent." {
		tags = append(tags, t)
	}
	display := strings.TrimSpace(spec.Runtime + " @" + strings.TrimPrefix(spec.Agent, "@"))
	if spec.Agent == "" {
		display = spec.Runtime
	}
	desc := belfry.Description(spec.Description)
	if desc == "" {
		desc = belfry.Description("Agora · " + spec.Name)
	}
	return belfry.CreateRequest{
		Arguments: argv, Environment: env, WorkingDirectory: m.Dir,
		DisplayName: belfry.Cut(display, 64), Columns: 120, Rows: 32,
		Labels: labels, Kind: "terminal", ControllerPolicy: "creatorOnly",
		// No Belfry secret enters the host or the agent.
		ExportSecrets: []string{},
		Purpose:       "agent", Tags: tags, Description: desc,
	}
}

// openTerminal creates the host's terminal and waits for its socket. A
// refusal for a limit comes back as *runner.LiveLimitError (0180).
func (m *Manager) openTerminal(ctx context.Context, spec runner.LiveSpec, sock string, c *belfry.Client, origin string) (*terminal, error) {
	// Pre-check: Belfry's usage for kolo. A create that would be refused
	// is not sent (it would only spend the create rate).
	uctx, ucancel := context.WithTimeout(ctx, 10*time.Second)
	u, err := c.Usage(uctx)
	ucancel()
	if err == nil {
		if why := u.Full(); why != "" {
			return nil, &runner.LiveLimitError{Why: "Belfry: " + why}
		}
		if u.CreatesRemaining == 0 {
			return nil, &runner.LiveLimitError{Why: "Belfry's create rate is spent", RetryAfter: max(time.Duration(u.RefillSeconds)*time.Second, time.Second)}
		}
	} else if ctx.Err() != nil {
		return nil, ctx.Err()
	} else if belfry.IsUnreachable(err) {
		return nil, fmt.Errorf("reaching Belfry at %s: %w", c.Socket, err)
	} else {
		m.logf("runtime host: reading Belfry's usage: %v", err)
	}
	exe := m.Exe
	if exe == "" {
		if exe, err = os.Executable(); err != nil {
			return nil, err
		}
	}
	args := m.Args
	if args == nil {
		args = []string{"runtime-host"}
	}
	cctx, ccancel := context.WithTimeout(ctx, 30*time.Second)
	created, err := c.Create(cctx, m.createRequest(spec, exe, args, sock))
	ccancel()
	if err != nil {
		var le *belfry.LimitError
		if errors.As(err, &le) {
			return nil, &runner.LiveLimitError{Why: le.Error(), RetryAfter: le.RetryAfter}
		}
		return nil, fmt.Errorf("creating a Belfry terminal for kolo runtime-host: %w", err)
	}
	t := &terminal{c: c, id: created.ID, secret: created.Secrets.Control, watch: belfry.WatchURL(origin, created.ID), desc: created.Description}
	m.logf("runtime host %s: Belfry terminal %s", hashName(spec.Key), t.id)
	// Wait for the host's socket; a host that exits first failed to start.
	deadline := time.Now().Add(15 * time.Second)
	next := time.Now()
	for {
		if _, err := os.Stat(sock); err == nil {
			return t, nil
		}
		if time.Now().After(next) {
			next = time.Now().Add(250 * time.Millisecond)
			if _, running, err := c.Terminal(ctx, t.id); err == nil && !running {
				return nil, fmt.Errorf("kolo runtime-host exited at start (its output: belfry output %s)", t.id)
			}
		}
		select {
		case <-ctx.Done():
			t.close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.close()
			return nil, fmt.Errorf("kolo runtime-host did not open its socket (Belfry terminal %s)", t.id)
		}
	}
}

// wait waits for the terminal's host to exit after its socket closed,
// and ends the terminal if it hasn't within 10 seconds.
func (t *terminal) wait() {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, running, err := t.c.Terminal(ctx, t.id)
		cancel()
		if err != nil && !belfry.IsNotFound(err) {
			break
		}
		if !running {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.close()
}

// close ends the terminal (Belfry: SIGHUP, then TERM and KILL).
func (t *terminal) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = t.c.Close(ctx, t.id)
}

// describe sets the terminal's description, when it changed.
func (t *terminal) describe(ctx context.Context, text string) error {
	text = belfry.Description(text)
	if text == "" {
		return nil
	}
	t.mu.Lock()
	same := text == t.desc
	t.mu.Unlock()
	if same {
		return nil
	}
	if err := t.c.SetDescription(ctx, t.id, t.secret, text); err != nil {
		return err
	}
	t.mu.Lock()
	t.desc = text
	t.mu.Unlock()
	return nil
}

// The client's runner.LiveTerminal side, when its host is in a terminal.

func (c *client) TerminalID() string {
	if c.term == nil {
		return ""
	}
	return c.term.id
}

func (c *client) WatchURL() string {
	if c.term == nil {
		return ""
	}
	return c.term.watch
}

func (c *client) Describe(ctx context.Context, text string) error {
	if c.term == nil {
		return nil
	}
	return c.term.describe(ctx, text)
}
