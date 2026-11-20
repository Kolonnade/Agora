package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

const helpWait = `usage: kolo wait [--timeout 0] [--new] [--json]

Blocks until an inbox item is waiting for this key, prints it as one line
of JSON (the same item GET /api/v1/inbox returns), and exits 0. If an
unacknowledged item is already waiting, it is printed at once (the oldest);
--new ignores those and waits for the next one to arrive.

It holds the WebSocket stream and reconnects with its cursor if the
connection drops, so nothing is missed. --timeout is seconds or a duration
(90s, 5m); 0, the default, waits forever. On timeout it exits 3.

A loop for an agent harness:

  while item=$(kolo wait --timeout 10m); do
    handle "$item" && kolo ack "$(echo "$item" | jq .id)"
  done
`

func cmdWait(a *app, args []string) error {
	f := newFlags("wait")
	timeout := f.String("timeout", "0", "seconds or a duration; 0 waits forever")
	newOnly := f.Bool("new", false, "ignore items already waiting")
	_ = f.Bool("json", true, "print JSON (always on)")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	d, err := parseTimeout(*timeout)
	if err != nil {
		return usagef("%v", err)
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	raw, err := waitItem(a.ctx, c, d, *newOnly, func(format string, args ...any) {
		fmt.Fprintf(a.stderr, "kolo: "+format+"\n", args...)
	})
	if err != nil {
		return err
	}
	compact, err := compactJSON(raw)
	if err != nil {
		return err
	}
	_, err = a.stdout.Write(append(compact, '\n'))
	return err
}

func compactJSON(raw []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// waitItem returns the next inbox item. It connects the stream first and
// then checks for items already waiting, so an item arriving in between is
// not missed.
func waitItem(ctx context.Context, c *client.Client, timeout time.Duration, newOnly bool, logf func(string, ...any)) (json.RawMessage, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var found json.RawMessage
	var foundErr error
	st := &client.Stream{
		Client: c,
		Logf:   logf,
		OnConnect: func(_ client.Event, reconnect bool) {
			if newOnly || reconnect {
				return
			}
			items, err := c.Inbox(ctx, 0, 1, 0)
			if err != nil {
				foundErr = err
				stop()
				return
			}
			if len(items) > 0 {
				found = items[0]
				stop()
			}
		},
	}
	err := st.Run(ctx, func(ev client.Event) error {
		if ev.Type != "inbox.item" {
			return nil
		}
		var d client.InboxEvent
		if json.Unmarshal(ev.Data, &d) != nil || d.InboxID == 0 {
			return nil
		}
		raw, ok, err := c.InboxItemByID(ctx, d.InboxID)
		if err != nil {
			// Fall back to what the event says.
			found, _ = json.Marshal(map[string]any{"id": d.InboxID, "reason": d.Reason, "room_id": ev.Room,
				"message_id": d.MessageID, "task_id": d.TaskID, "cursor": ev.Cursor})
			return client.ErrStop
		}
		if !ok {
			return nil // already acknowledged elsewhere; keep waiting
		}
		found = raw
		return client.ErrStop
	})
	if found != nil {
		return found, nil
	}
	if foundErr != nil {
		return nil, foundErr
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, errTimeout
	}
	if err == nil {
		err = errors.New("stream ended")
	}
	return nil, err
}
