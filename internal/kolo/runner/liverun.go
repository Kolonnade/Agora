package runner

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Karyatid/guard"
	"github.com/Kolonnade/Karyatid/usage"
)

// Live runtime defaults (0173).
const (
	DefaultLiveIdle = 15 * time.Minute
	DefaultWarmCap  = 12
)

// livePool is the runner's warm live processes, by key: agent and session
// scope (Run.sessionScope: "queue:<room>", "review:<room>"), so one per
// agent, room and scope. A process's fingerprint, profile and system
// prompt are checked against each run; a change stops it and starts one
// with the other session.
type livePool struct {
	r *Runner

	mu    sync.Mutex
	procs map[string]*liveProc
	// starts counts host processes opened (tests: a delivery into a live
	// session starts none).
	starts int
}

// liveProc is one warm process, seen from the runner.
type liveProc struct {
	pool    *livePool
	key     string
	agentID string
	room    string
	rt      string
	fp      string // the session's fingerprint (sessionFingerprint)
	loose   string // looseFingerprint: what a delivery before the run's set-up can check
	profile string
	sysHash string
	// pgClosed: its sandbox keeps it from the local PostgreSQL server.
	pgClosed bool
	host     LiveHost
	mcp      *liveMCP
	// vm is the process's Tart gateway (0187), nil without the grant: its
	// address is in the CLI's environment for the process's life, and each
	// turn binds it to that turn's run, as mcp. ws is the workspace the
	// process was started with.
	vm       *vmGate
	ws       *Workspace
	stateDir string
	started  time.Time
	scope    string // queue or review
	// term is the host's Belfry terminal (0179), nil for a child; desc
	// the description it was created with, which a task is added to.
	term     LiveTerminal
	baseDesc string

	untrusted atomic.Bool

	mu       sync.Mutex
	busy     *liveTurnState   // the running turn
	waiting  []*liveTurnState // turns waiting for its boundary (held)
	open     map[string]*liveTurnState
	turns    int // turns ended in this process
	lastUsed time.Time
	lastSeq  int64
	task     string
	stopping bool
	// closed: a person ended the process's terminal (0179); its turn
	// ends as a stop, not a failure.
	closed bool
	// opening: just started for a run whose turn isn't sent yet; it
	// counts as working, so freeing a terminal never takes it.
	opening bool
	exited  chan struct{}
	exitWhy string
}

// liveTurnState is one run's turn in a process.
type liveTurnState struct {
	run    *Run
	bind   *mcpBinding
	events chan LiveEvent
	done   chan struct{} // closed at its turn end
	ended  bool
}

func newLivePool(r *Runner) *livePool { return &livePool{r: r, procs: map[string]*liveProc{}} }

// Starts is how many host processes the pool has opened.
func (lp *livePool) Starts() int {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	return lp.starts
}

func (lp *livePool) get(key string) *liveProc {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	return lp.procs[key]
}

func (lp *livePool) list() []*liveProc {
	lp.mu.Lock()
	defer lp.mu.Unlock()
	out := make([]*liveProc, 0, len(lp.procs))
	for _, p := range lp.procs {
		out = append(out, p)
	}
	return out
}

func (lp *livePool) remove(p *liveProc) {
	lp.mu.Lock()
	if lp.procs[p.key] == p {
		delete(lp.procs, p.key)
	}
	lp.mu.Unlock()
}

// idle reports whether p has no turn running or waiting.
func (p *liveProc) idle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy == nil && len(p.waiting) == 0 && !p.opening
}

func (p *liveProc) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// watchURL is the process's Belfry watch link ("" for none).
func (p *liveProc) watchURL() string {
	if p.term == nil {
		return ""
	}
	return p.term.WatchURL()
}

