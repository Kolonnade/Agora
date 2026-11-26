package api_test

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// 300 idle runners waiting on claims cost the database next to nothing,
// and a queued run is still claimed within a second (0118). Opt in with
// AGORA_LOAD_TEST=1: it takes about 30 seconds.
func TestRunnerIdleClaimsLoad(t *testing.T) {
	if os.Getenv("AGORA_LOAD_TEST") == "" {
		t.Skip("set AGORA_LOAD_TEST=1")
	}
	const runners = 300
	e := tu.NewEnv(t, tu.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	owner := e.Member("brennan")
	rm := e.Room(owner, "Studio")
	b := e.As(owner)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	// Each runner its own person, as on a shared server; the first is
	// the owner's.
	type rc struct{ c *tu.Client }
	var all []rc
	_, sec := e.Key(owner, api.KeyRequest{Label: "mini", Scopes: []string{"rooms:read", "agents:run"}})
	all = append(all, rc{e.Bearer(sec)})
	for i := 1; i < runners; i++ {
		m := e.Member("p" + strconv.Itoa(i))
		_, s := e.Key(m, api.KeyRequest{Label: "r", Scopes: []string{"rooms:read", "agents:run"}})
		all = append(all, rc{e.Bearer(s)})
	}
	for _, r := range all {
		runnerHeartbeat(t, r.c, "claude")
	}
	// Postgres flushes its statistics late: let the setup's settle.
	time.Sleep(5 * time.Second)
	claimed := make(chan time.Time, 1)
	var wg sync.WaitGroup
	for i, r := range all {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				res := r.c.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 25})
				if res.Status == http.StatusOK && i == 0 {
					claimed <- time.Now()
					return
				}
			}
		}()
	}
	time.Sleep(2 * time.Second) // all waiting

	xacts := func() int64 {
		var n int64
		if err := e.Pool.QueryRow(context.Background(), `SELECT xact_commit + xact_rollback FROM pg_stat_database WHERE datname = current_database()`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := xacts()
	time.Sleep(10 * time.Second)
	idle := xacts() - before
	// Polling every second would be about 3,000 transactions; the 10 s
	// re-check is about 300, plus the test's own and late statistics.
	t.Logf("%d runners idle for 10 s: %d transactions", runners, idle)
	if idle > 1500 {
		t.Errorf("%d transactions in 10 s with %d idle runners", idle, runners)
	}

	posted := time.Now()
	b.Post(rm.Slug, "@elliot are you there?")
	select {
	case at := <-claimed:
		t.Logf("claimed %v after posting", at.Sub(posted))
		if at.Sub(posted) > time.Second {
			t.Errorf("claimed %v after posting, want under a second", at.Sub(posted))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not claimed")
	}
	cancel()
}
