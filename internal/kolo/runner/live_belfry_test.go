package runner_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/belfry"
	"github.com/Kolonnade/Agora/internal/kolo/belfry/belfrytest"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runner/runtime"
	"github.com/Kolonnade/Agora/internal/kolo/runtimehost"
)

// The live runtime path with hosts in (fake) Belfry terminals (0179,
// 0180): the runner creates each host's terminal on the local tier,
// follows claims in its description, sends its watch link, frees a
// terminal on a refusal, queues when all are busy, and treats a person
// closing the terminal as a stop.

type beats struct {
	mu     sync.Mutex
	runner []map[string]any
	runs   []map[string]any
	stop   []any // stop_warm to answer once
}

func (b *beats) runBeats() []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]map[string]any(nil), b.runs...)
}

func (b *beats) lastRunner() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.runner) == 0 {
		return nil
	}
	return b.runner[len(b.runner)-1]
}

func newBelfrySetup(t *testing.T, origin string, tune func(r *runner.Runner)) (*liveSetup, *belfrytest.Fake, *beats) {
	t.Helper()
	f := belfrytest.New(t)
	f.Origin = origin
	f.Grace = 2 * time.Second
	s := newLiveSetup(t, runtime.Fake, func(r *runner.Runner) {
		m := r.Live.(*runtimehost.Manager)
		m.Belfry, m.WatchOrigin = belfry.New(f.Socket), origin
		if tune != nil {
			tune(r)
		}
	})
	b := &beats{}
	s.a.Extra(func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		switch {
		case r.URL.Path == "/api/v1/runner/heartbeat":
			b.mu.Lock()
			b.runner = append(b.runner, body)
			stop := b.stop
			b.stop = nil
			b.mu.Unlock()
			if stop != nil {
				writeJSONTest(w, map[string]any{"agents": []any{map[string]any{"id": "ag1", "handle": "elliot"}}, "lease_seconds": 120, "stop_warm": stop})
				return true
			}
		case strings.HasSuffix(r.URL.Path, "/heartbeat") && strings.HasPrefix(r.URL.Path, "/api/v1/runner/runs/"):
			b.mu.Lock()
			b.runs = append(b.runs, body)
			b.mu.Unlock()
		}
		return false
	})
	return s, f, b
}