// describe sets the terminal's description to its base and the task the
// run works now (0179): "Agora · @elliot in #site · coder · 1a2b3c4d
// Upload retries". In the background: Belfry being slow never holds a
// turn.
func (p *liveProc) describe(task, title string) {
	if p.term == nil || p.baseDesc == "" {
		return
	}
	text := p.baseDesc
	if task != "" {
		text += " · " + shortTask(task)
		if t := strings.TrimSpace(title); t != "" {
			text += " " + t
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := p.term.Describe(ctx, text); err != nil {
			p.pool.r.logf("live %s: describing its terminal: %v", p.key, err)
		}
	}()
}

func (p *liveProc) alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

// bindTurn makes b's run the turn's run on the process's endpoints: the
// MCP endpoint and, with Tart granted, the VM gateway (0187).
func (p *liveProc) bindTurn(b *mcpBinding) {
	p.mcp.Bind(b)
	if p.vm == nil {
		return
	}
	if !p.pool.r.gatewayGranted(b.run, "tart") {
		// The grant was revoked since the process started: refused, as
		// between turns.
		p.pool.r.logf("run %s: Tart is no longer granted; its live process's VM gateway refuses this turn's calls", short(b.run.ID))
		return
	}
	ws := b.run.ws
	if ws == nil {
		ws = p.ws
	}
	p.vm.Bind(b.lease, b.run, ws)
}

// unbindTurn ends run's turn on the process's endpoints: calls are refused
// until the next turn, and the VMs and lease the turn held are released.
func (p *liveProc) unbindTurn(run *Run) {
	p.mcp.Unbind(run)
	if p.vm != nil {
		p.vm.Unbind(run)
	}
}

// markUntrusted: the process's session holds third-party content (0138).
// It sticks for the process's life: every later turn's run starts marked,
// and the host narrows the process's network.
func (p *liveProc) markUntrusted() {
	if p.untrusted.Swap(true) {
		return
	}
	p.pool.r.logf("live %s: read third-party content; narrowed for the rest of the process", p.key)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.host.Narrow(ctx); err != nil {
		p.pool.r.logf("live %s: narrowing: %v", p.key, err)
	}
}

// stop ends p at its turn boundary (graceful), waiting up to grace for a
// running turn, then removes it.
func (p *liveProc) stop(why string, grace time.Duration) {
	p.mu.Lock()
	if p.stopping {
		p.mu.Unlock()
		<-p.exited
		return
	}
	p.stopping = true
	p.mu.Unlock()
	p.pool.remove(p)
	p.pool.r.logf("live %s: stopping (%s)", p.key, why)
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	err := p.host.Stop(ctx)
	cancel()
	if err != nil {
		p.pool.r.logf("live %s: stop: %v", p.key, err)
	}
	select {
	case <-p.exited:
	case <-time.After(15 * time.Second):
		p.pool.r.logf("live %s: the host did not exit", p.key)
	}
}

// demux hands the host's events to the turns they belong to, and keeps the
// MCP endpoint bound to the turn that is running.
func (p *liveProc) demux() {
	for ev := range p.host.Events() {
		if ev.Kind == LiveClosing {
			// A person ended its terminal: it stops at the turn boundary.
			// No new turn goes to it, and its run ends as stopped.
			p.mu.Lock()
			p.closed, p.stopping = true, true
			var runs []*Run
			for _, t := range p.open {
				runs = append(runs, t.run)
			}
			p.mu.Unlock()
			p.pool.remove(p)
			for _, run := range runs {
				run.setWatch("")
			}
			p.pool.r.logf("live %s: %s; stopping at the turn boundary (the next run resumes the session)", p.key, orStr(ev.Err, "closed"))
			continue
		}
		if ev.Kind == LiveNotice {
			p.pool.r.logf("live %s: %s", p.key, ev.Err)
			continue
		}
		if ev.Kind == LiveExited {
			p.mu.Lock()
			p.exitWhy = strings.TrimSpace(fmt.Sprintf("exit %d %s", ev.ExitCode, ev.Err))
			p.mu.Unlock()
			break
		}
		p.mu.Lock()
		t := p.open[ev.TurnID]
		if t == nil && ev.TurnID == "" && p.busy != nil {
			t = p.busy
		}
		var next *liveTurnState
		if t != nil && ev.Kind == LiveTurnEnd {
			delete(p.open, ev.TurnID)
			p.turns++
			p.lastUsed = time.Now()
			if p.busy == t {
				p.busy = nil
				if len(p.waiting) > 0 {
					next, p.waiting = p.waiting[0], p.waiting[1:]
					p.busy = next
				}
			} else if i := slices.Index(p.waiting, t); i >= 0 {
				p.waiting = slices.Delete(p.waiting, i, i+1)
			}
		}
		p.mu.Unlock()
		if t == nil {
			continue
		}
		if ev.Kind == LiveTurnEnd {
			p.unbindTurn(t.run)
			if next != nil {
				// A held turn starts at this boundary: its run is bound
				// before the runtime reads its message.
				p.bindTurn(next.bind)
			}
		}
		t.events <- ev
		if ev.Kind == LiveTurnEnd {
			p.mu.Lock()
			t.ended = true
			p.mu.Unlock()
			close(t.done)
		}
	}
	// The process is gone: end every open turn.
	p.mu.Lock()
	open := p.open
	p.open = map[string]*liveTurnState{}
	p.busy, p.waiting = nil, nil
	why := orStr(p.exitWhy, "exited")
	closed := p.closed
	p.mu.Unlock()
	if closed {
		why = "stopped: its terminal was closed"
	}
	for id, t := range open {
		p.unbindTurn(t.run)
		t.events <- LiveEvent{Kind: LiveTurnEnd, TurnID: id, Status: "failed", Err: "the live runtime " + why}
		close(t.done)
	}
	if closed && len(open) == 0 {
		p.pool.r.logf("live %s: stopped, its terminal was closed (the next run resumes the session)", p.key)
	}
	p.mcp.Close()
	// The process is gone: its gateway closes, and the VMs and lease of
	// any turn are stopped, deleted and released, as at a one-shot run's
	// end (0187).
	p.vm.Close()
	p.pool.remove(p)
	if p.stateDir != "" {
		os.RemoveAll(p.stateDir)
	}
	close(p.exited)
}

// janitor stops processes idle longer than LiveIdle, until ctx ends.
func (lp *livePool) janitor(ctx context.Context) {
	idle := lp.r.liveIdle()
	every := min(max(idle/4, 50*time.Millisecond), 30*time.Second)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, p := range lp.list() {
			p.mu.Lock()
			expired := p.busy == nil && len(p.waiting) == 0 && !p.stopping && !p.opening && time.Since(p.lastUsed) >= idle
			p.mu.Unlock()
			if expired {
				go p.stop(fmt.Sprintf("idle for %s", idle.Round(time.Second)), 10*time.Second)
			}
		}
	}
}

