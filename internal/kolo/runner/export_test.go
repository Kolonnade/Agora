package runner

import (
	"context"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/usage"
)

// What the live runtime tests (package runner_test, live_e2e_test.go)
// need of this package's test fakes and internals: they import
// internal/kolo/runtimehost, which imports runner, so they can't be in
// package runner.

// RunnerKeyForTest is the runner key the fake Agora accepts.
const RunnerKeyForTest = runnerKey

// TestAgora is the fake Agora with a stateful task queue.
type TestAgora struct {
	f *fake
	q *queueTasks
}

func NewTestAgora(t *testing.T, tasks []map[string]any) *TestAgora {
	a := &TestAgora{f: newFake(t), q: &queueTasks{tasks: tasks}}
	a.f.extra = a.q.serve
	return a
}

func (a *TestAgora) URL() string { return a.f.URL }

// Queue hands run out at the next claim.
func (a *TestAgora) Queue(run *Run) {
	a.f.mu.Lock()
	a.f.runs = append(a.f.runs, run)
	a.f.mu.Unlock()
}

// Finished gets each finish body.
func (a *TestAgora) Finished() <-chan map[string]any { return a.f.finished }

// Posts are the bodies of the messages runs posted.
func (a *TestAgora) Posts() []map[string]any {
	var out []map[string]any
	for _, r := range a.f.posts() {
		out = append(out, r.Body)
	}
	return out
}

// Requests counts requests to path with the given Authorization.
func (a *TestAgora) Requests(method, path string) []string {
	var out []string
	for _, r := range a.f.requests() {
		if r.Method == method && r.Path == path {
			out = append(out, r.Auth)
		}
	}
	return out
}

// TaskEvents are the queue's task events so far ("claim T", "needs_review T").
func (a *TestAgora) TaskEvents() []string {
	a.q.mu.Lock()
	defer a.q.mu.Unlock()
	return slices.Clone(a.q.events)
}

// SetTask changes a task's field.
func (a *TestAgora) SetTask(id, field string, v any) {
	a.q.mu.Lock()
	defer a.q.mu.Unlock()
	if k := a.q.find(id); k != nil {
		k[field] = v
	}
}

// Extra adds a handler before the queue's.
func (a *TestAgora) Extra(h func(w http.ResponseWriter, r *http.Request, body map[string]any) bool) {
	a.f.mu.Lock()
	a.f.extra = func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		return h(w, r, body) || a.q.serve(w, r, body)
	}
	a.f.mu.Unlock()
}

func SampleRunForTest() *Run { return sampleRun() }

// LiveStarts is how many live processes the runner has started.
func pool(r *Runner) *livePool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live
}

func LiveStarts(r *Runner) int {
	if pool(r) == nil {
		return 0
	}
	return pool(r).Starts()
}

// LiveWarm is how many live processes are warm.
func LiveWarm(r *Runner) int {
	if pool(r) == nil {
		return 0
	}
	return len(pool(r).list())
}

// LiveBusy reports whether the live process for agent and scope has a
// turn running.
func LiveBusy(r *Runner, agent, scope string) bool {
	if pool(r) == nil {
		return false
	}
	p := pool(r).get(liveKey(agent, scope))
	return p != nil && !p.idle()
}

// LiveUntrusted reports whether the live process for agent and scope is
// marked (0138).
func LiveUntrusted(r *Runner, agent, scope string) bool {
	if pool(r) == nil {
		return false
	}
	p := pool(r).get(liveKey(agent, scope))
	return p != nil && p.untrusted.Load()
}

// SavedSession is the session state for agent and scope.
func SavedSession(r *Runner, agent, scope, rt string) (Session, bool) {
	return r.state.Get(agent, scope, rt)
}

// UseState loads r's session state from path (Execute without Run).
func UseState(r *Runner, path string) {
	r.state, _ = LoadState(path)
}

// RunUsage is what the run used, as its finish reports it.
func RunUsage(run *Run) *usage.Usage { return run.usage }

// StopLive stops r's live processes (a test that called Execute itself).
func StopLive(r *Runner) {
	if lp := pool(r); lp != nil {
		lp.stopAll("the test is over", 30*time.Second)
	}
}

// SetVMExecForTest makes the VM gateways of r run f instead of the real
// tart, tart-lease and tart-golden (0187).
func SetVMExecForTest(r *Runner, f func(ctx context.Context, argv []string, in io.Reader, out, errw io.Writer) int) {
	r.vmExec = f
}

// LiveVMGate is the KOLO_VM_GATE value of the live process for agent and
// scope ("" without one), the run bound to its gateway now ("" between
// turns) and its client commands' folder.
func LiveVMGate(r *Runner, agent, scope string) (env, bound, bin string) {
	if pool(r) == nil {
		return "", "", ""
	}
	p := pool(r).get(liveKey(agent, scope))
	if p == nil || p.vm == nil {
		return "", "", ""
	}
	env = envValue(p.vm.Env(""), VMGateEnv)
	if run := p.vm.Bound(); run != nil {
		bound = run.ID
	}
	return env, bound, p.vm.bin
}

// OneShotIDsForTest are the agents the runner's claim names in one_shot.
func OneShotIDsForTest(r *Runner) []string { return r.oneShotIDs() }

// SetVMClientForTest makes the VM gateways' client commands link to exe
// (a built kolo) instead of the test binary, which a sandbox may not run.
func SetVMClientForTest(r *Runner, exe string) { r.vmClient = exe }

// CollectSteps keeps the steps of run, which Execute (unlike a claimed
// run) doesn't send, draining them often (the sender keeps only the last
// few); the func returns their texts so far.
func CollectSteps(r *Runner, run *Run) func() []string {
	run.steps = newStepSender(r, run.ID, "")
	var mu sync.Mutex
	var all []string
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range run.steps.drain() {
			all = append(all, s.Text)
		}
		return slices.Clone(all)
	}
	go func() {
		for range time.Tick(200 * time.Millisecond) {
			take()
		}
	}()
	return take
}