func writeJSONTest(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestLiveBelfryTerminal (0179): the coder's process runs in a Belfry
// terminal with Agora's description; a claim of the next task updates
// it; the run's heartbeat carries the watch link; the runner's heartbeat
// reports the warm terminal (0180).
func TestLiveBelfryTerminal(t *testing.T) {
	origin := "https://mac.tail1234.ts.net:8443"
	s, f, b := newBelfrySetup(t, origin, nil)
	s.a.SetTask(taskB, "status", "open")
	fin := s.runOne(t, coderRun("run-b1", "assignment", taskA, `kolo-fake: call claim_task {"task_id":"`+taskB+`"}`+"\nkolo-fake: pid"))
	if fin["status"] != "done" {
		t.Fatalf("run: %v\n%s", fin, s.log())
	}
	terms := f.Terminals()
	if len(terms) != 1 {
		t.Fatalf("%d terminals, want 1", len(terms))
	}
	term := terms[0]
	if d := term.Request["description"]; d != "Agora · @elliot in #studio · coder" {
		t.Errorf("create description %q", d)
	}
	waitFor(t, "the description of the claimed task", func() bool {
		for _, d := range term.Descriptions() {
			if d == "Agora · @elliot in #studio · coder · "+taskB[:8]+" #0002 Add beta.txt" {
				return true
			}
		}
		return false
	})
	if d := term.Descriptions(); len(d) == 0 || d[0] != "Agora · @elliot in #studio · coder · "+taskA[:8]+" Task "+taskA[:4] {
		t.Errorf("the turn's own task first: %q", d)
	}
	watch := origin + "/#/t/" + term.ID + "/observer"
	sent := false
	for _, hb := range b.runBeats() {
		if hb["watch_url"] == watch {
			sent = true
		}
	}
	if !sent {
		t.Errorf("no run heartbeat with watch_url %s: %v", watch, b.runBeats())
	}
	var warm []any
	// A heartbeat sent during the turn reports it busy: wait for the one
	// after its end.
	waitFor(t, "an idle warm report", func() bool {
		hb := b.lastRunner()
		warm, _ = hb["warm"].([]any)
		if len(warm) != 1 {
			return false
		}
		w, _ := warm[0].(map[string]any)
		return w["busy"] == false
	})
	w := warm[0].(map[string]any)
	if w["agent_id"] != "ag1" || w["room_id"] != "r1" || w["scope"] != "queue" || w["terminal"] != term.ID || w["watch_url"] != watch || w["busy"] != false {
		t.Errorf("warm %v", w)
	}
	if !strings.Contains(term.Output(), "■ turn run-b1") {
		t.Errorf("the terminal's output lacks the turn:\n%s", term.Output())
	}
	// The owner stops it on the agent's page.
	b.mu.Lock()
	b.stop = []any{map[string]any{"agent_id": "ag1", "room_id": "r1"}}
	b.mu.Unlock()
	waitFor(t, "the owner's stop", func() bool { return runner.LiveWarm(s.r) == 0 && !term.Running() })
}

// TestLiveBelfryStopAndRetry (0180): a create refused for a limit stops
// kolo's least recently used idle process and tries once more.
func TestLiveBelfryStopAndRetry(t *testing.T) {
	s, f, _ := newBelfrySetup(t, "", nil)
	if fin := s.runOne(t, coderRun("run-r1", "assignment", taskA, "kolo-fake: pid")); fin["status"] != "done" {
		t.Fatal(fin)
	}
	f.Refuse(belfrytest.Refusal{Status: 429, Body: `{"error":"terminal limit reached","limit":1,"active":1,"scope":"agent","usage":{}}`})
	b := coderRun("run-r2", "assignment", taskB, "kolo-fake: pid")
	rv, other := "elliot", "james"
	b.Task.Assignee, b.Task.Reviewer, b.Task.Status = &other, &rv, "needs_review"
	if fin := s.runOne(t, b); fin["status"] != "done" {
		t.Fatalf("%v\n%s", fin, s.log())
	}
	terms := f.Terminals()
	if len(terms) == 2 {
		waitFor(t, "the first terminal to end", func() bool { return !terms[0].Running() })
	}
	if f.Creates() != 3 || len(terms) != 2 || terms[0].Running() || !terms[1].Running() {
		t.Errorf("creates %d, terminals %d: want the first stopped and the retry created", f.Creates(), len(terms))
	}
	if !strings.Contains(s.log(), "stopped the least recently used idle live process") {
		t.Errorf("log lacks the stop and retry")
	}
}

// TestLiveBelfryQueued (0180): with every kolo process working, a refused
// run waits (its steps say so) until one is idle, frees it and starts.
func TestLiveBelfryQueued(t *testing.T) {
	s, f, _ := newBelfrySetup(t, "", nil)
	s.a.Queue(coderRun("run-q1", "assignment", taskA, "count from 1 to 160"))
	waitFor(t, "the first terminal", func() bool { return len(f.Terminals()) == 1 })
	time.Sleep(200 * time.Millisecond)
	f.Refuse(
		belfrytest.Refusal{Status: 429, Body: `{"error":"terminal limit reached","limit":1,"active":1,"scope":"device","usage":{}}`},
		belfrytest.Refusal{Status: 503, Body: `{"error":"server at capacity"}`})
	// Another room: an agent runs one run at a time per room.
	b := coderRun("run-q2", "assignment", taskB, "kolo-fake: pid")
	b.Room = runner.Room{ID: "r2", Slug: "lab", Name: "Lab"}
	s.a.Queue(b)
	for i := range 2 {
		if fin := s.finish(t); fin["status"] != "done" {
			t.Errorf("finish %d: %v\n%s", i, fin, s.log())
		}
	}
	log := s.log()
	q, freed := strings.Index(log, "run run-q2: queued: "), strings.Index(log, "run run-q2: belfry: server at capacity; stopped the least recently used idle")
	if q < 0 || freed < q {
		t.Errorf("want the run queued while run-q1 works, then run-q1's idle process freed:\n%s", log)
	}
	if f.Creates() != 4 {
		t.Errorf("%d creates, want 4 (1, refused, refused after the wait, then created)", f.Creates())
	}
}

// TestLiveBelfryClosed (0179): a person closing the terminal during a
// turn stops it: the run ends cancelled, not failed, and the next run
// resumes the session in a new terminal.
func TestLiveBelfryClosed(t *testing.T) {
	s, f, b := newBelfrySetup(t, "https://mac.tail1.ts.net", nil)
	if fin := s.runOne(t, coderRun("run-x0", "assignment", taskA, "Remember the word quince.")); fin["status"] != "done" {
		t.Fatal(fin)
	}
	s.a.Queue(coderRun("run-x1", "status", taskA, "count from 1 to 2000"))
	waitFor(t, "the slow turn", func() bool { return strings.Contains(f.Terminals()[0].Output(), "▶ turn run-x1") })
	f.End(f.Terminals()[0].ID)
	fin := s.finish(t)
	if fin["status"] != "cancelled" {
		t.Fatalf("closed terminal: %v\n%s", fin, s.log())
	}
	if !strings.Contains(s.log(), "its terminal was closed") {
		t.Errorf("log lacks the close")
	}
	cleared := false
	for _, hb := range b.runBeats() {
		if v, ok := hb["watch_url"]; ok && v == "" {
			cleared = true
		}
	}
	if !cleared {
		t.Errorf("the watch link was not cleared when the terminal went: %v", b.runBeats())
	}
	fin = s.runOne(t, coderRun("run-x2", "status", taskA, "What word did I ask you to remember?"))
	body, _, _ := s.lastReply(t)
	if fin["status"] != "done" || !strings.Contains(body, "quince") || len(f.Terminals()) != 2 {
		t.Errorf("after the close the session should resume in a new terminal: %v %q (%d terminals)", fin["status"], body, len(f.Terminals()))
	}
}