// makeRoom stops the least recently used idle process when the warm cap
// is reached, so a new one can start.
func (lp *livePool) makeRoom() {
	limit := lp.r.warmCap()
	for {
		procs := lp.list()
		if len(procs) < limit {
			return
		}
		var idle []*liveProc
		for _, p := range procs {
			if p.idle() {
				idle = append(idle, p)
			}
		}
		if len(idle) == 0 {
			lp.r.logf("live: %d processes are warm (cap %d) and all are working; starting one more", len(procs), limit)
			return
		}
		sort.Slice(idle, func(i, j int) bool {
			idle[i].mu.Lock()
			a := idle[i].lastUsed
			idle[i].mu.Unlock()
			idle[j].mu.Lock()
			b := idle[j].lastUsed
			idle[j].mu.Unlock()
			return a.Before(b)
		})
		idle[0].stop(fmt.Sprintf("the warm cap of %d is reached", limit), 10*time.Second)
	}
}

// stopLRUIdle stops the least recently used process with no turn running
// or waiting (graceful: the session is saved), to free a terminal for a
// refused create (0180). It reports whether it stopped one.
func (lp *livePool) stopLRUIdle(why string) bool {
	var idle []*liveProc
	for _, p := range lp.list() {
		p.mu.Lock()
		ok := p.busy == nil && len(p.waiting) == 0 && !p.stopping && !p.opening
		p.mu.Unlock()
		if ok {
			idle = append(idle, p)
		}
	}
	if len(idle) == 0 {
		return false
	}
	sort.Slice(idle, func(i, j int) bool {
		idle[i].mu.Lock()
		a := idle[i].lastUsed
		idle[i].mu.Unlock()
		idle[j].mu.Lock()
		b := idle[j].lastUsed
		idle[j].mu.Unlock()
		return a.Before(b)
	})
	idle[0].stop(why, 10*time.Second)
	return true
}

// anyIdle reports whether some process has no turn running or waiting.
func (lp *livePool) anyIdle() bool {
	for _, p := range lp.list() {
		if p.idle() {
			return true
		}
	}
	return false
}

// stopWhere stops the processes match picks, at once (graceful): an
// agent removed from a room, a retired room, the owner's Stop (0180).
func (lp *livePool) stopWhere(why string, match func(p *liveProc) bool) int {
	n := 0
	for _, p := range lp.list() {
		if match(p) {
			n++
			go p.stop(why, time.Minute)
		}
	}
	return n
}

// WarmProc is one warm live process in the runner's heartbeat (0180), so
// the agent's page shows where it is warm and its owner can stop one.
type WarmProc struct {
	AgentID  string    `json:"agent_id"`
	RoomID   string    `json:"room_id"`
	Scope    string    `json:"scope"`
	Runtime  string    `json:"runtime"`
	Since    time.Time `json:"since"`
	LastUsed time.Time `json:"last_used"`
	Busy     bool      `json:"busy"`
	Terminal string    `json:"terminal,omitempty"`
	WatchURL string    `json:"watch_url,omitempty"`
}

