package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"
)

// Cursor is an event id; Agora sends it as a JSON number, but a string is
// accepted too.
type Cursor int64

// UnmarshalJSON accepts 12 or "12".
func (c *Cursor) UnmarshalJSON(b []byte) error {
	b = bytes.Trim(b, `"`)
	if len(b) == 0 || string(b) == "null" {
		*c = 0
		return nil
	}
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return fmt.Errorf("cursor: %w", err)
	}
	*c = Cursor(n)
	return nil
}

// Event is one frame from GET /api/v1/stream: an event from the log, or a
// "hello" or "ping" frame.
type Event struct {
	Cursor    Cursor          `json:"cursor"`
	Type      string          `json:"type"`
	Room      string          `json:"room,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	CreatedAt *time.Time      `json:"created_at,omitempty"`
	Member    string          `json:"member,omitempty"` // hello
	Key       string          `json:"key,omitempty"`    // hello
}

// InboxEvent is the data of an inbox.item event.
type InboxEvent struct {
	InboxID   int64  `json:"inbox_id"`
	KeyID     string `json:"key_id"`
	Reason    string `json:"reason"`
	MessageID string `json:"message_id"`
	TaskID    string `json:"task_id"`
}

// ErrStop can be returned by a handler to end Run without an error.
var ErrStop = errors.New("stop")

// Stream holds the WebSocket event stream open, reconnecting with the last
// cursor when it drops, so no event is missed or repeated.
type Stream struct {
	Client   *Client
	Firehose bool
	// Cursor is where to resume; 0 starts from now. Run keeps it current.
	Cursor int64
	// OnConnect is called after each successful connection with the hello
	// frame (and whether this is a reconnect).
	OnConnect func(hello Event, reconnect bool)
	// Logf reports connection trouble; nil is silent.
	Logf func(format string, args ...any)
	// Idle is how long to wait for any frame (the server pings every 30s)
	// before treating the connection as dead. Default 75s.
	Idle time.Duration
	// MaxBackoff caps the reconnect delay. Default 30s.
	MaxBackoff time.Duration
}

func (s *Stream) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// fatalError is a connection failure retrying cannot fix.
type fatalError struct{ err error }

func (f fatalError) Error() string { return f.err.Error() }
func (f fatalError) Unwrap() error { return f.err }

// Run delivers events (not hello or ping frames) to handle until ctx ends
// (returning ctx.Err()), handle returns an error (returned, except ErrStop,
// which returns nil), or the key is rejected.
func (s *Stream) Run(ctx context.Context, handle func(Event) error) error {
	maxB := s.MaxBackoff
	if maxB <= 0 {
		maxB = 30 * time.Second
	}
	backoff := min(time.Second, maxB)
	connected := false
	for {
		start := time.Now()
		err := s.once(ctx, handle, connected, &connected)
		if errors.Is(err, ErrStop) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var fe fatalError
		if errors.As(err, &fe) {
			return fe.err
		}
		var he handlerError
		if errors.As(err, &he) {
			return he.err
		}
		if time.Since(start) > time.Minute {
			backoff = min(time.Second, maxB)
		}
		delay := backoff + rand.N(backoff/2+1)
		s.logf("stream: %v; reconnecting in %s", err, delay.Round(100*time.Millisecond))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		backoff = min(backoff*2, maxB)
	}
}

type handlerError struct{ err error }

func (h handlerError) Error() string { return h.err.Error() }

func (s *Stream) url() string {
	return s.Client.BaseURL + "/api/v1/stream" + Query("since", nz(s.Cursor), "firehose", map[bool]string{true: "1"}[s.Firehose])
}

func (s *Stream) once(ctx context.Context, handle func(Event) error, reconnect bool, connected *bool) error {
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	h := http.Header{}
	h.Set("Authorization", "Bearer "+s.Client.Key)
	h.Set("User-Agent", UserAgent)
	c, resp, err := websocket.Dial(dctx, s.url(), &websocket.DialOptions{HTTPHeader: h, HTTPClient: s.Client.HTTP})
	if err != nil {
		if resp != nil {
			switch resp.StatusCode {
			case http.StatusUnauthorized:
				return fatalError{&Error{Status: 401}}
			case http.StatusForbidden:
				return fatalError{&Error{Status: 403, Code: "missing_scope", Scope: "rooms:read"}}
			}
		}
		return err
	}
	defer c.CloseNow()
	c.SetReadLimit(32 << 20)
	idle := s.Idle
	if idle <= 0 {
		idle = 75 * time.Second
	}
	first := true
	for {
		rctx, rcancel := context.WithTimeout(ctx, idle)
		_, b, err := c.Read(rctx)
		rcancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			switch websocket.CloseStatus(err) {
			case websocket.StatusPolicyViolation:
				return fatalError{&Error{Status: 401, Message: "credentials no longer valid"}}
			}
			return err
		}
		var ev Event
		if err := json.Unmarshal(b, &ev); err != nil {
			s.logf("stream: ignoring a frame that is not JSON")
			continue
		}
		switch ev.Type {
		case "hello":
			if ev.Cursor > 0 && (s.Cursor == 0 || first) {
				s.Cursor = max(s.Cursor, int64(ev.Cursor))
			}
			if first {
				first = false
				*connected = true
				if s.OnConnect != nil {
					s.OnConnect(ev, reconnect)
				}
			}
			continue
		case "ping":
			if int64(ev.Cursor) > s.Cursor {
				s.Cursor = int64(ev.Cursor)
			}
			continue
		}
		if err := handle(ev); err != nil {
			if errors.Is(err, ErrStop) {
				if int64(ev.Cursor) > s.Cursor {
					s.Cursor = int64(ev.Cursor)
				}
				_ = c.Close(websocket.StatusNormalClosure, "")
				return ErrStop
			}
			return handlerError{err}
		}
		if int64(ev.Cursor) > s.Cursor {
			s.Cursor = int64(ev.Cursor)
		}
	}
}
