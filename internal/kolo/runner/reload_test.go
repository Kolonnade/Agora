package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/detect"
)

// waitFor polls cond until it holds or 15s pass.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *fake) queue(runs ...*Run) {
	f.mu.Lock()
	f.runs = append(f.runs, runs...)
	f.mu.Unlock()
}

func (f *fake) queued() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.runs)
}

func (f *fake) claimCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.claims
}

func TestDrainFinishesRunsInProgress(t *testing.T) {
	s := newSetup(t, cli.Claude, `sleep 1
echo '{"type":"result","is_error":false,"result":"done after a drain","session_id":"sess-d"}'`)
	drain := make(chan struct{})
	s.r.Drain = drain
	// One slot, so no second claim is already waiting when the drain
	// begins (a waiting claim is allowed to finish, by design).
	s.r.Concurrency = 1
	var runs atomic.Int32
	s.r.OnRuns = func(rs []RunInfo) { runs.Store(int32(len(rs))) }
	s.f.queue(sampleRun())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(context.Background()) }()
	waitFor(t, "the run to start", func() bool { return runs.Load() == 1 })
	close(drain)
	// A run queued after the drain is left to another worker.
	time.Sleep(100 * time.Millisecond)
	run2 := sampleRun()
	run2.ID = "run-2"
	s.f.queue(run2)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after draining")
	}
	fin := <-s.f.finished
	if fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	if p := s.f.posts(); len(p) != 1 || p[0].Body["body"] != "done after a drain" {
		t.Fatalf("posts %v", p)
	}
	if s.f.queued() != 1 {
		t.Error("a draining worker claimed a new run")
	}
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	if ss, ok := st.Get("ag1", "r1", cli.Claude); !ok || ss.SessionID != "sess-d" {
		t.Errorf("conversation state not recorded: %+v", st.Sessions)
	}
}

func TestDrainDeadlineStopsRuns(t *testing.T) {
	s := newSetup(t, cli.Claude, `sleep 30`)
	drain := make(chan struct{})
	s.r.Drain = drain
	s.r.DrainTimeout = 300 * time.Millisecond
	var runs atomic.Int32
	s.r.OnRuns = func(rs []RunInfo) { runs.Store(int32(len(rs))) }
	var logs strings.Builder
	var lmu sync.Mutex
	s.r.Logf = func(format string, args ...any) {
		lmu.Lock()
		fmt.Fprintf(&logs, format+"\n", args...)
		lmu.Unlock()
		t.Logf(format, args...)
	}
	s.f.queue(sampleRun())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(context.Background()) }()
	waitFor(t, "the run to start", func() bool { return runs.Load() == 1 })
	start := time.Now()
	close(drain)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return at the drain deadline")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("drain took %s", d)
	}
	fin := <-s.f.finished
	if fin["status"] != "failed" || !strings.Contains(fmt.Sprint(fin["error"]), "drain deadline") {
		t.Errorf("finish %v", fin)
	}
	lmu.Lock()
	defer lmu.Unlock()
	if !strings.Contains(logs.String(), "stopping 1 run(s): run-1") {
		t.Errorf("deadline not logged:\n%s", logs.String())
	}
}

