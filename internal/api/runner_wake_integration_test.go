package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A waiting claim is woken by a queued run, well before its safety
// re-check (0118).
func TestRunnerClaimIsWokenByQueuedRun(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	_, sec := e.Key(brennan, api.KeyRequest{Label: "mini", Scopes: []string{"rooms:read", "agents:run"}})
	runner := e.Bearer(sec)
	runnerHeartbeat(t, runner, "claude")

	type result struct {
		status int
		took   time.Duration
	}
	done := make(chan result, 1)
	go func() {
		start := time.Now()
		r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 20})
		done <- result{r.Status, time.Since(start)}
	}()
	// Let the claim look once and start waiting.
	time.Sleep(500 * time.Millisecond)
	b.Post(rm.Slug, "@elliot are you there?")
	select {
	case got := <-done:
		if got.status != http.StatusOK {
			t.Fatalf("claim answered %d", got.status)
		}
		if got.took >= api.ClaimRecheck {
			t.Fatalf("claim took %v: found by the re-check, not woken", got.took)
		}
	case <-time.After(api.ClaimRecheck - time.Second):
		t.Fatal("the waiting claim was not woken by the queued run")
	}
}

// A claim is proof of life: it marks the runner seen (0118).
func TestRunnerClaimMarksRunnerSeen(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	keyID, sec := e.Key(brennan, api.KeyRequest{Label: "mini", Scopes: []string{"rooms:read", "agents:run"}})
	runner := e.Bearer(sec)
	runnerHeartbeat(t, runner, "claude")
	ctx := context.Background()
	if _, err := e.Pool.Exec(ctx, `UPDATE runners SET seen_at = now() - interval '10 minutes' WHERE key_id = $1`, keyID); err != nil {
		t.Fatal(err)
	}
	if c := claim(t, runner); c != nil {
		t.Fatalf("claimed %+v", c)
	}
	var age float64
	if err := e.Pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM now() - seen_at)::float8 FROM runners WHERE key_id = $1`, keyID).Scan(&age); err != nil {
		t.Fatal(err)
	}
	if age > 5 {
		t.Fatalf("seen %.0f s ago after a claim", age)
	}
}

// The heartbeat leaves out an unchanged runtimes report, standing for it
// with its hash; the server asks for it when the hash doesn't match
// (0118).
func TestRunnerHeartbeatRuntimesHash(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	keyID, sec := e.Key(brennan, api.KeyRequest{Label: "mini", Scopes: []string{"rooms:read", "agents:run"}})
	runner := e.Bearer(sec)
	ctx := context.Background()
	beat := func(body map[string]any) (need any) {
		t.Helper()
		body["name"], body["hostname"], body["version"] = "mini", "mini.lan", "kolo test"
		var out map[string]any
		runner.Do("POST", "/api/v1/runner/heartbeat", body).Expect(t, http.StatusOK).JSON(t, &out)
		return out["need_runtimes"]
	}
	stored := func() (rts, hash string) {
		t.Helper()
		if err := e.Pool.QueryRow(ctx, `SELECT runtimes::text, runtimes_hash FROM runners WHERE key_id = $1`, keyID).Scan(&rts, &hash); err != nil {
			t.Fatal(err)
		}
		return
	}
	full := map[string]any{"claude": map[string]any{"version": "2.1", "models": []string{"opus"}}}

	// A hash-only heartbeat before any report: the server asks for it.
	if need := beat(map[string]any{"runtimes_hash": "aaa"}); need != true {
		t.Fatalf("first hash-only: need_runtimes %v", need)
	}
	// The full report with its hash is stored.
	if need := beat(map[string]any{"runtimes": full, "runtimes_hash": "aaa"}); need != false {
		t.Fatalf("full: need_runtimes %v", need)
	}
	rts, hash := stored()
	if hash != "aaa" || rts == "{}" {
		t.Fatalf("stored %s %q", rts, hash)
	}
	// Unchanged: the hash alone keeps the stored report.
	if need := beat(map[string]any{"runtimes_hash": "aaa"}); need != false {
		t.Fatalf("unchanged: need_runtimes %v", need)
	}
	if r2, h2 := stored(); r2 != rts || h2 != "aaa" {
		t.Fatalf("kept %s %q", r2, h2)
	}
	// A different hash without the report: asked for, and the stored one
	// stays until it comes.
	if need := beat(map[string]any{"runtimes_hash": "bbb"}); need != true {
		t.Fatalf("changed: need_runtimes %v", need)
	}
	if r2, h2 := stored(); r2 != rts || h2 != "aaa" {
		t.Fatalf("after mismatch %s %q", r2, h2)
	}
	// An older kolo sends no hash and gets no need_runtimes.
	if need := beat(map[string]any{"runtimes": full}); need != nil {
		t.Fatalf("old kolo: need_runtimes %v", need)
	}
}