// warm lists the pool's processes for the heartbeat.
func (lp *livePool) warm() []WarmProc {
	out := []WarmProc{}
	for _, p := range lp.list() {
		p.mu.Lock()
		w := WarmProc{AgentID: p.agentID, RoomID: p.room, Scope: p.scope, Runtime: p.rt, Since: p.started.UTC(), LastUsed: p.lastUsed.UTC(),
			Busy: p.busy != nil || len(p.waiting) > 0}
		stopping := p.stopping
		p.mu.Unlock()
		if stopping || w.AgentID == "" {
			continue
		}
		if p.term != nil {
			w.Terminal, w.WatchURL = p.term.TerminalID(), p.term.WatchURL()
		}
		out = append(out, w)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// stopIdle stops every idle process (a drain: the next worker resumes
// their sessions); busy ones stop at their turn's end.
func (lp *livePool) stopIdle(why string) {
	var wg sync.WaitGroup
	for _, p := range lp.list() {
		if p.idle() {
			wg.Add(1)
			go func() { defer wg.Done(); p.stop(why, 10*time.Second) }()
		}
	}
	wg.Wait()
}

// stopAll stops every process, waiting up to grace for running turns.
func (lp *livePool) stopAll(why string, grace time.Duration) {
	var wg sync.WaitGroup
	for _, p := range lp.list() {
		wg.Add(1)
		go func() { defer wg.Done(); p.stop(why, grace) }()
	}
	wg.Wait()
}

// prune stops the processes of agents this runner no longer serves
// (disabled, deleted, moved to another runner), and, when rooms is set
// (agent id to the ids and slugs of its active rooms), those of an agent
// no longer in the process's room, or whose room was retired (0180).
func (lp *livePool) prune(served map[string]bool, rooms map[string]map[string]bool) {
	for _, p := range lp.list() {
		if p.agentID == "" {
			continue
		}
		if !served[p.agentID] {
			go p.stop("the agent is no longer served here (disabled, removed or moved)", time.Minute)
			continue
		}
		if in, ok := rooms[p.agentID]; ok && p.room != "" && !in[p.room] {
			go p.stop("the agent left the room, or the room was retired", time.Minute)
		}
	}
}

func (r *Runner) liveIdle() time.Duration {
	if r.LiveIdle > 0 {
		return r.LiveIdle
	}
	return DefaultLiveIdle
}

func (r *Runner) warmCap() int {
	if r.WarmCap > 0 {
		return r.WarmCap
	}
	return DefaultWarmCap
}

func (r *Runner) draining() bool {
	if r.Drain == nil {
		return false
	}
	select {
	case <-r.Drain:
		return true
	default:
		return false
	}
}

// liveEligible reports whether run goes to a live runtime (0173): a
// coder's queue run or a reviewer's run, with --live-runtimes on and an
// adapter for its runtime. Lead wakes stay fresh one-shot runs (0177);
// room chat, other task runs and pipeline runs stay one-shot.
func (r *Runner) liveEligible(run *Run) bool {
	if !r.LiveRuntimes || r.Live == nil || run.Kind != "" && run.Kind != "agent" {
		return false
	}
	r.mu.Lock()
	if r.live == nil {
		r.live = newLivePool(r)
	}
	r.mu.Unlock()
	switch run.queueRole() {
	case RoleCoder, RoleReviewer:
	default:
		return false
	}
	return r.liveBlocker(run.Agent.Runtime, r.capabilitiesFor(run)) == ""
}

// liveGateways are the gateways a live process can serve (0187): their
// address lasts as long as the process, and each turn binds them to its
// run. A run granted a gateway not listed stays one-shot.
var liveGateways = map[string]bool{"tart": true}

// liveBlocker is why an agent with runtime rt and these capabilities can't
// run live, "" when it can (with live runtimes on). Every reason a coder's
// or reviewer's run stays one-shot is here, so it is logged (0187).
func (r *Runner) liveBlocker(rt string, caps []string) string {
	switch {
	case !r.LiveRuntimes:
		return "live runtimes are off (kolo runner --live-runtimes)"
	case r.Live == nil:
		return "this kolo has no live runtime host"
	case !r.Live.Supports(rt):
		return fmt.Sprintf("kolo has no live adapter for %s", orStr(rt, "its runtime"))
	}
	return r.gatewayBlocker(caps)
}

// gatewayBlocker is the first of caps whose gateway a live process can't
// serve, as a reason ("" for none).
func (r *Runner) gatewayBlocker(caps []string) string {
	defs := r.capabilityDefs()
	for _, n := range caps {
		if gw := defs[n].Gateway; gw != "" && !liveGateways[gw] {
			return fmt.Sprintf("it is granted %s, whose %s gateway has no live support", n, gw)
		}
	}
	return ""
}

// notLiveReason is why run, a coder's queue run or a reviewer's run, is
// one-shot; "" for a live run or one that is one-shot by design (room
// chat, lead wakes, pipeline runs, someone else's thread).
func (r *Runner) notLiveReason(run *Run) string {
	switch run.queueRole() {
	case RoleCoder, RoleReviewer:
	default:
		return ""
	}
	if run.Kind != "" && run.Kind != "agent" {
		return "a " + run.Kind + " run"
	}
	return r.liveBlocker(run.Agent.Runtime, r.capabilitiesFor(run))
}

// looseFingerprint is what a run's session fingerprint depends on that is
// known before the run is set up (no start folder, no access decision):
// enough to tell a delivery into a running turn (0181) belongs there.
func looseFingerprint(run *Run) string {
	who := "owner"
	if !run.FromOwner() {
		who = requesterNote(run)
	}
	h := sha256.Sum256([]byte(strings.Join([]string{run.Agent.Instructions, run.Agent.Owner.ID + "/" + run.Agent.Owner.Handle, security, who,
		run.Agent.Model, run.Agent.Effort, run.Agent.accessLevel(), run.Agent.Runtime, run.Agent.ActiveProfileID}, "\x00")))
	return fmt.Sprintf("%x", h[:8])
}

func liveKey(agentKey, scope string) string { return agentKey + "/" + scope }

// liveDelivery reports whether run can go into a turn running now in its
// live process (0181): the process for its agent and scope is working and
// the run would land in the same session. Such a run skips the agent and
// room lock (the running turn holds it).
func (r *Runner) liveDelivery(run *Run) bool {
	if !r.liveEligible(run) {
		return false
	}
	r.mu.Lock()
	run.ownAgents = r.ownAgents
	run.trustedPeople = trustedSet(r.Trusted)
	r.mu.Unlock()
	p := r.live.get(liveKey(orStr(run.Agent.ID, run.Agent.Handle), run.sessionScope()))
	if p == nil || !p.alive() || p.loose != looseFingerprint(run) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy != nil && !p.stopping
}

// liveArgs is what Execute has set up for a live run.
type liveArgs struct {
	run       *Run
	rt, bin   string
	ws        *Workspace
	work      string
	agentKey  string
	roomKey   string
	fp        string
	sess      Session
	resumed   bool
	freshWhy  string
	files     *runFiles
	env       []string
	codexHome string
	usage     *usage.Usage
	cliStart  time.Time
}

// errResumeFailed: a resumed session's first turn failed with the process.
var errResumeFailed = errors.New("resuming the session failed")

// executeLive runs one run as one turn of its live process (0173, 0181),
// starting the process when there is none (or it can't take this run),
// and returns the turn's result for Execute's usual ending.
func (r *Runner) executeLive(ctx context.Context, a *liveArgs) (runtime.Result, Prompt, bool, error) {
	run := a.run
	run.liveTurn = true
	key := liveKey(a.agentKey, a.roomKey)
	p := r.live.get(key)
	if p != nil && !p.alive() {
		p = nil
	}
	deliver := false
	if p != nil {
		p.mu.Lock()
		busy := p.busy != nil
		p.mu.Unlock()
		deliver = busy && p.loose == looseFingerprint(run)
	}
	prompt := r.livePrompt(run, a, p)
	sysHash := hashText(prompt.System)
	if p != nil && !deliver {
		why := ""
		switch {
		case p.rt != a.rt:
			why = "the runtime changed"
		case p.fp != a.fp:
			why = "instructions, rules or requester changed"
		case p.profile != run.Agent.ActiveProfileID && p.profile != "" && run.Agent.ActiveProfileID != "":
			why = "the agent switched profile"
		case !a.resumed:
			why = "this run starts a fresh session (" + a.freshWhy + ")"
		case a.sess.SessionID != "" && a.sess.SessionID != p.host.SessionID():
			why = "the saved session is another one"
		case p.sysHash != sysHash:
			why = "the system prompt changed; resuming the session in a new process"
		case (p.vm != nil) != r.gatewayGranted(run, "tart"):
			// The gateway's address is in the CLI's environment, fixed
			// when the process started (0187).
			why = "its Tart grant changed"
		case p.pgClosed != run.pgClosed:
			// The sandbox is fixed when the process starts (0241).
			why = "the local PostgreSQL server was opened or closed to it"
		}
		if why != "" {
			p.stop(why, time.Minute)
			p = nil
		}
	}
	var lim limitWait
	for attempt := 0; ; attempt++ {
		cold := p == nil
		bind, err := r.liveBinding(ctx, run, a.files)
		if err != nil {
			return runtime.Result{}, prompt, a.resumed, fmt.Errorf("live MCP endpoint: %w", err)
		}
		if cold {
			r.live.makeRoom()
			p, err = r.openLive(ctx, a, key, prompt, sysHash, bind)
			if err != nil {
				bind.close()
				var le *LiveLimitError
				if errors.As(err, &le) && ctx.Err() == nil {
					// Belfry refused a terminal (0180): free one or wait,
					// then try again.
					if werr := r.awaitTerminal(ctx, run, le, &lim); werr == nil {
						attempt--
						continue
					}
					return runtime.Result{}, prompt, a.resumed, fmt.Errorf("no terminal for the live runtime: %w", err)
				}
				if a.resumed && attempt == 0 && ctx.Err() == nil {
					r.logf("run %s: resuming the session in a live process failed (%v); starting a new session", short(run.ID), err)
					r.freshLive(a)
					prompt = r.livePrompt(run, a, nil)
					sysHash = hashText(prompt.System)
					continue
				}
				return runtime.Result{}, prompt, a.resumed, err
			}
		}
		res, err := r.liveTurn(ctx, p, run, prompt.User, bind, cold, deliver)
		if errors.Is(err, errResumeFailed) && a.resumed && attempt == 0 && ctx.Err() == nil {
			r.logf("run %s: the resumed session failed in its live process; starting a new session", short(run.ID))
			r.freshLive(a)
			prompt = r.livePrompt(run, a, nil)
			sysHash = hashText(prompt.System)
			p = nil
			continue
		}
		if errors.Is(err, errResumeFailed) {
			err = fmt.Errorf("%s failed: %v", a.rt, err)
		}
		if err == nil && r.draining() {
			// A drain: the next worker resumes the session in its own
			// process; stop this one at the boundary before the run ends.
			p.stop("the worker is draining", 30*time.Second)
		}
		return res, prompt, a.resumed, err
	}
}

// limitWait is what awaitTerminal has done for one run.
type limitWait struct {
	freed  bool // stopped an idle process since the last refusal
	queued bool // told the room the run waits
}

// awaitTerminal handles a refused terminal (0180). The create rate: wait
// as long as Belfry says. A terminal limit (any scope) or a full server:
// stop kolo's least recently used idle process and try once more; when
// every kolo process is working (or freeing one didn't help), the run
// waits in kolo's queue, shown in its steps, until one is idle, then
// frees it. Other apps' terminals are never touched. It returns nil to
// try again, or the run's end.
func (r *Runner) awaitTerminal(ctx context.Context, run *Run, le *LiveLimitError, w *limitWait) error {
	if le.RetryAfter > 0 {
		d := min(le.RetryAfter, time.Minute)
		r.logf("run %s: %s; waiting %s", short(run.ID), le.Why, d.Round(time.Second))
		if run.steps != nil {
			run.steps.Push(runtime.Step{Text: fmt.Sprintf("Waiting %s for a terminal (Belfry's create rate)", d.Round(time.Second)), At: time.Now()})
		}
		if !sleep(ctx, d) {
			return context.Cause(ctx)
		}
		return nil
	}
	if !w.freed && r.live.stopLRUIdle("freeing a terminal: "+le.Why) {
		w.freed = true
		r.logf("run %s: %s; stopped the least recently used idle live process, trying again", short(run.ID), le.Why)
		return nil
	}
	if !w.queued {
		w.queued = true
		r.logf("run %s: queued: %s, and every live process of this runner is working", short(run.ID), le.Why)
		if run.steps != nil {
			run.steps.Push(runtime.Step{Text: "Queued: waiting for a free terminal on this computer (" + le.Why + "); every live session here is working", At: time.Now()})
		}
	}
	// Until a process is idle (then free it), or 15 s (then ask again:
	// another app may have ended one).
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if r.live.anyIdle() {
			break
		}
		if !sleep(ctx, time.Second) {
			return context.Cause(ctx)
		}
	}
	w.freed = false
	return nil
}

// freshLive makes a run that was to resume start a fresh session instead.
func (r *Runner) freshLive(a *liveArgs) {
	_ = r.state.Forget(a.agentKey, a.roomKey)
	a.resumed, a.freshWhy, a.sess = false, usage.FreshResumeError, Session{}
	a.run.seen = nil
}

// livePrompt builds the run's prompt as one-shot runs do; usage records
// its parts.
func (r *Runner) livePrompt(run *Run, a *liveArgs, p *liveProc) Prompt {
	last := int64(0)
	run.seen = nil
	if a.resumed {
		last = a.sess.LastSeq
		if a.sess.Seen != nil {
			run.seen = map[string]bool{}
			for _, id := range a.sess.Seen {
				run.seen[id] = true
			}
		}
	}
	if p != nil {
		p.mu.Lock()
		last = max(last, p.lastSeq)
		p.mu.Unlock()
	}
	prompt := BuildPrompt(run, last)
	u := a.usage
	u.Fresh, u.FreshReason = !a.resumed, a.freshWhy
	u.SessionTurns, u.SessionChars = 0, 0
	if a.resumed {
		u.SessionTurns, u.SessionChars = a.sess.Turns, a.sess.Chars
	}
	u.PromptChars = len(prompt.User)
	if p == nil {
		u.PromptChars += len(prompt.System)
	}
	u.Prompt = PromptParts(run, last, prompt)
	return prompt
}

func hashText(s string) string {
	h := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", h[:8])
}

// liveBinding builds the run's tool server for the live endpoint. The
// run's mark is the process's (and the reverse) once it is bound.
func (r *Runner) liveBinding(ctx context.Context, run *Run, files *runFiles) (*mcpBinding, error) {
	srv, upstream, err := r.buildMCP(ctx, run, files)
	if err != nil {
		return nil, err
	}
	run.toolProfile = orStr(run.toolProfile, r.toolProfile(run).String())
	return newBinding(run, ctx, srv, upstream), nil
}

// openLive starts the host process for key with the run's set-up.
func (r *Runner) openLive(ctx context.Context, a *liveArgs, key string, prompt Prompt, sysHash string, bind *mcpBinding) (*liveProc, error) {
	run := a.run
	rt := a.rt
	stateDir := filepath.Join(r.Dir, ".live", hashText(key+time.Now().String()))
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(filepath.Dir(stateDir), 0o700)
	m, err := startLiveMCP()
	if err != nil {
		os.RemoveAll(stateDir)
		return nil, err
	}
	// The CLI connects to its MCP servers as it starts: it lists this
	// run's tools.
	m.Bind(bind)
	env := slices.Clone(a.env)
	// The process's bearer is its own secret, never the run token; the
	// room is fixed for its life (the run id is not, so it isn't set).
	env = append(env, TokenEnv+"="+m.secret, "AGORA_ROOM="+run.roomRef(), "NO_COLOR=1")
	// Tart VMs (0148) through a gateway that lasts as long as the process
	// (0187): its address and secret are in the CLI's environment from the
	// start; each turn binds it to its run.
	var vm *vmGate
	if r.gatewayGranted(run, "tart") {
		g, err := r.startLiveVMGate(key, a.ws)
		if err != nil {
			m.Close()
			os.RemoveAll(stateDir)
			return nil, fmt.Errorf("the live process's Tart VM gateway: %w", err)
		}
		vm = g
		env = setEnv(env, g.Env(envValue(env, "PATH")))
	}
	sb := r.sandbox(run, rt, a.ws, stateDir, a.codexHome, "")
	if sb != nil {
		sb.Ports = append(sb.Ports, m.port)
		if vm != nil {
			sb.Ports = append(sb.Ports, confine.Port(vm.ln))
			vm.setTemp(sb)
		}
	}
	scope := strings.SplitN(a.roomKey, ":", 2)[0]
	role := run.queueRole()
	desc := liveDescription(run, role)
	spec := LiveSpec{
		Key: key, Name: "@" + run.Agent.Handle + " in #" + run.roomRef() + " (" + scope + ")",
		Agent: run.Agent.Handle, Room: run.roomRef(), Proc: scope, Role: role, Description: desc,
		Runtime: rt, Bin: a.bin, Home: r.homeDir(),
		WorkDir: a.ws.Dir, StartDir: run.startDir, Scratch: a.work, StateDir: stateDir, Deny: a.ws.Deny,
		Sandbox: sb, Narrowed: run.isUntrusted(),
		Outer: r.Outer != "", UnsandboxedShell: r.Policy.UnsandboxedShell, NetHosts: r.netHosts(run, rt), CodexNetwork: r.CodexNetwork, Access: run.access(),
		System: prompt.System, Model: run.Agent.Model, Effort: run.Agent.Effort,
		MCPURL: m.URL, MCPSecret: m.secret, Env: env, CodexHome: a.codexHome, OpenCodePlugins: r.OpenCodePlugins,
	}
	if run.compacts() {
		spec.Compact = r.compactAt()
	}
	if r.Home != "" {
		spec.Skills = filepath.Join(r.Home, ".claude", "skills")
	}
	if a.resumed {
		spec.ResumeID = a.sess.SessionID
	}
	octx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	host, err := r.Live.Open(octx, spec)
	cancel()
	if err != nil {
		m.Close()
		vm.Close()
		os.RemoveAll(stateDir)
		return nil, fmt.Errorf("%sstarting the live %s runtime: %w", CouldNotStart, rt, err)
	}
	p := &liveProc{pool: r.live, key: key, agentID: run.Agent.ID, room: orStr(run.Room.ID, run.Room.Slug), rt: rt, fp: a.fp, loose: looseFingerprint(run),
		profile: run.Agent.ActiveProfileID, sysHash: sysHash, pgClosed: run.pgClosed, host: host, mcp: m, vm: vm, ws: a.ws, stateDir: stateDir, started: time.Now(),
		open: map[string]*liveTurnState{}, lastUsed: time.Now(), exited: make(chan struct{}), scope: scope, opening: true}
	if lt, ok := host.(LiveTerminal); ok && lt.TerminalID() != "" {
		p.term, p.baseDesc = lt, desc
	}
	if a.resumed {
		p.lastSeq = a.sess.LastSeq
	}
	// Started narrowed (its run was marked before the process existed).
	p.untrusted.Store(spec.Narrowed)
	r.live.mu.Lock()
	if old := r.live.procs[key]; old != nil && old != p {
		r.live.mu.Unlock()
		old.stop("replaced", 30*time.Second)
		r.live.mu.Lock()
	}
	r.live.procs[key] = p
	r.live.starts++
	r.live.mu.Unlock()
	go p.demux()
	how := "fresh session"
	if a.resumed {
		how = "resuming session " + a.sess.SessionID
	}
	where := ""
	if p.term != nil {
		where = ", Belfry terminal " + p.term.TerminalID()
	}
	if vm != nil {
		where += ", Tart VM gateway " + vm.ln.Addr().String() + " bound per turn"
	}
	r.logf("run %s: started a live %s process for %s (%s, host pid %d%s)", short(run.ID), rt, key, how, host.Pid(), where)
	return p, nil
}

// liveDescription is a live process's terminal description (0179), from
// Agora's names: "Agora · @elliot in #site · coder".
func liveDescription(run *Run, role string) string {
	d := "Agora · @" + run.Agent.Handle + " in #" + run.roomRef()
	if role != "" {
		d += " · " + role
	}
	return d
}

// liveTurn sends the run's turn into p and follows it to its end: steps to
// /steps, progress for the stall window, the turn's own usage. A run that
// joins a running turn (steered) ends with it, with no usage of its own.
func (r *Runner) liveTurn(ctx context.Context, p *liveProc, run *Run, text string, bind *mcpBinding, cold, deliver bool) (runtime.Result, error) {
	// The process's mark is the run's, and the run's goes to the process.
	if p.untrusted.Load() && !run.isUntrusted() {
		run.markUntrusted()
		r.logf("run %s: its live process holds third-party content; narrowed from the start", short(run.ID))
	}
	run.setOnUntrusted(p.markUntrusted)
	defer run.setOnUntrusted(nil)
	if p.term != nil {
		// The terminal says which task the run works, and follows its
		// claims (0175); the room's Watch link points at it (0182).
		title := ""
		if run.Task != nil && run.Task.ID == run.currentTask() {
			title = run.Task.Title
		}
		if id, t := run.currentTaskTitle(); id != "" {
			p.describe(id, orStr(t, title))
		}
		run.setOnTask(p.describe)
		defer run.setOnTask(nil)
		run.setWatch(p.watchURL())
	}

	t := &liveTurnState{run: run, bind: bind, events: make(chan LiveEvent, 1024), done: make(chan struct{})}
	p.mu.Lock()
	if p.stopping {
		p.mu.Unlock()
		bind.close()
		return runtime.Result{}, errors.New("the live process is stopping")
	}
	p.opening = false
	running := p.busy
	steer := running != nil && p.host.Steers()
	switch {
	case running == nil:
		p.busy = t
		p.open[run.ID] = t
	case !steer:
		p.waiting = append(p.waiting, t)
		p.open[run.ID] = t
	}
	n := p.turns + 1
	p.mu.Unlock()
	if running == nil {
		p.bindTurn(bind)
	}
	if run.steps != nil {
		what := fmt.Sprintf("Live session: turn %d of its process", n)
		if running != nil {
			what = "Live session: waiting for the running turn to end"
			if steer {
				what = "Live session: joining the running turn"
			}
		}
		run.steps.Push(runtime.Step{Text: what, At: time.Now()})
	}
	d, err := p.host.Send(ctx, run.ID, text)
	if err != nil {
		p.mu.Lock()
		delete(p.open, run.ID)
		if p.busy == t {
			p.busy = nil
		}
		if i := slices.Index(p.waiting, t); i >= 0 {
			p.waiting = slices.Delete(p.waiting, i, i+1)
		}
		p.mu.Unlock()
		p.unbindTurn(run)
		bind.close()
		if cold {
			return runtime.Result{}, fmt.Errorf("%w: %v", errResumeFailed, err)
		}
		return runtime.Result{}, fmt.Errorf("sending the turn to the live runtime: %w", err)
	}
	if d == LiveSteered {
		// The message joined the running turn: this run ends with it.
		bind.close()
		r.logf("run %s: steered into the running turn of %s", short(run.ID), p.key)
		select {
		case <-running.done:
		case <-p.exited:
		case <-ctx.Done():
			return runtime.Result{}, context.Cause(ctx)
		}
		return runtime.Result{SessionID: p.host.SessionID()}, nil
	}
	if steer && d == LiveStarted {
		// The running turn ended before the steer reached it: a turn of
		// its own.
		p.mu.Lock()
		p.open[run.ID] = t
		if p.busy == nil {
			p.busy = t
		} else {
			p.waiting = append(p.waiting, t)
		}
		first := p.busy == t
		p.mu.Unlock()
		if first {
			p.bindTurn(bind)
		}
	}
	return r.followTurn(ctx, p, run, t, text, cold)
}

// followTurn reads the turn's events until its end.
func (r *Runner) followTurn(ctx context.Context, p *liveProc, run *Run, t *liveTurnState, text string, cold bool) (runtime.Result, error) {
	timeout := r.timeoutFor(run)
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sctx, stop := context.WithCancelCause(tctx)
	defer stop(nil)
	if run.live == nil {
		run.live = guard.NewLiveness()
	}
	run.live.Touch()
	go guard.WatchStall(sctx, stop, run.live, r.stall())
	var turnUsage *usage.Usage
	var ctxLen int64
	resent := false
	for {
		select {
		case ev := <-t.events:
			run.live.Touch()
			switch ev.Kind {
			case LiveStep:
				if ev.Step != nil && run.steps != nil {
					run.steps.Push(*ev.Step)
				}
			case LiveUsage:
				turnUsage, ctxLen = ev.Usage, ev.Context
			case LiveTurnEnd:
				if turnUsage == nil {
					turnUsage, ctxLen = ev.Usage, ev.Context
				}
				r.addLiveUsage(run, turnUsage, ctxLen)
				p.mu.Lock()
				p.lastSeq = max(p.lastSeq, run.baseSeq)
				p.task = run.currentTask()
				p.mu.Unlock()
				switch ev.Status {
				case "completed":
					return runtime.Result{Text: ev.Text, SessionID: orStr(ev.SessionID, p.host.SessionID())}, nil
				case "interrupted":
					if p.isClosed() {
						return runtime.Result{}, ErrLiveClosed
					}
					if !resent && sctx.Err() == nil && p.alive() {
						// A turn held behind another one was dropped by its
						// interrupt (Stop on the other run): send it again.
						resent = true
						t = &liveTurnState{run: run, bind: t.bind, events: make(chan LiveEvent, 1024), done: make(chan struct{})}
						p.mu.Lock()
						p.open[run.ID] = t
						first := p.busy == nil
						if first {
							p.busy = t
						} else {
							p.waiting = append(p.waiting, t)
						}
						p.mu.Unlock()
						if first {
							p.bindTurn(t.bind)
						}
						if _, err := p.host.Send(ctx, run.ID, text); err == nil {
							continue
						}
					}
					return runtime.Result{}, r.liveStopped(ctx, sctx, run)
				default:
					if p.isClosed() {
						return runtime.Result{}, ErrLiveClosed
					}
					if cold && (!p.alive() || strings.Contains(ev.Err, "exited")) {
						return runtime.Result{}, fmt.Errorf("%w: %s", errResumeFailed, orStr(ev.Err, "the process exited"))
					}
					return runtime.Result{}, fmt.Errorf("%s failed: %s", p.rt, orStr(ev.Err, "the turn failed"))
				}
			}
		case <-sctx.Done():
			ictx, ic := context.WithTimeout(context.Background(), 10*time.Second)
			if err := p.host.Interrupt(ictx); err != nil {
				r.logf("run %s: interrupting its live turn: %v", short(run.ID), err)
			}
			ic()
			// Wait a little for the turn's end and its usage; a turn that
			// doesn't end takes its process with it.
			deadline := time.After(15 * time.Second)
			for {
				select {
				case ev := <-t.events:
					switch ev.Kind {
					case LiveStep:
						if ev.Step != nil && run.steps != nil {
							run.steps.Push(*ev.Step)
						}
					case LiveUsage:
						turnUsage, ctxLen = ev.Usage, ev.Context
					case LiveTurnEnd:
						r.addLiveUsage(run, orUsage(turnUsage, ev.Usage), orInt(ctxLen, ev.Context))
						return runtime.Result{}, r.liveStopped(ctx, sctx, run)
					}
				case <-deadline:
					go p.stop("its turn did not end after an interrupt", time.Second)
					return runtime.Result{}, r.liveStopped(ctx, sctx, run)
				}
			}
		}
	}
}

func orInt(a, b int64) int64 {
	if a != 0 {
		return a
	}
	return b
}

func orUsage(a, b *usage.Usage) *usage.Usage {
	if a != nil {
		return a
	}
	return b
}

// liveStopped is the error for a turn kolo stopped: the run's own cause
// (cancelled, shut down), stalled or timed out.
func (r *Runner) liveStopped(ctx, sctx context.Context, run *Run) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	cause := context.Cause(sctx)
	if errors.Is(cause, guard.ErrStalled) {
		return cause
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		return fmt.Errorf("%s timed out after %s", run.Agent.Runtime, r.timeoutFor(run))
	}
	return errors.New("the live turn was interrupted")
}

// addLiveUsage adds a turn's usage to the run's.
func (r *Runner) addLiveUsage(run *Run, u *usage.Usage, ctxLen int64) {
	if run.usage == nil || u == nil {
		return
	}
	c := *u
	if ctxLen > 0 {
		c.Context = ctxLen
	}
	if c.Model == "" {
		c.Model = strings.TrimSpace(run.Agent.Model)
	}
	run.usage.Add(&c)
}
