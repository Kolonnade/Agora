package stream_test

// Presence over the stream (issue 0027): a page reports visible/hidden and a
// heartbeat; a person is active while any socket is live and visible.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func (c *conn) presence(visible bool) {
	c.t.Helper()
	msg := `{"type":"presence","visible":false}`
	if visible {
		msg = `{"type":"presence","visible":true}`
	}
	if err := c.c.Write(context.Background(), websocket.MessageText, []byte(msg)); err != nil {
		c.t.Fatal(err)
	}
}

func active(t *testing.T, e *tu.Env, m store.Member) bool {
	t.Helper()
	ok, err := e.Store.IsActive(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestPresence(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	// The server reads the clock from its own goroutines.
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	e.Store.Clock = func() time.Time { return time.Unix(0, now.Load()) }
	alex := e.Member("alex")

	// Connected but silent: not active (a page reports on hello).
	tab1, _ := dial(t, e, e.As(alex), "")
	if active(t, e, alex) {
		t.Fatal("active before any report")
	}
	tab1.presence(true)
	tu.Eventually(t, 3*time.Second, "visible tab makes alex active", func() bool { return active(t, e, alex) })
	tab1.presence(false)
	tu.Eventually(t, 3*time.Second, "hidden tab makes alex away", func() bool { return !active(t, e, alex) })

	// Several tabs (or devices): active if any one is visible.
	tab2, _ := dial(t, e, e.As(alex), "")
	tab2.presence(true)
	tu.Eventually(t, 3*time.Second, "second tab visible", func() bool { return active(t, e, alex) })
	tab1.presence(false)
	time.Sleep(100 * time.Millisecond)
	if !active(t, e, alex) {
		t.Fatal("one hidden tab made alex away while another is visible")
	}

	// A missed heartbeat window counts as gone, even with the socket open
	// (its process may have died without cleaning up).
	now.Add(int64(store.PresenceTTL + time.Second))
	if active(t, e, alex) {
		t.Fatal("still active after the heartbeat window passed")
	}
	tab2.presence(true) // the next heartbeat
	tu.Eventually(t, 3*time.Second, "heartbeat restores active", func() bool { return active(t, e, alex) })

	// Closing the visible tab removes it at once.
	tab2.c.Close(websocket.StatusNormalClosure, "")
	tu.Eventually(t, 3*time.Second, "closing the visible tab makes alex away", func() bool { return !active(t, e, alex) })
	var rows int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM presence WHERE member_id = $1`, alex.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("presence rows after one close: %d %v", rows, err)
	}
}

func TestPresenceIgnoresKeys(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	_, sec := e.Key(alex, api.KeyRequest{Label: "cli", Preset: "agent"})
	c, _ := dial(t, e, e.Bearer(sec), "")
	c.presence(true)
	time.Sleep(200 * time.Millisecond)
	if active(t, e, alex) {
		t.Fatal("an API key's socket made its person active")
	}
}
