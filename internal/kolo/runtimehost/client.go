package runtimehost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

// client is the runner's end of one host's socket: a runner.LiveHost.
type client struct {
	conn   net.Conn
	events chan runner.LiveEvent
	pid    int
	stop   func()    // after the host has gone (reap, remove the socket)
	term   *terminal // its Belfry terminal (0179), nil for a child

	wmu     sync.Mutex
	mu      sync.Mutex
	next    int64
	pending map[int64]chan Message
	sid     string
	steers  bool
	closed  bool
	exited  bool
	gone    chan struct{}
}

// dial connects to a host's socket and checks its uid and version.
func dial(ctx context.Context, path string) (*client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		conn.Close()
		return nil, errors.New("runtime host: not a Unix socket")
	}
	if uid, err := peerUID(uc); err != nil || uid != os.Getuid() {
		conn.Close()
		return nil, fmt.Errorf("runtime host: the socket's process runs as uid %d, not this user (%v)", uid, err)
	}
	c := &client{conn: conn, events: make(chan runner.LiveEvent, 4096), pending: map[int64]chan Message{}, gone: make(chan struct{})}
	go c.read()
	res, err := c.call(ctx, Request{Op: OpHello, Version: Version})
	if err != nil {
		conn.Close()
		return nil, err
	}
	c.pid = res.Pid
	return c, nil
}

func (c *client) read() {
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var m Message
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch m.Op {
		case OpEvent:
			if m.Event == nil {
				continue
			}
			c.mu.Lock()
			if m.Event.SessionID != "" {
				c.sid = m.Event.SessionID
			}
			if m.Event.Kind == runner.LiveExited {
				c.exited = true
			}
			c.mu.Unlock()
			c.events <- *m.Event
		case OpResult:
			c.mu.Lock()
			ch := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		}
	}
	// The host is gone: fail the calls waiting, end the event stream.
	c.mu.Lock()
	c.closed = true
	for id, ch := range c.pending {
		ch <- Message{Op: OpResult, ID: id, Error: "the runtime host is gone"}
		delete(c.pending, id)
	}
	exited := c.exited
	c.mu.Unlock()
	if !exited {
		c.events <- runner.LiveEvent{Kind: runner.LiveExited, ExitCode: -1, Err: "the runtime host went away"}
	}
	close(c.events)
	// gone closes once the host is cleaned up (its socket removed), so
	// Stop returns with nothing left behind.
	if c.stop != nil {
		c.stop()
	}
	close(c.gone)
}

func (c *client) call(ctx context.Context, req Request) (Message, error) {
	ch := make(chan Message, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return Message{}, errors.New("the runtime host is gone")
	}
	c.next++
	req.ID = c.next
	c.pending[req.ID] = ch
	c.mu.Unlock()
	b, err := encodeLine(req)
	if err != nil {
		return Message{}, err
	}
	c.wmu.Lock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err = c.conn.Write(b)
	c.wmu.Unlock()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, req.ID)
		c.mu.Unlock()
		return Message{}, err
	}
	select {
	case m := <-ch:
		if m.Error != "" {
			return m, errors.New(m.Error)
		}
		return m, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, req.ID)
		c.mu.Unlock()
		return Message{}, ctx.Err()
	}
}

func (c *client) start(ctx context.Context, spec runner.LiveSpec, adapter string) error {
	res, err := c.call(ctx, Request{Op: OpStart, Spec: &spec, Adapter: adapter})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.sid, c.steers = res.SessionID, res.Steers
	c.mu.Unlock()
	return nil
}

func (c *client) Send(ctx context.Context, turnID, text string) (runner.LiveDelivery, error) {
	res, err := c.call(ctx, Request{Op: OpSend, Turn: &Turn{ID: turnID, Text: text}})
	if err != nil {
		return "", err
	}
	return runner.LiveDelivery(res.Delivery), nil
}

func (c *client) Events() <-chan runner.LiveEvent { return c.events }

func (c *client) Interrupt(ctx context.Context) error {
	_, err := c.call(ctx, Request{Op: OpInterrupt})
	return err
}

func (c *client) Narrow(ctx context.Context) error {
	_, err := c.call(ctx, Request{Op: OpNarrow})
	return err
}

// Stop asks the host to stop its runtime at the turn boundary, waiting up
// to ctx, then closes the connection (the host exits once the runtime
// has).
func (c *client) Stop(ctx context.Context) error {
	grace := time.Minute
	if dl, ok := ctx.Deadline(); ok {
		grace = max(time.Until(dl), time.Second)
	}
	_, err := c.call(ctx, Request{Op: OpStop, GraceMS: int(grace.Milliseconds())})
	select {
	case <-c.gone:
	case <-time.After(5 * time.Second):
		c.conn.Close()
		<-c.gone
	}
	if err != nil && err.Error() == "the runtime host is gone" {
		return nil
	}
	return err
}

func (c *client) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sid
}

func (c *client) Steers() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.steers
}

func (c *client) Pid() int { return c.pid }