func TestOtherWorkersRunsCountAgainstTheCap(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	s.r.Concurrency = 2
	var other atomic.Int32
	other.Store(2)
	s.r.OtherRuns = func() int { return int(other.Load()) }
	s.f.queue(sampleRun())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(300 * time.Millisecond)
	if n := s.f.claimCount(); n != 0 {
		t.Fatalf("claimed %d times with the cap taken by the old worker", n)
	}
	other.Store(1)
	select {
	case fin := <-s.f.finished:
		if fin["status"] != "done" {
			t.Errorf("finish %v", fin)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no claim once a slot freed up")
	}
}

func TestStateTwoWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	a, _ := LoadState(path)
	b, _ := LoadState(path)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := a.Put("ag-a", fmt.Sprint("room", i), Session{Runtime: cli.Claude, SessionID: fmt.Sprint("a", i)}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := b.Put("ag-b", fmt.Sprint("room", i), Session{Runtime: cli.Claude, SessionID: fmt.Sprint("b", i)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	final, _ := LoadState(path)
	if len(final.Sessions) != 80 {
		t.Fatalf("%d sessions survived two writers, want 80", len(final.Sessions))
	}
	// Each sees the other's latest write.
	if ss, ok := a.Get("ag-b", "room7", cli.Claude); !ok || ss.SessionID != "b7" {
		t.Errorf("a reads %+v %v", ss, ok)
	}
	if err := b.Forget("ag-a", "room3"); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Get("ag-a", "room3", cli.Claude); ok {
		t.Error("a still sees a session b forgot")
	}
}

// fakeProc is a WorkerProc the test drives.
type fakeProc struct {
	pid    int
	events chan WorkerEvent
	done   chan struct{}
	err    error
	mu     sync.Mutex
	sigs   []os.Signal
	drains int
	once   sync.Once
}

var fakePids atomic.Int32

func newFakeProc() *fakeProc {
	return &fakeProc{pid: 1000 + int(fakePids.Add(1)), events: make(chan WorkerEvent, 10), done: make(chan struct{})}
}

func (p *fakeProc) Pid() int                   { return p.pid }
func (p *fakeProc) Events() <-chan WorkerEvent { return p.events }
func (p *fakeProc) Done() <-chan struct{}      { return p.done }
func (p *fakeProc) Err() error                 { return p.err }
func (p *fakeProc) Drain() error {
	p.mu.Lock()
	p.drains++
	p.mu.Unlock()
	return nil
}
func (p *fakeProc) Signal(sig os.Signal) error {
	p.mu.Lock()
	p.sigs = append(p.sigs, sig)
	p.mu.Unlock()
	if sig == syscall.SIGTERM || sig == os.Kill {
		p.exit(errors.New("signal: " + sig.String()))
	}
	return nil
}
func (p *fakeProc) exit(err error) {
	p.once.Do(func() {
		p.err = err
		close(p.events)
		close(p.done)
	})
}
func (p *fakeProc) drained() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.drains
}
func (p *fakeProc) signals() []os.Signal {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]os.Signal(nil), p.sigs...)
}

type supHarness struct {
	sup    *Supervisor
	procs  chan *fakeProc
	reload chan struct{}
	done   chan error
	cancel context.CancelFunc
	path   string
}

func newSupHarness(t *testing.T) *supHarness {
	h := &supHarness{procs: make(chan *fakeProc, 10), reload: make(chan struct{}), done: make(chan error, 1)}
	h.path = filepath.Join(t.TempDir(), "123.json")
	h.sup = &Supervisor{
		Start: func() (WorkerProc, error) {
			p := newFakeProc()
			h.procs <- p
			return p, nil
		},
		Status:     ParentStatus{Pid: 123, Exe: "/usr/local/bin/kolo"},
		StatusPath: h.path,
		Tick:       10 * time.Millisecond,
		Logf:       t.Logf,
	}
	return h
}

func (h *supHarness) run(t *testing.T) *fakeProc {
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- h.sup.Run(ctx, h.reload) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
		}
	})
	return h.next(t)
}

func (h *supHarness) next(t *testing.T) *fakeProc {
	t.Helper()
	select {
	case p := <-h.procs:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("no worker started")
	}
	return nil
}

