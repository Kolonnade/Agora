package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
)

// The heartbeat reports the runner's --concurrency and its workers, this one
// active with its runs in progress and an old one draining, so Agora's
// activity page can show both (0038).
func TestHeartbeatReportsConcurrencyAndWorkers(t *testing.T) {
	s := newSetup(t, cli.Claude, `sleep 1; echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	s.r.Concurrency = 4
	s.r.Pid = 4812
	drained := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	s.r.OtherWorkers = func() []HeartbeatWorker {
		return []HeartbeatWorker{{Pid: 4410, Version: "v0.9.0", State: WorkerDraining, Concurrency: 3, DrainStarted: &drained, Runs: []string{"old-run"}}}
	}
	run := sampleRun()
	fin := s.runOne(t, run)
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	var during map[string]any
	for _, r := range s.f.requests() {
		if r.Path != "/api/v1/runner/heartbeat" {
			continue
		}
		if r.Body["concurrency"] != float64(4) {
			t.Fatalf("heartbeat without concurrency: %v", r.Body)
		}
		ws, _ := r.Body["workers"].([]any)
		if len(ws) != 2 {
			t.Fatalf("workers %v", r.Body["workers"])
		}
		me, _ := ws[0].(map[string]any)
		if runs, _ := me["runs"].([]any); slices.Contains(runs, any(run.ID)) {
			during = r.Body
		}
	}
	if during == nil {
		t.Fatal("no heartbeat listed the run in progress")
	}
	ws := during["workers"].([]any)
	me, old := ws[0].(map[string]any), ws[1].(map[string]any)
	if me["pid"] != float64(4812) || me["state"] != "active" || me["concurrency"] != float64(4) {
		t.Errorf("this worker %v", me)
	}
	if old["pid"] != float64(4410) || old["state"] != "draining" || old["version"] != "v0.9.0" || old["drain_started"] != drained.Format(time.RFC3339) {
		t.Errorf("old worker %v", old)
	}
	if runs, _ := old["runs"].([]any); len(runs) != 1 || runs[0] != "old-run" {
		t.Errorf("old worker's runs %v", old["runs"])
	}
}

// An Agora from before 0038 refuses the new fields: the runner reports
// without them, and is still ready (a reload waits for that).
func TestHeartbeatToAnOlderServer(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	s.f.legacy = true
	ready := make(chan struct{})
	s.r.OnReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("not ready against an older server")
	}
	time.Sleep(200 * time.Millisecond)
	var with, without int
	for _, r := range s.f.requests() {
		if r.Path != "/api/v1/runner/heartbeat" {
			continue
		}
		if _, ok := r.Body["concurrency"]; ok {
			with++
		} else {
			without++
		}
	}
	if with != 1 || without < 2 {
		t.Errorf("%d heartbeats with the new fields, %d without; want 1 refused, then only without", with, without)
	}
}

// OtherWorkers reads the parent's status file: every worker but this one.
func TestOtherWorkersFromStatusFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "1.json")
	now := time.Now().UTC().Truncate(time.Second)
	st := ParentStatus{Pid: 1, Started: now, Workers: []WorkerStatus{
		{Pid: 10, State: WorkerDraining, DrainStarted: &now, WorkerInfo: WorkerInfo{Version: "v1", Concurrency: 3}, Runs: []RunInfo{{ID: "a"}, {ID: "b"}}},
		{Pid: 11, State: WorkerActive, WorkerInfo: WorkerInfo{Version: "v2", Concurrency: 5}, Runs: []RunInfo{{ID: "c"}}},
	}}
	if err := WriteStatus(path, st); err != nil {
		t.Fatal(err)
	}
	ws := OtherWorkers(path, 11)
	if len(ws) != 1 || ws[0].Pid != 10 || ws[0].State != WorkerDraining || ws[0].Version != "v1" || ws[0].Concurrency != 3 ||
		!slices.Equal(ws[0].Runs, []string{"a", "b"}) || ws[0].DrainStarted == nil {
		t.Errorf("other workers %+v", ws)
	}
	if ws := OtherWorkers(filepath.Join(t.TempDir(), "missing.json"), 11); ws != nil {
		t.Errorf("no status file: %+v", ws)
	}
	_ = os.Remove(path)
}

// The heartbeat says which claim kinds the runner takes, so Agora knows
// whether it runs pipeline jobs (0050); an Agora from before 0050 refuses
// the kinds, and the runner reports without them but keeps its workers.
func TestHeartbeatReportsKinds(t *testing.T) {
	for _, older := range []bool{false, true} {
		s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
		s.r.Pipeline = true
		s.f.legacyKinds = older
		ctx := context.Background()
		for range 2 {
			if err := s.r.heartbeat(ctx); err != nil {
				t.Fatalf("older %v: %v", older, err)
			}
		}
		var bodies []map[string]any
		for _, r := range s.f.requests() {
			if r.Path == "/api/v1/runner/heartbeat" {
				bodies = append(bodies, r.Body)
			}
		}
		last := bodies[len(bodies)-1]
		if _, ok := last["concurrency"]; !ok {
			t.Errorf("older %v: no concurrency in %v", older, last)
		}
		kinds, ok := last["kinds"].([]any)
		switch {
		case !older && (!ok || !slices.Equal(kinds, []any{"git_status", "task_job", "task_review"})):
			t.Errorf("kinds %v", last["kinds"])
		case older && ok:
			t.Errorf("an older server got kinds: %v", last)
		case older && len(bodies) != 3:
			t.Errorf("older server: %d heartbeats, want 3 (one refused, then without kinds)", len(bodies))
		}
	}
}

// A heartbeat that says the runner was removed (0088) calls OnRemove, once.
func TestHeartbeatRemove(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	calls := 0
	s.r.OnRemove = func() { calls++ }
	ctx := context.Background()
	if err := s.r.heartbeat(ctx); err != nil || calls != 0 {
		t.Fatalf("%v, %d calls", err, calls)
	}
	s.f.mu.Lock()
	s.f.remove = true
	s.f.mu.Unlock()
	for range 3 {
		if err := s.r.heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Errorf("OnRemove called %d times", calls)
	}
}

// The runtimes report goes only when it changed; otherwise its hash stands
// for it. When the server's stored report isn't the one the hash names,
// the runner sends it at once; an Agora from before 0118 always gets the
// full report (0118).
func TestHeartbeatRuntimesHash(t *testing.T) {
	for _, older := range []bool{false, true} {
		s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
		s.f.legacyHash = older
		ctx := context.Background()
		beats := func() []map[string]any {
			var out []map[string]any
			for _, r := range s.f.requests() {
				if r.Path == "/api/v1/runner/heartbeat" {
					out = append(out, r.Body)
				}
			}
			return out
		}
		for range 3 {
			if err := s.r.heartbeat(ctx); err != nil {
				t.Fatalf("older %v: %v", older, err)
			}
		}
		bs := beats()
		var full int
		for _, b := range bs {
			if _, ok := b["runtimes"]; ok {
				full++
			}
		}
		switch {
		case older && (len(bs) != 4 || full != 4):
			t.Errorf("older server: %d heartbeats, %d full; want 4 (one refused) and all full", len(bs), full)
		case older:
			if _, ok := bs[3]["runtimes_hash"]; ok {
				t.Errorf("an older server got the hash again: %v", bs[3])
			}
		case len(bs) != 3 || full != 1:
			t.Errorf("%d heartbeats, %d full; want 3, only the first full", len(bs), full)
		default:
			// Without the report, a heartbeat is small.
			if b, _ := json.Marshal(bs[2]); len(b) >= 2048 {
				t.Errorf("an unchanged heartbeat is %d bytes: %s", len(b), b)
			}
		}
		if older {
			continue
		}
		// The server lost the report (a new database, a forgotten
		// runner): it asks, and the runner sends it in the same heartbeat.
		s.f.mu.Lock()
		s.f.storedHash = ""
		s.f.mu.Unlock()
		if err := s.r.heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
		bs = beats()
		if len(bs) != 5 {
			t.Fatalf("%d heartbeats, want 5", len(bs))
		}
		if _, ok := bs[3]["runtimes"]; ok {
			t.Errorf("the first try sent the report: %v", bs[3])
		}
		if _, ok := bs[4]["runtimes"]; !ok {
			t.Errorf("the report was not sent when asked: %v", bs[4])
		}
		if err := s.r.heartbeat(ctx); err != nil {
			t.Fatal(err)
		}
		if bs = beats(); len(bs) != 6 || bs[5]["runtimes"] != nil {
			t.Errorf("after: %d heartbeats, last %v", len(bs), bs[len(bs)-1])
		}
	}
}

// A CLI that takes long to answer --version holds up neither heartbeats nor
// claims: the runner goes on with what it knows (0270).
func TestSlowCLIDoesNotHoldUpHeartbeats(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	exe := s.r.Detector.Bins[cli.Claude]
	fast, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	s.r.Detector.TTL = time.Nanosecond // check again at every heartbeat and claim
	slow := filepath.Join(s.bin, "slow")
	checking, release := filepath.Join(s.bin, "checking"), filepath.Join(s.bin, "release")
	body := "#!/bin/sh\n[ \"$1\" = --version ] && [ -e " + slow + " ] && { : > " + checking + "; while [ ! -e " + release + " ]; do sleep 0.05; done; }\n"
	if err := os.WriteFile(exe+".new", append([]byte(body), fast...), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(exe+".new", exe); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	s.r.OnReady = func() { close(ready) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	// Before the runner stops: its check must end before the folders go.
	defer func() { _ = os.WriteFile(release, nil, 0o644) }()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("not ready")
	}
	if err := os.WriteFile(slow, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(checking); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("the version check never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	beats := func() (n int) {
		for _, r := range s.f.requests() {
			if r.Path == "/api/v1/runner/heartbeat" {
				n++
			}
		}
		return n
	}
	// Two may have been on their way when the check began.
	for from := beats(); beats() < from+4; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("%d heartbeats while the check hangs, want at least 4", beats()-from)
		}
	}
	// And a run is still claimed and done.
	s.f.mu.Lock()
	s.f.runs = append(s.f.runs, sampleRun())
	s.f.mu.Unlock()
	select {
	case fin := <-s.f.finished:
		if fin["status"] != "done" {
			t.Errorf("finish %v", fin)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no run was done while the version check hangs")
	}
}

// Agora shows a runner offline after 90 seconds without a heartbeat, so the
// tries after a failed one come sooner than usual at first (0270).
func TestHeartbeatRetry(t *testing.T) {
	r := &Runner{}
	for failed, want := range map[int]time.Duration{1: 5 * time.Second, 2: 10 * time.Second, 6: 30 * time.Second, 100: 30 * time.Second} {
		if got := r.heartbeatRetry(failed); got != want {
			t.Errorf("after %d failed: %s, want %s", failed, got, want)
		}
	}
	r.HeartbeatEvery = time.Second
	if got := r.heartbeatRetry(3); got != time.Second {
		t.Errorf("never later than usual: %s", got)
	}
}
