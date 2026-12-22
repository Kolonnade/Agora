package stream_test

// The server's LISTEN connection drops and comes back (0198): what was
// committed in between reaches every client that was connected, through one
// reconnect each, and nobody viewing a page counts as away meanwhile.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// listeners counts this database's LISTEN connections, ending them first
// when end is set.
func listeners(t *testing.T, e *tu.Env, end bool) int {
	t.Helper()
	n := `count(*)`
	if end {
		n = `count(pg_terminate_backend(pid))`
	}
	var got int
	if err := e.Pool.QueryRow(context.Background(), `SELECT `+n+` FROM pg_stat_activity
		WHERE datname = current_database() AND query LIKE 'LISTEN %'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// deafen ends the hub's LISTEN connection. The hub is back after about two
// seconds; what is posted before then is not announced to it.
func deafen(t *testing.T, e *tu.Env) {
	t.Helper()
	if n := listeners(t, e, true); n != 1 {
		t.Fatalf("ended %d LISTEN connections, want 1", n)
	}
	tu.Eventually(t, time.Second, "the LISTEN connection ends", func() bool { return listeners(t, e, false) == 0 })
}

// stillDeaf fails the test if the hub came back too early for what was just
// posted to have been missed.
func stillDeaf(t *testing.T, e *tu.Env) {
	t.Helper()
	if listeners(t, e, false) != 0 {
		t.Fatal("the hub was listening again before the test posted")
	}
}

func body(t *testing.T, ev event) string {
	t.Helper()
	var m store.Message
	if err := json.Unmarshal(ev.Data, &m); err != nil {
		t.Fatal(err)
	}
	return m.Body
}

func TestResyncPage(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	e.Hub.PresenceGrace = 3 * time.Second
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	a, b := e.As(alex), e.As(blake)
	page, _ := dial(t, e, b, "")
	page.presenceIn(rm.ID)
	tu.Eventually(t, 3*time.Second, "the page is visible", func() bool { return active(t, e, blake) })
	a.Post(rm.Slug, "before")
	evs := page.until("message.created")
	cursor := evs[len(evs)-1].Cursor

	deafen(t, e)
	a.Post(rm.Slug, "@blake missed")
	stillDeaf(t, e)

	// The page is told to reconnect, as agora.js does with its cursor.
	for {
		ev, err := page.read(10 * time.Second)
		if err == nil {
			if ev.Type == "message.created" {
				t.Fatalf("got %q; it was meant to be missed", body(t, ev))
			}
			cursor = max(cursor, ev.Cursor)
			continue
		}
		if websocket.CloseStatus(err) != websocket.StatusTryAgainLater {
			t.Fatalf("closed with %v", err)
		}
		break
	}
	// Until it is back, blake is still there.
	time.Sleep(300 * time.Millisecond)
	if !active(t, e, blake) {
		t.Fatal("blake counts as away while the page reconnects")
	}
	a.Post(rm.Slug, "@blake between")

	page, _ = dial(t, e, b, fmt.Sprintf("?since=%d", cursor))
	page.presenceIn(rm.ID)
	a.Post(rm.Slug, "after")
	var got []string
	for len(got) < 3 {
		if ev := page.next(); ev.Type == "message.created" {
			got = append(got, body(t, ev))
		}
	}
	if fmt.Sprint(got) != "[@blake missed @blake between after]" {
		t.Fatalf("after reconnecting got %q", got)
	}
	var n int
	if err := e.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM notification_items WHERE member_id = $1)
		+ (SELECT count(*) FROM feed_entries WHERE member_id = $1)`, blake.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d notifications for a room blake was viewing (%v)", n, err)
	}
	// The old connection's row goes; the new one's stays.
	tu.Eventually(t, 5*time.Second, "one presence row", func() bool {
		var rows int
		_ = e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM presence WHERE member_id = $1`, blake.ID).Scan(&rows)
		return rows == 1
	})
	if !active(t, e, blake) {
		t.Fatal("blake is away with a visible page open")
	}
}

// TestResyncKolo holds many of kolo's own streams: each reconnects once and
// gets the missed event once.
func TestResyncKolo(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "General")
	_, secret := e.AgentKey(alex, "fizz")
	a := e.As(alex)

	const streams = 20
	type tally struct {
		connects int
		bodies   []string
	}
	var mu sync.Mutex
	tallies := make([]tally, streams)
	all := func(ok func(tally) bool) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, c := range tallies {
				if !ok(c) {
					return false
				}
			}
			return true
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for i := range tallies {
		s := &client.Stream{Client: &client.Client{BaseURL: e.URL, Key: secret, HTTP: http.DefaultClient}, Firehose: true,
			OnConnect: func(client.Event, bool) { mu.Lock(); tallies[i].connects++; mu.Unlock() }}
		wg.Go(func() {
			_ = s.Run(ctx, func(ev client.Event) error {
				if ev.Type == "message.created" {
					var m store.Message
					_ = json.Unmarshal(ev.Data, &m)
					mu.Lock()
					tallies[i].bodies = append(tallies[i].bodies, m.Body)
					mu.Unlock()
				}
				return nil
			})
		})
	}
	tu.Eventually(t, 10*time.Second, "all connect", all(func(c tally) bool { return c.connects == 1 }))
	a.Post(rm.Slug, "before")
	tu.Eventually(t, 10*time.Second, "all hear the first message", all(func(c tally) bool { return len(c.bodies) == 1 }))

	deafen(t, e)
	a.Post(rm.Slug, "missed")
	stillDeaf(t, e)
	tu.Eventually(t, 15*time.Second, "all catch up", all(func(c tally) bool { return len(c.bodies) == 2 }))
	a.Post(rm.Slug, "after")
	time.Sleep(3 * time.Second) // time for a loop to show
	mu.Lock()
	defer mu.Unlock()
	for i, c := range tallies {
		if c.connects != 2 || fmt.Sprint(c.bodies) != "[before missed after]" {
			t.Errorf("stream %d: %d connections, got %q", i, c.connects, c.bodies)
		}
	}
}

// TestResyncInboxWait: a long-poll that was waiting returns the item it
// wasn't told about.
func TestResyncInboxWait(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "General")
	_, secret := e.AgentKey(alex, "fizz")
	k := e.Bearer(secret)
	type result struct {
		Items []store.InboxItem `json:"items"`
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		var r result
		k.Do("GET", "/api/v1/inbox?wait=30", nil).Expect(t, http.StatusOK).JSON(t, &r)
		done <- r
	}()
	time.Sleep(300 * time.Millisecond) // the request is waiting
	deafen(t, e)
	e.As(alex).Post(rm.Slug, "@alex/fizz look")
	stillDeaf(t, e)
	r := <-done
	if len(r.Items) != 1 || time.Since(start) > 15*time.Second {
		t.Fatalf("%d items after %s", len(r.Items), time.Since(start))
	}
}