func (h *supHarness) status(t *testing.T) ParentStatus {
	t.Helper()
	st, err := ReadStatus(h.path)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (h *supHarness) states(t *testing.T) string {
	st, err := ReadStatus(h.path)
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, w := range st.Workers {
		out = append(out, fmt.Sprintf("%d:%s:%d", w.Pid, w.State, len(w.Runs)))
	}
	return strings.Join(out, " ")
}

func (h *supHarness) running() bool {
	select {
	case err := <-h.done:
		h.done <- err
		return false
	default:
		return true
	}
}

func TestSupervisorReload(t *testing.T) {
	h := newSupHarness(t)
	w1 := h.run(t)
	w1.events <- WorkerEvent{Type: "hello", Info: &WorkerInfo{Version: "v1", Concurrency: 3, Timeout: "20m0s", DrainTimeout: "20m0s"}}
	w1.events <- WorkerEvent{Type: "ready"}
	w1.events <- WorkerEvent{Type: "runs", Runs: []RunInfo{{ID: "run-1", Agent: "elliot"}}}
	waitFor(t, "w1 active with a run", func() bool { return h.states(t) == fmt.Sprintf("%d:active:1", w1.pid) })

	h.reload <- struct{}{}
	w2 := h.next(t)
	w2.events <- WorkerEvent{Type: "hello", Info: &WorkerInfo{Version: "v2", Concurrency: 5}}
	// Until the new worker has reported to the server, the old one keeps
	// claiming.
	time.Sleep(50 * time.Millisecond)
	if w1.drained() != 0 {
		t.Fatal("old worker drained before the new one was up")
	}
	if got, want := h.states(t), fmt.Sprintf("%d:active:1 %d:starting:0", w1.pid, w2.pid); got != want {
		t.Errorf("status %s, want %s", got, want)
	}
	w2.events <- WorkerEvent{Type: "ready"}
	waitFor(t, "w1 to drain", func() bool { return w1.drained() == 1 })
	waitFor(t, "status with both workers", func() bool {
		return h.states(t) == fmt.Sprintf("%d:draining:1 %d:active:0", w1.pid, w2.pid)
	})
	st := h.status(t)
	if st.Pid != 123 || st.Workers[1].Version != "v2" || st.Workers[1].Concurrency != 5 || st.Workers[0].DrainStarted == nil {
		t.Errorf("status %+v", st)
	}
	// The new worker counts the old one's runs against its cap.
	if n := OtherRuns(h.path, w2.pid); n != 1 {
		t.Errorf("OtherRuns = %d", n)
	}
	w1.events <- WorkerEvent{Type: "runs"}
	w1.exit(nil)
	waitFor(t, "w1 gone", func() bool { return h.states(t) == fmt.Sprintf("%d:active:0", w2.pid) })
	// The parent, the one process the service manager sees, kept running
	// throughout.
	if !h.running() {
		t.Fatal("the parent exited during a reload")
	}
	if len(w1.signals()) != 0 {
		t.Errorf("the old worker was signalled: %v", w1.signals())
	}

	// Stopping the parent stops the worker as before, and removes the
	// status file.
	h.cancel()
	select {
	case err := <-h.done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if s := w2.signals(); len(s) != 1 || s[0] != syscall.SIGTERM {
		t.Errorf("w2 signals %v", s)
	}
	if _, err := os.Stat(h.path); !os.IsNotExist(err) {
		t.Errorf("status file left behind: %v", err)
	}
}

func TestSupervisorKeepsOldWorkerWhenNewOneFails(t *testing.T) {
	h := newSupHarness(t)
	h.sup.ReadyTimeout = 200 * time.Millisecond
	w1 := h.run(t)
	w1.events <- WorkerEvent{Type: "ready"}
	waitFor(t, "w1 active", func() bool { return h.states(t) == fmt.Sprintf("%d:active:0", w1.pid) })

	// A new worker that exits before it is up (bad settings).
	h.reload <- struct{}{}
	w2 := h.next(t)
	waitFor(t, "w2 starting", func() bool { return h.states(t) == fmt.Sprintf("%d:active:0 %d:starting:0", w1.pid, w2.pid) })
	w2.exit(errors.New("exit status 2"))
	waitFor(t, "w2 gone", func() bool { return h.states(t) == fmt.Sprintf("%d:active:0", w1.pid) })

	// A new worker that never reports to the server is stopped.
	h.reload <- struct{}{}
	w3 := h.next(t)
	waitFor(t, "w3 stopped", func() bool { return len(w3.signals()) == 1 })
	waitFor(t, "w3 gone", func() bool { return h.states(t) == fmt.Sprintf("%d:active:0", w1.pid) })
	if w1.drained() != 0 || len(w1.signals()) != 0 || !h.running() {
		t.Errorf("old worker disturbed: drained %d signals %v", w1.drained(), w1.signals())
	}
}

func TestSupervisorKillsWorkerPastItsDrainDeadline(t *testing.T) {
	h := newSupHarness(t)
	h.sup.KillGrace = 100 * time.Millisecond
	w1 := h.run(t)
	w1.events <- WorkerEvent{Type: "hello", Info: &WorkerInfo{DrainTimeout: "100ms"}}
	w1.events <- WorkerEvent{Type: "ready"}
	waitFor(t, "w1 active", func() bool { return h.states(t) == fmt.Sprintf("%d:active:0", w1.pid) })
	h.reload <- struct{}{}
	w2 := h.next(t)
	w2.events <- WorkerEvent{Type: "ready"}
	waitFor(t, "w1 to drain", func() bool { return w1.drained() == 1 })
	waitFor(t, "w1 to be killed", func() bool { s := w1.signals(); return len(s) == 1 && s[0] == os.Kill })
	waitFor(t, "w1 gone", func() bool { return h.states(t) == fmt.Sprintf("%d:active:0", w2.pid) })
}

func TestSupervisorExitsWithItsWorker(t *testing.T) {
	h := newSupHarness(t)
	w1 := h.run(t)
	w1.exit(errors.New("exit status 1"))
	select {
	case err := <-h.done:
		if err == nil || !strings.Contains(err.Error(), "before it was up") {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

// procWorker runs a Runner in this process as a WorkerProc.
type procWorker struct {
	*fakeProc
	drain  chan struct{}
	dOnce  sync.Once
	cancel context.CancelFunc
}

func startProcWorker(r *Runner) *procWorker {
	w := &procWorker{fakeProc: newFakeProc(), drain: make(chan struct{})}
	r.Drain = w.drain
	r.OnReady = func() { w.events <- WorkerEvent{Type: "ready"} }
	r.OnRuns = func(rs []RunInfo) { w.events <- WorkerEvent{Type: "runs", Runs: rs} }
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	w.events <- WorkerEvent{Type: "hello", Info: &WorkerInfo{Version: r.Version, Concurrency: r.Concurrency, DrainTimeout: "10s"}}
	go func() { w.exit(r.Run(ctx)) }()
	return w
}

func (w *procWorker) Drain() error {
	w.fakeProc.Drain()
	w.dOnce.Do(func() { close(w.drain) })
	return nil
}

func (w *procWorker) Signal(sig os.Signal) error {
	w.mu.Lock()
	w.sigs = append(w.sigs, sig)
	w.mu.Unlock()
	w.cancel()
	return nil
}

// TestReloadWithRunInProgress reloads a runner while its worker has a run
// in progress: the run finishes on the old worker and posts its reply, the
// new worker claims the next runs, and the agent busy on the old worker is
// not run twice.
func TestReloadWithRunInProgress(t *testing.T) {
	s := newSetup(t, cli.Claude, `sleep 1.5
echo '{"type":"result","is_error":false,"result":"old worker","session_id":"sess-old"}'`)
	s.f.onePerAgent = true
	newBin := script(t, t.TempDir(), cli.Claude, `if [ "$1" = --version ]; then echo 2.0.0; exit 0; fi
echo '{"type":"result","is_error":false,"result":"new worker","session_id":"sess-new"}'`)
	path := filepath.Join(t.TempDir(), "1.json")
	var started []*procWorker
	var smu sync.Mutex
	newRunner := func(bin string, version string) *Runner {
		o := s.r
		return &Runner{Client: o.Client, Name: o.Name, Hostname: o.Hostname, Dir: o.Dir, Version: version,
			Detector: &detect.Detector{Bins: map[string]string{cli.Claude: bin}, Only: []string{cli.Claude}, Home: s.home},
			Environ:  o.Environ, Timeout: o.Timeout, HeartbeatEvery: o.HeartbeatEvery, ClaimWait: o.ClaimWait, Logf: o.Logf}
	}
	n := 0
	sup := &Supervisor{
		Start: func() (WorkerProc, error) {
			n++
			bin, v := s.r.Detector.Bins[cli.Claude], "v1"
			if n > 1 {
				bin, v = newBin, "v2"
			}
			r := newRunner(bin, v)
			r.OtherRuns = func() int { return 0 }
			w := startProcWorker(r)
			pid := w.pid
			r.OtherRuns = func() int { return OtherRuns(path, pid) }
			smu.Lock()
			started = append(started, w)
			smu.Unlock()
			return w, nil
		},
		StatusPath: path,
		Tick:       10 * time.Millisecond,
		Logf:       t.Logf,
	}
	reload := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sup.Run(ctx, reload) }()
	defer func() {
		cancel()
		<-done
	}()
	waitFor(t, "the first worker", func() bool {
		st, err := ReadStatus(path)
		return err == nil && len(st.Workers) == 1 && st.Workers[0].State == WorkerActive
	})
	s.f.queue(sampleRun())
	waitFor(t, "the run to start on the first worker", func() bool {
		st, _ := ReadStatus(path)
		return len(st.Workers) == 1 && len(st.Workers[0].Runs) == 1
	})
	reload <- struct{}{}
	waitFor(t, "the old worker to drain", func() bool {
		st, _ := ReadStatus(path)
		return len(st.Workers) == 2 && st.Workers[0].State == WorkerDraining && st.Workers[1].State == WorkerActive &&
			len(st.Workers[0].Runs) == 1
	})
	// Let a claim the old worker had waiting end.
	time.Sleep(200 * time.Millisecond)
	// The same agent is mentioned again while it is busy on the old
	// worker, and another agent too.
	again := sampleRun()
	again.ID = "run-again"
	other := sampleRun()
	other.ID, other.Agent.ID, other.Agent.Handle = "run-other", "ag2", "fizz"
	s.f.queue(again, other)
	bodies := map[string]int{}
	for range 3 {
		select {
		case fin := <-s.f.finished:
			if fin["status"] != "done" {
				t.Fatalf("finish %v", fin)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("runs did not finish")
		}
	}
	for _, p := range s.f.posts() {
		bodies[fmt.Sprint(p.Body["body"])]++
	}
	if bodies["old worker"] != 1 || bodies["new worker"] != 2 {
		t.Errorf("replies %v: want the run in progress from the old worker and both new runs from the new one", bodies)
	}
	// Each run was claimed and finished once: the run in progress on the
	// old worker was not handed to the new one, and the busy agent's next
	// run waited for it (the server allows one running run per agent).
	finishes := map[string]int{}
	for _, r := range s.f.requests() {
		if strings.HasSuffix(r.Path, "/finish") {
			finishes[strings.Split(strings.TrimPrefix(r.Path, "/api/v1/runner/runs/"), "/")[0]]++
		}
	}
	if finishes["run-1"] != 1 || finishes["run-again"] != 1 || finishes["run-other"] != 1 {
		t.Errorf("finishes %v", finishes)
	}
	waitFor(t, "the old worker to exit", func() bool {
		st, _ := ReadStatus(path)
		return len(st.Workers) == 1 && st.Workers[0].Version == "v2"
	})
	smu.Lock()
	defer smu.Unlock()
	if len(started) != 2 || len(started[0].signals()) != 0 {
		t.Errorf("workers %d; old worker signalled %v", len(started), started[0].signals())
	}
	// The agent kept its memory: the old worker's session is in state.json
	// for the next run (the new worker resumed or replaced it, but the
	// file was never clobbered).
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	if len(st.Sessions) < 2 {
		t.Errorf("state %+v", st.Sessions)
	}
}

// Stop (kolo runner disconnect, 0088): every worker drains and the parent
// stays, idle, starting no worker even on reload; asked again, it stops
// the workers at once.
func TestSupervisorStop(t *testing.T) {
	for _, again := range []bool{false, true} {
		h := newSupHarness(t)
		stop := make(chan struct{}, 1)
		h.sup.Stop = stop
		w1 := h.run(t)
		w1.events <- WorkerEvent{Type: "hello", Info: &WorkerInfo{DrainTimeout: "1h0m0s"}}
		w1.events <- WorkerEvent{Type: "ready"}
		w1.events <- WorkerEvent{Type: "runs", Runs: []RunInfo{{ID: "run-1", Agent: "elliot"}}}
		waitFor(t, "w1 active", func() bool { return h.states(t) == fmt.Sprintf("%d:active:1", w1.pid) })
		stop <- struct{}{}
		waitFor(t, "w1 to drain", func() bool { return w1.drained() == 1 })
		waitFor(t, "stopping in the status", func() bool {
			st := h.status(t)
			return st.Stopping && h.states(t) == fmt.Sprintf("%d:draining:1", w1.pid)
		})
		h.reload <- struct{}{}
		time.Sleep(50 * time.Millisecond)
		select {
		case p := <-h.procs:
			t.Fatalf("a worker %d started while stopping", p.pid)
		default:
		}
		if again {
			stop <- struct{}{}
			waitFor(t, "w1 stopped", func() bool { s := w1.signals(); return len(s) == 1 && s[0] == syscall.SIGTERM })
		} else {
			w1.events <- WorkerEvent{Type: "runs"}
			w1.exit(nil)
		}
		waitFor(t, "no workers", func() bool { return h.states(t) == "" })
		if !h.running() {
			t.Fatal("the parent exited; its service manager would start it again")
		}
		h.cancel()
		select {
		case err := <-h.done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return")
		}
	}
}

// A reload while a worker is starting isn't lost: that worker may have read the
// settings before they were changed.
func TestSupervisorReloadWhileStarting(t *testing.T) {
	h := newSupHarness(t)
	first := h.run(t)
	h.reload <- struct{}{}
	h.reload <- struct{}{}
	select {
	case p := <-h.procs:
		t.Fatalf("worker %d started beside one that is starting", p.pid)
	case <-time.After(100 * time.Millisecond):
	}
	first.events <- WorkerEvent{Type: "ready"}
	second := h.next(t)
	second.events <- WorkerEvent{Type: "ready"}
	for i := 0; first.drained() == 0; i++ {
		if i > 200 {
			t.Fatalf("the first worker isn't draining: %s", h.states(t))
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case p := <-h.procs:
		t.Errorf("worker %d started without a reload", p.pid)
	case <-time.After(100 * time.Millisecond):
	}
}
