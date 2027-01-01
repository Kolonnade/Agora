package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/taskfiles"
	"github.com/Kolonnade/Karyatid/authretry"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/codexhome"
	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
	"github.com/Kolonnade/Karyatid/guard"
	"github.com/Kolonnade/Karyatid/usage"
)

// Runner claims runs and runs them.
type Runner struct {
	repos repoLooks
	// Client uses the runner key (scope agents:run).
	Client *client.Client
	// OnSchedules is called after each heartbeat with the version of the
	// owner's schedules (0126), to keep this computer's OS jobs in step.
	// It must not block.
	OnSchedules func(version string)
	Name        string
	Hostname    string
	Version     string
	// Notes are the owner's notes for this computer (--notes, kolo
	// config set --runner-notes; at most MaxNotes characters), reported
	// to Agora and given to every run (0067).
	Notes string
	// PostgresOpen reports whether the local PostgreSQL server asks for no
	// password (pgtrust.go); nil asks the server.
	PostgresOpen func() bool
	// EnvProbe works out what the computer has (environment.go); nil
	// probes the real one. It runs once per worker.
	EnvProbe *EnvProbe
	envOnce  sync.Once
	env      Environment
	// Concurrency is the most runs at once (default 3). An agent runs at
	// most one at a time.
	Concurrency int
	// Timeout bounds one CLI run, as a cost backstop (default
	// DefaultTimeout, 3 hours). Runs are stopped sooner only when they
	// stall (0064).
	Timeout time.Duration
	// Budget is the time an agent is told it has for a run (default
	// DefaultBudget); BudgetFor overrides it per agent handle. Reaching
	// it stops nothing: report_progress asks the agent to wrap up.
	Budget    time.Duration
	BudgetFor map[string]time.Duration
	// LiveRuntimes (--live-runtimes, 0173, 0181) runs a coder's queue
	// runs and a reviewer's runs as turns of a long-lived CLI process per
	// agent, room and scope (Live starts them), instead of one CLI per
	// run. Off: every run is one-shot, as before. LiveIdle stops a process
	// idle that long (default DefaultLiveIdle), WarmCap bounds the warm
	// processes (default DefaultWarmCap).
	LiveRuntimes bool
	Live         LiveHosts
	LiveIdle     time.Duration
	WarmCap      int
	live         *livePool
	// QueueBudget and QueueTimeout are a coder's queue run's budget and
	// backstop (0175; defaults DefaultQueueBudget, DefaultQueueTimeout):
	// one run works the coder's tasks in the room one after another.
	QueueBudget, QueueTimeout time.Duration
	// Stall stops a run when nothing happened for this long: no event on
	// the CLI's output and no report_progress call (default DefaultStall).
	Stall time.Duration
	// SessionTurns and SessionChars bound a resumed CLI session: after
	// that many turns, or once the prompts and replies sent through it
	// reach that many characters, the next run starts a fresh session (with
	// the pinned notes and the selected context). 0 means no limit; New
	// runners from cmd_runner default to DefaultSessionTurns and
	// DefaultSessionChars.
	SessionTurns, SessionChars int
	// SessionContext bounds a resumed session by its measured context
	// (0160): once the last run ended with at least this many tokens in
	// context, the next run starts fresh. 0 means no limit; cmd_runner
	// defaults to DefaultSessionContext.
	SessionContext int64
	// Dir is the runner's directory (default ~/.local/share/agora-runner).
	Dir      string
	Detector *detect.Detector
	// NoModelRefresh skips the `opencode models --refresh` a runner runs
	// once when it starts (0093).
	NoModelRefresh bool
	// ExtraEnv names more environment variables to pass to the CLIs
	// (non-secret names only; see SecretName).
	ExtraEnv []string
	// PassEnv names variables passed only to agents running with full
	// access (the owner's opt-in for credentials such as GITHUB_TOKEN).
	PassEnv []string
	// AgentEnv lists variables passed to one agent's runs, by handle
	// (--agent-env and --agent-secret-env, checked with CheckAgentEnv): a
	// NAME passes the runner's own value, NAME=VALUE sets one. They reach
	// runs with a shell (workspace or full access) that the owner or the
	// owner's agents asked for, never runs someone else woke.
	AgentEnv map[string][]string
	// Policy is what the runner allows beyond the agents' settings.
	Policy Policy
	// FileLimit and FilesLimit bound the room files a run downloads into
	// its files directory: per file, and in all (defaults DefaultFileLimit
	// and DefaultFilesLimit).
	FileLimit, FilesLimit int64
	// TaskFilesLimit bounds one task's files folder, kept between the
	// task's runs (0053; 0 means DefaultTaskFilesLimit).
	TaskFilesLimit int64
	// Broker runs the commands the owner allowed outside the sandbox
	// (0022, broker.go); nil or not Enabled offers none.
	Broker *Broker
	// MCPServers are MCP servers the owner connected to some agents (0136,
	// mcpproxy.go); MCPKey returns a server's key (from the Keychain).
	MCPServers []MCPServer
	MCPKey     func(name string) (string, error)
	// MCPKeysFile holds those keys; the sandbox hides it (0138).
	MCPKeysFile string
	// ToolPresets are the in-sandbox tool presets (presets.go), e.g. npm.
	ToolPresets []string

	// Workspace is the directory agents work in (the owner's repositories,
	// e.g. ~/Developer); "" keeps each agent in its private work
	// directory. WorkspaceFor overrides it per agent handle.
	Workspace    string
	WorkspaceFor map[string]string
	// WorkspaceDeny adds globs to DefaultWorkspaceDeny.
	WorkspaceDeny []string
	// WorkspaceAllow are globs inside a workspace (checked with
	// CheckWorkspaceAllow) that the deny list does not cover in the outer
	// sandbox, e.g. **/.venv/** for pip's CA bundle. Uploads stay filtered.
	WorkspaceAllow []string
	// CodexNetwork gives Codex agents network access beyond their
	// provider (git push, package installs).
	CodexNetwork bool
	// AllowHosts are extra hosts every run may reach under the outer
	// sandbox.
	AllowHosts []string
	// Outer is the outer sandbox mechanism ("seatbelt", "bwrap"), or ""
	// for none (the CLIs' own sandboxes only).
	Outer string
	// SandboxRead and SandboxWrite are extra home paths the outer sandbox
	// lets CLIs read, or read and write.
	SandboxRead, SandboxWrite []string
	// Home is the user's home folder (default os.UserHomeDir).
	Home string
	Logf func(format string, args ...any)
	// UpdateAvailable reports whether the server serves a different kolo
	// build. The runner asks at start and every UpdateEvery (default 1h),
	// and logs a note when the answer turns true. It never updates itself.
	UpdateAvailable func(ctx context.Context) (bool, error)
	UpdateEvery     time.Duration

	// HeartbeatEvery is how often the runner and each run report in
	// (default 30s). ClaimWait is the long-poll in seconds (default 25).
	// StepFlushEvery and StepPollEvery control live step batches and fast
	// stop polling (0101; defaults 500ms and 2s).
	HeartbeatEvery time.Duration
	ClaimWait      int
	StepFlushEvery time.Duration
	StepPollEvery  time.Duration
	// Environ is the environment the CLI's is filtered from (default
	// os.Environ()).
	Environ []string

	// Images (generate_image, 0096; imagegen.go). OpenRouterURL is
	// OpenRouter's API (default DefaultOpenRouterURL). OpenCodeAuth is
	// OpenCode's credentials file, read for its OpenRouter key when
	// OPENROUTER_API_KEY is not in Environ (default
	// $XDG_DATA_HOME/opencode/auth.json, else
	// ~/.local/share/opencode/auth.json). ImageTimeout bounds one
	// generate_image call (default DefaultImageTimeout), ImageMaxBytes the
	// images it saves (default DefaultImageMaxBytes). ImageHTTP is the
	// client for OpenRouter (nil: a plain one).
	OpenRouterURL string
	OpenCodeAuth  string
	// OpenCodePlugins lets OpenCode runs load the owner's OpenCode plugins
	// (--opencode-plugins); without it they load none (0186).
	OpenCodePlugins bool
	ImageTimeout    time.Duration
	ImageMaxBytes   int64
	// ImagesPerRun is how many images one run may ask for (0:
	// DefaultImagesPerRun; below 0: no limit).
	ImagesPerRun int
	ImageHTTP    *http.Client

	// Drain, once closed, makes Run stop claiming, let the runs in progress
	// finish, and return nil: the old worker's part in `kolo runner
	// reload`. Runs still going DrainTimeout (default Timeout) after the
	// drain began are stopped and reported as such.
	Drain        <-chan struct{}
	DrainTimeout time.Duration
	// OnReady is called once, after the first heartbeat the server took.
	OnReady func()
	// OnRuns is called with the runs in progress whenever they change.
	OnRuns func([]RunInfo)
	// OnRemove is called once when Agora says the runner's owner removed
	// it (0088): it should disconnect itself (kolo runner disconnect).
	OnRemove func()
	// OtherRuns counts the runs another worker of this runner has in
	// progress (an old one draining), which count against Concurrency.
	OtherRuns func() int
	// OtherWorkers lists the runner's other workers (an old one draining),
	// for the heartbeat. Pid is this worker's (default os.Getpid()).
	OtherWorkers func() []HeartbeatWorker
	Pid          int

	// Git status relay (0034). RepoPaths maps a remote (host/owner/repo)
	// to the owner's checkout of it; RepoPathsFor does so per agent
	// handle. Without one, the agent's workspace is searched. GitCommits
	// is how many recent commits a report lists (default 10), GitEvery the
	// least time between reports of one checkout (default 30s). GitOff
	// turns the relay off.
	RepoPaths    map[string]string
	RepoPathsFor map[string]map[string]string
	GitCommits   int
	GitEvery     time.Duration
	GitOff       bool
	// GrantsPath is the owner's capability grants file (0140); "" grants
	// nothing.
	GrantsPath string
	// ToolsPath is the owner's tools file (0150): their own tools, given
	// like capabilities. "" defines none.
	ToolsPath string
	// ToolProfile is the Agora tools a run's tool list carries (0117):
	// "auto" or "" picks per run (toolProfile), or a profile name.
	ToolProfile string
	gitst       gitState

	// Pipeline (0018): claim build and merge jobs (task_job) for the
	// owner's agents' task worktrees. PipelinePush pushes the main branch
	// to origin after a merge (off by default). PipelineApprovals is the
	// approvals file the verify script is checked against (default the
	// broker's). VerifyTimeout bounds the verify script when it names no
	// timeout (default DefaultVerifyTimeout).
	Pipeline          bool
	PipelinePush      bool
	PipelineApprovals string
	VerifyTimeout     time.Duration
	worktreeMu        sync.Mutex
	repoMu            map[string]*sync.Mutex
	legacyClaim       bool   // the server refused the kinds field
	legacyKinds       bool   // the server refused the heartbeat's kinds (before 0050)
	legacyEnv         bool   // the server refused the heartbeat's environment and notes (before 0067)
	legacyHash        bool   // the server refused the heartbeat's runtimes_hash (before 0118)
	legacyWarm        bool   // the server refused the heartbeat's warm report (before 0180)
	sentRuntimes      string // hash of the runtimes report the server last stored (0118)
	legacySteps       bool   // the server has no /runner/runs/{id}/steps endpoint (before 0101)
	legacyOneShot     bool   // the server refused the claim's one_shot (before 0187)
	// oneShotAgents: served agents whose coder runs can't run live, by id,
	// with why (from the heartbeat); oneShotRuns: agents whose last coder
	// run was one-shot (a grant in one room). The claim names them, so
	// Agora doesn't hand out a second coder run in a room to deliver into a
	// running turn that kolo can't deliver it to (0187). liveNote: the
	// last start-up note on them, for logging changes.
	oneShotAgents map[string]string
	oneShotRuns   map[string]string
	liveNote      string
	// vmExec, when set (tests), runs what the VM gateway would run (tart,
	// tart-lease, tart-golden) instead of the real tools.
	vmExec func(ctx context.Context, argv []string, in io.Reader, out, errw io.Writer) int
	// vmClient, when set (tests), is what the gateway's client commands
	// link to instead of this executable.
	vmClient string
	// streamTap, when set (tests), sees every line of the CLI's stdout.
	streamTap  func(line []byte)
	removeOnce sync.Once
	// pinnedNote is the last report of work waiting for another runner
	// that holds its task's worktree (0055), for logging changes.
	pinnedNote string

	state      *State
	legacyBeat bool // the server refused the concurrency and workers fields
	readyOnce  sync.Once
	inflight   map[string]RunInfo
	notifyMu   sync.Mutex
	mu         sync.Mutex
	auth       authretry.Gate // Claude sign-in pause (0159)
	agentMu    map[string]*sync.Mutex
	agents     string // last reported served agents, for logging changes
	// ownAgents are the ids of the agents this runner serves: the owner's.
	ownAgents map[string]bool
	// urlNoted is set once the server's own URL was found to differ.
	urlNoted bool
	// codexReadsNoted is set once the Codex read warning was logged.
	codexReadsNoted bool

	// Trusted are the handles of people (not agents) the owner trusts
	// (--trust, 0273): their runs are still someone else's (no full
	// access, no MCP servers, nothing private), but the agent is told it
	// may do its ordinary work for them, such as making images.
	Trusted []string
}

// DefaultDir is ~/.local/share/agora-runner.
func DefaultDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "agora-runner"), nil
}

func (r *Runner) logf(format string, args ...any) {
	if r.Logf != nil {
		r.Logf(format, args...)
	}
}

func (r *Runner) every() time.Duration {
	if r.HeartbeatEvery > 0 {
		return r.HeartbeatEvery
	}
	return 30 * time.Second
}

// heartbeatRetry is the wait before the next heartbeat after failed ones in a
// row: Agora calls a runner offline after 90 seconds without one, so the first
// retries come soon (0270).
func (r *Runner) heartbeatRetry(failed int) time.Duration {
	return min(time.Duration(failed)*5*time.Second, r.every())
}

// fatal reports whether an API error means the runner cannot work at all.
func fatal(err error) bool {
	return client.IsStatus(err, http.StatusUnauthorized) || client.IsStatus(err, http.StatusForbidden)
}

// errDrainDeadline stops the runs a draining worker still has at its
// deadline.
var errDrainDeadline = errors.New("the drain deadline passed")

// Run serves until ctx ends, which stops the runs in progress, or until
// Drain is closed and the runs in progress have finished. It returns an
// error only if the key cannot run agents.
func (r *Runner) Run(ctx context.Context) error {
	if r.Concurrency <= 0 {
		r.Concurrency = 3
	}
	if r.Timeout <= 0 {
		r.Timeout = DefaultTimeout
	}
	if r.DrainTimeout <= 0 {
		r.DrainTimeout = r.LongestTimeout()
	}
	if r.ClaimWait <= 0 {
		r.ClaimWait = 25
	}
	if r.Dir == "" {
		d, err := DefaultDir()
		if err != nil {
			return err
		}
		r.Dir = d
	}
	if r.Detector == nil {
		r.Detector = &detect.Detector{}
	}
	// A slow CLI must not hold up heartbeats and claims (0270).
	r.Detector.Background = true
	if r.Environ == nil {
		r.Environ = os.Environ()
	}
	if r.Detector.Env == nil {
		r.Detector.Env = CleanEnv(r.Environ, confine.EnvOptions{Extra: r.ExtraEnv})
	}
	if err := os.MkdirAll(r.Dir, 0o700); err != nil {
		return err
	}
	if r.Detector.CacheDir == "" {
		r.Detector.CacheDir = r.Dir
	}
	if r.Detector.Logf == nil {
		r.Detector.Logf = r.logf
	}
	// Work directories hold agents' files and sessions: only this user.
	_ = os.Chmod(r.Dir, 0o700)
	// Files folders of runs that crashed (a live run's is locked).
	sweepFiles(r.Dir, r.logf)
	if r.Home == "" {
		r.Home, _ = os.UserHomeDir()
	}
	if h, err := filepath.EvalSymlinks(r.Home); err == nil {
		r.Home = h
	}
	r.Policy.Outer = r.Outer != ""
	r.describeSandbox()
	st, err := LoadState(filepath.Join(r.Dir, "state.json"))
	if err != nil {
		return err
	}
	r.state = st
	r.agentMu = map[string]*sync.Mutex{}
	if r.LiveRuntimes && r.Live != nil {
		r.mu.Lock()
		r.live = newLivePool(r)
		r.mu.Unlock()
		r.logf("live runtimes on: a coder's queue runs and a reviewer's runs are turns of a long-lived process per agent and room (idle expiry %s, warm cap %d)", r.liveIdle(), r.warmCap())
	}
	r.mu.Lock()
	r.inflight = map[string]RunInfo{}
	r.mu.Unlock()

	// claimCtx ends when the worker drains: no more claims, runner
	// heartbeats or update checks. runCtx, which the runs use, ends with
	// ctx or at the drain deadline.
	claimCtx, stopClaims := context.WithCancel(ctx)
	defer stopClaims()
	runCtx, stopRuns := context.WithCancelCause(ctx)
	defer stopRuns(nil)
	finished := make(chan struct{})
	defer close(finished)
	if r.Drain != nil {
		go r.drain(claimCtx, stopClaims, stopRuns, finished)
	}
	// Task files folders of finished, moved or unused tasks (0053): at
	// start and every hour; a live run's is locked.
	go r.sweepTaskFilesLoop(claimCtx)
	// Git status reports in the background (0034) end with the runner.
	r.git().ctx = runCtx
	defer func() {
		stopRuns(nil)
		r.git().wg.Wait()
	}()
	if r.live != nil {
		// Live processes stop with the worker, at their turn boundary; the
		// next worker resumes their sessions (0173).
		go r.live.janitor(claimCtx)
		defer r.live.stopAll("the runner worker is stopping", 30*time.Second)
	}

	rts := r.Detector.Get(ctx)
	if len(rts) == 0 {
		r.logf("no runtime found (claude, codex, opencode); install one and sign in")
	} else {
		var parts []string
		for _, n := range detect.Names(rts) {
			parts = append(parts, fmt.Sprintf("%s %s (%d models)", n, rts[n].Version, len(rts[n].Models)))
		}
		r.logf("runtimes: %s", strings.Join(parts, ", "))
		if oc, ok := rts[cli.OpenCode]; ok {
			if err := runtime.CheckOpenCodeVersion(oc.Version); err != nil {
				r.logf("WARNING: agents on OpenCode won't run: %v", err)
			}
		}
	}
	if err := r.heartbeat(ctx); err != nil {
		if fatal(err) {
			return fmt.Errorf("heartbeat: %w (the runner key needs the agents:run scope)", err)
		}
		r.logf("heartbeat: %v", err)
	} else {
		r.ready()
	}

	var wg sync.WaitGroup
	if r.UpdateAvailable != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.watchUpdates(claimCtx)
		}()
	}
	if _, ok := rts[cli.OpenCode]; ok && !r.NoModelRefresh {
		// OpenCode's catalog from models.dev, once per start (0093): in
		// the background, as it needs the network; the next report has
		// the refreshed list.
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.Detector.RefreshOpenCode(claimCtx); err != nil && claimCtx.Err() == nil {
				r.logf("refreshing OpenCode's models: %v (the model list is OpenCode's cached one)", err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		failed := 0 // heartbeats in a row
		next := time.Now().Add(r.every())
		for sleep(claimCtx, time.Until(next)) {
			next = time.Now().Add(r.every())
			err := r.heartbeat(claimCtx)
			switch {
			case err == nil:
				failed = 0
				r.ready()
			case claimCtx.Err() == nil:
				failed++
				r.logf("heartbeat: %v", err)
				next = time.Now().Add(r.heartbeatRetry(failed))
			}
		}
	}()

	sem := make(chan struct{}, r.Concurrency)
	backoff := time.Second
	down := false // the last claim failed; log when it works again
	full := false // waiting for another worker's runs; logged once
	var ferr error
	r.logf("waiting for runs (up to %d at once)", r.Concurrency)
loop:
	for {
		select {
		case <-claimCtx.Done():
			break loop
		case sem <- struct{}{}:
		}
		// select picks at random when both are ready: a slot freed after
		// the drain must not start a new claim.
		if claimCtx.Err() != nil {
			<-sem
			break loop
		}
		if r.OtherRuns != nil {
			// During a reload the old worker's runs count against the cap.
			if other := r.OtherRuns(); other > 0 && r.runsInProgress()+other >= r.Concurrency {
				<-sem
				if !full {
					r.logf("%d run(s) in progress on the old worker; waiting for a free slot (up to %d at once)", other, r.Concurrency)
					full = true
				}
				if !sleep(claimCtx, min(2*time.Second, r.every())) {
					break loop
				}
				continue
			}
			full = false
		}
		names := detect.Names(r.Detector.Get(claimCtx))
		if len(names) == 0 {
			<-sem
			if !sleep(claimCtx, time.Minute) {
				break loop
			}
			continue
		}
		// A claim already waiting is not cut off by a drain, so a run the
		// server hands out at that moment is still run, not lost.
		run, err := r.claim(ctx, names)
		if err != nil {
			<-sem
			if ctx.Err() != nil {
				break loop
			}
			if fatal(err) {
				ferr = fmt.Errorf("claim: %w (the runner key needs the agents:run scope)", err)
				break loop
			}
			wait := jitter(backoff)
			r.logf("claim: %v (retrying in %s)", err, wait.Round(100*time.Millisecond))
			if !sleep(claimCtx, wait) {
				break loop
			}
			backoff = min(backoff*2, time.Minute)
			down = true
			continue
		}
		if down {
			r.logf("reconnected to %s", r.Client.BaseURL)
			down = false
			// Report in at once, so the agents show online again without
			// waiting for the next heartbeat.
			if err := r.heartbeat(claimCtx); err != nil && claimCtx.Err() == nil {
				r.logf("heartbeat: %v", err)
			}
		}
		backoff = time.Second
		if run == nil {
			<-sem
			continue
		}
		if run.Kind == KindGitStatus {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				r.answerGit(runCtx, run)
			}()
			continue
		}
		if run.Kind == KindTaskJob {
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				r.runJob(runCtx, run)
			}()
			continue
		}
		r.track(run)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer r.untrack(run)
			r.Handle(runCtx, run)
		}()
	}
	wg.Wait()
	return ferr
}

// ready tells OnReady, once, that the server took a heartbeat.
func (r *Runner) ready() {
	if r.OnReady != nil {
		r.readyOnce.Do(r.OnReady)
	}
}

// drain waits for Drain, then stops claims and, at the drain deadline,
// the runs still in progress. It returns when Run does.
func (r *Runner) drain(claimCtx context.Context, stopClaims context.CancelFunc, stopRuns context.CancelCauseFunc, finished <-chan struct{}) {
	select {
	case <-r.Drain:
	case <-claimCtx.Done():
		return
	case <-finished:
		return
	}
	r.logf("draining: claiming no new runs; %d run(s) in progress finish here (any still going in %s are stopped)", r.runsInProgress(), r.DrainTimeout)
	stopClaims()
	if r.live != nil {
		// The next worker resumes these sessions in its own processes.
		go r.live.stopIdle("the worker is draining")
	}
	t := time.NewTimer(r.DrainTimeout)
	defer t.Stop()
	select {
	case <-finished:
	case <-t.C:
		var ids []string
		for _, ri := range r.Runs() {
			ids = append(ids, short(ri.ID)+" (@"+ri.Agent+")")
		}
		if len(ids) > 0 {
			r.logf("drain deadline (%s) passed: stopping %d run(s): %s", r.DrainTimeout, len(ids), strings.Join(ids, ", "))
		}
		stopRuns(errDrainDeadline)
	}
}

// Runs lists the runs in progress, oldest first.
func (r *Runner) Runs() []RunInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RunInfo, 0, len(r.inflight))
	for _, ri := range r.inflight {
		out = append(out, ri)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

func (r *Runner) runsInProgress() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inflight)
}

func (r *Runner) track(run *Run) {
	r.mu.Lock()
	r.inflight[run.ID] = RunInfo{ID: run.ID, Agent: run.Agent.Handle, Room: run.roomRef(), Started: time.Now().UTC()}
	r.mu.Unlock()
	r.notifyRuns()
}

func (r *Runner) untrack(run *Run) {
	r.mu.Lock()
	delete(r.inflight, run.ID)
	r.mu.Unlock()
	r.notifyRuns()
}

func (r *Runner) notifyRuns() {
	if r.OnRuns == nil {
		return
	}
	// One at a time, each with the list as it is now, so a stale list never
	// arrives last.
	r.notifyMu.Lock()
	defer r.notifyMu.Unlock()
	r.OnRuns(r.Runs())
}

// agentEnvFor returns the --agent-env names this run takes from the
// runner's environment and the NAME=VALUE pairs it sets, and logs (names
// only, never values) what it passes or withholds.
func (r *Runner) agentEnvFor(run *Run) (names, set []string) {
	entries := r.AgentEnv[strings.ToLower(run.Agent.Handle)]
	if len(entries) == 0 {
		return nil, nil
	}
	all := make([]string, len(entries))
	for i, e := range entries {
		all[i], _, _ = strings.Cut(e, "=")
	}
	id := short(run.ID)
	switch {
	case run.access() == AccessChat:
		r.logf("run %s: not passing %s: @%s has chat access (no shell)", id, strings.Join(all, ", "), run.Agent.Handle)
		return nil, nil
	case !run.FromOwner():
		r.logf("run %s: not passing %s: %s, not @%s's owner, woke it", id, strings.Join(all, ", "), run.Requester(), run.Agent.Handle)
		return nil, nil
	}
	var passed, unset []string
	for _, e := range entries {
		n, _, hasValue := strings.Cut(e, "=")
		switch {
		case hasValue:
			set = append(set, e)
			passed = append(passed, n)
		case hasEnv(r.Environ, n):
			names = append(names, n)
			passed = append(passed, n)
		default:
			unset = append(unset, n)
		}
	}
	if len(passed) > 0 {
		r.logf("run %s: passing %s to @%s", id, strings.Join(passed, ", "), run.Agent.Handle)
	}
	if len(unset) > 0 {
		r.logf("run %s: %s not set in the runner's environment", id, strings.Join(unset, ", "))
	}
	return names, set
}

func hasEnv(environ []string, name string) bool {
	for _, kv := range environ {
		if strings.HasPrefix(kv, name+"=") {
			return true
		}
	}
	return false
}

// setEnv sets each NAME=VALUE in env, replacing an earlier value.
func setEnv(env, set []string) []string {
	for _, kv := range set {
		n, _, _ := strings.Cut(kv, "=")
		env = slices.DeleteFunc(env, func(e string) bool { return strings.HasPrefix(e, n+"=") })
		env = append(env, kv)
	}
	return env
}

// watchUpdates logs, once per change, that the server serves a different
// kolo build than this one.
func (r *Runner) watchUpdates(ctx context.Context) {
	every := r.UpdateEvery
	if every <= 0 {
		every = time.Hour
	}
	noted := false
	for {
		avail, err := r.UpdateAvailable(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			// The server may not serve downloads; stay quiet.
		case avail && !noted:
			r.logf("a newer kolo is available from %s; run `kolo update` to install it and reload the runner", r.Client.BaseURL)
			noted = true
		case !avail:
			noted = false
		}
		if !sleep(ctx, every) {
			return
		}
	}
}

// jitter spreads d by ±20%, so runners that lost the server together do not
// all come back in the same second.
func jitter(d time.Duration) time.Duration {
	return d + time.Duration((rand.Float64()*0.4-0.2)*float64(d))
}

// noteURL logs, once, that the server calls itself by another URL than the
// one this runner uses.
func (r *Runner) noteURL(run *Run) {
	api := strings.TrimSuffix(run.APIURL, "/")
	if api == "" || api == r.Client.BaseURL {
		return
	}
	r.mu.Lock()
	seen := r.urlNoted
	r.urlNoted = true
	r.mu.Unlock()
	if !seen {
		r.logf("note: the server calls itself %s; this runner keeps using %s", api, r.Client.BaseURL)
	}
}

// transient reports whether err is worth retrying: the server or a proxy in
// front of it is down or restarting (502, 503, 504), or the connection
// failed before a request was sent.
func transient(err error) bool {
	if err == nil {
		return false
	}
	for _, st := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusTooManyRequests} {
		if client.IsStatus(err, st) {
			return true
		}
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// retry calls fn until it succeeds, fails for good, or about two minutes
// pass, backing off between tries. A server restart or a proxy hiccup while
// a run finishes must not lose the answer.
func retry(ctx context.Context, fn func() error) error {
	wait := time.Second
	deadline := time.Now().Add(2 * time.Minute)
	for {
		err := fn()
		if !transient(err) || time.Now().After(deadline) {
			return err
		}
		if !sleep(ctx, jitter(wait)) {
			return err
		}
		wait = min(wait*2, 20*time.Second)
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *Runner) heartbeat(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rts := r.Detector.Get(ctx)
	var out struct {
		Agents []struct {
			ID      string `json:"id"`
			Handle  string `json:"handle"`
			Runtime string `json:"runtime"`
			// Rooms are its active rooms: a live process in another stops
			// (0180). Nil from servers that leave them out.
			Rooms *[]struct {
				ID   string `json:"id"`
				Slug string `json:"slug"`
			} `json:"rooms"`
		} `json:"agents"`
		// StopWarm: the owner stopped these warm processes on the
		// agent's page (0180).
		StopWarm []struct {
			AgentID string `json:"agent_id"`
			RoomID  string `json:"room_id"`
		} `json:"stop_warm"`
		// PinnedElsewhere is queued work this runner doesn't take: its
		// task's worktree is on another of the owner's runners (0055),
		// or its agent is pinned to another runner (0067).
		PinnedElsewhere []PinnedWork `json:"pinned_elsewhere"`
		// OwnerAgents are the ids of all the owner's agents, those pinned
		// to other runners included (0067): Agents leaves those out.
		OwnerAgents []string `json:"owner_agents"`
		// Remove: the owner removed this runner on the web or with kolo
		// runner remove (0088).
		Remove bool `json:"remove"`
		// NeedRuntimes: the server's stored runtimes report isn't the
		// one this heartbeat's hash names; send it in full (0118).
		NeedRuntimes bool `json:"need_runtimes"`
		// SchedulesVersion names the owner's schedules (0126); nil from
		// servers without them.
		SchedulesVersion *string `json:"schedules_version"`
	}
	body := map[string]any{"name": r.Name, "hostname": r.Hostname, "version": r.Version, "runtimes": rts}
	r.mu.Lock()
	legacy, legacyKinds, legacyEnv, legacyHash, sent := r.legacyBeat, r.legacyKinds, r.legacyEnv, r.legacyHash, r.sentRuntimes
	r.mu.Unlock()
	// The runtimes report (model lists, about 100 KB) goes only when it
	// changed; otherwise its hash stands for it (0118).
	hash := runtimesHash(rts)
	if !legacyHash && hash != "" {
		body["runtimes_hash"] = hash
		if hash == sent {
			delete(body, "runtimes")
		}
	}
	if !legacyEnv {
		// What the computer has, and the owner's notes for it (0067).
		body["environment"] = r.environment()
		body["notes"] = r.Notes
	}
	if !legacy {
		body["concurrency"] = r.Concurrency
		body["workers"] = r.heartbeatWorkers()
	}
	r.mu.Lock()
	pool, legacyWarm := r.live, r.legacyWarm
	r.mu.Unlock()
	if pool != nil && !legacyWarm {
		// Its warm live processes, for the agent's page (0180).
		body["warm"] = pool.warm()
	}
	// The claim kinds it takes, so Agora knows whether this runner runs
	// pipeline jobs (0050).
	if kinds := r.claimKinds(); !legacyKinds && kinds != nil {
		body["kinds"] = kinds
	}
	// A heartbeat is safe to send twice: on a reused connection the proxy
	// already closed, it is resent once on a fresh one (0118).
	beat := func() error {
		_, err := r.Client.JSONHeader(ctx, "POST", "/api/v1/runner/heartbeat", body, &out, client.Retryable(nil))
		return err
	}
	err := beat()
	unknown := func(err error) bool {
		return err != nil && client.IsStatus(err, http.StatusBadRequest) && strings.Contains(err.Error(), "unknown field")
	}
	// An older Agora refuses the first field it doesn't know, one at a
	// time: drop that one (and remember to) and send again.
	for range 5 {
		if !unknown(err) {
			break
		}
		named := func(f string) bool { return strings.Contains(err.Error(), `"`+f+`"`) }
		_, hasHash := body["runtimes_hash"]
		_, hasEnv := body["environment"]
		_, hasKinds := body["kinds"]
		_, hasWarm := body["warm"]
		r.mu.Lock()
		switch {
		case hasWarm && named("warm"):
			// Before 0180: no warm report.
			r.legacyWarm = true
			delete(body, "warm")
		case hasHash && named("runtimes_hash"):
			// Before 0118: send the full runtimes report every time.
			r.legacyHash = true
			delete(body, "runtimes_hash")
			body["runtimes"] = rts
		case hasEnv && (named("environment") || named("notes")):
			// Before 0067: no environment and notes.
			r.legacyEnv = true
			delete(body, "environment")
			delete(body, "notes")
		case hasKinds && named("kinds"):
			// Before 0050: no kinds.
			r.legacyKinds = true
			delete(body, "kinds")
		case !r.legacyBeat && (named("concurrency") || named("workers")):
			// Before 0038: no concurrency and workers (nor what came
			// after them).
			r.legacyBeat, r.legacyKinds = true, true
			for _, f := range []string{"concurrency", "workers", "kinds", "environment", "notes"} {
				delete(body, f)
			}
		default:
			r.mu.Unlock()
			return err
		}
		r.mu.Unlock()
		err = beat()
	}
	if err == nil && out.NeedRuntimes {
		if _, ok := body["runtimes"]; !ok {
			body["runtimes"] = rts
			out.NeedRuntimes = false
			err = beat()
		}
	}
	if err != nil {
		return err
	}
	if _, ok := body["runtimes_hash"]; ok {
		if _, full := body["runtimes"]; full && !out.NeedRuntimes {
			r.mu.Lock()
			r.sentRuntimes = hash
			r.mu.Unlock()
		}
	}
	if out.Remove {
		r.removeOnce.Do(func() {
			r.logf("Agora says this runner was removed (Remove on Run your agents, or kolo runner remove): disconnecting it")
			if r.OnRemove != nil {
				r.OnRemove()
			}
		})
	}
	if out.SchedulesVersion != nil && r.OnSchedules != nil && !out.Remove {
		r.OnSchedules(*out.SchedulesVersion)
	}
	var hs []string
	own := map[string]bool{}
	for _, a := range out.Agents {
		hs = append(hs, "@"+a.Handle)
		if a.ID != "" {
			own[a.ID] = true
		}
	}
	for _, id := range out.OwnerAgents {
		own[id] = true
	}
	r.mu.Lock()
	r.ownAgents = own
	r.mu.Unlock()
	if r.live != nil {
		served, ids := map[string]bool{}, true
		rooms := map[string]map[string]bool{}
		for _, a := range out.Agents {
			served[a.ID] = true
			ids = ids && a.ID != ""
			if a.Rooms != nil {
				in := map[string]bool{}
				for _, rm := range *a.Rooms {
					in[rm.ID], in[rm.Slug] = true, true
				}
				rooms[a.ID] = in
			}
		}
		if ids {
			r.live.prune(served, rooms)
		}
		for _, st := range out.StopWarm {
			if st.AgentID == "" {
				continue
			}
			n := r.live.stopWhere("its owner stopped it in Agora", func(p *liveProc) bool {
				return p.agentID == st.AgentID && (st.RoomID == "" || p.room == st.RoomID)
			})
			r.logf("Agora: the owner stopped %d warm process(es) of agent %s", n, short(st.AgentID))
		}
	}
	r.logPinned(out.PinnedElsewhere)
	sort.Strings(hs)
	s := strings.Join(hs, " ")
	r.mu.Lock()
	changed := s != r.agents
	r.agents = s
	r.mu.Unlock()
	if changed {
		if s == "" {
			r.logf("serving no agents yet (create one in Agora under Settings → Agents)")
		} else {
			r.logf("serving %s", s)
		}
	}
	if r.LiveRuntimes {
		var served []servedAgent
		for _, a := range out.Agents {
			served = append(served, servedAgent{ID: a.ID, Handle: a.Handle, Runtime: a.Runtime})
		}
		r.noteLiveAgents(served)
	}
	return nil
}

// servedAgent is an agent this runner serves, from the heartbeat.
type servedAgent struct{ ID, Handle, Runtime string }

// noteLiveAgents records which served agents can't run live and why, and
// logs it when it changes (at start-up, then on a change): with live
// runtimes on, a coder's or reviewer's run that stays one-shot is never
// silent (0187).
func (r *Runner) noteLiveAgents(served []servedAgent) {
	blocked := map[string]string{}
	var lines []string
	for _, a := range served {
		why := ""
		if a.Runtime != "" {
			why = r.liveBlocker(a.Runtime, r.agentCapabilities(a.Handle))
		} else if r.Live != nil {
			// A server that doesn't say the agent's runtime: its grants.
			why = r.gatewayBlocker(r.agentCapabilities(a.Handle))
		}
		if why != "" {
			if a.ID != "" {
				blocked[a.ID] = why
			}
			lines = append(lines, "@"+a.Handle+": "+why)
		}
	}
	sort.Strings(lines)
	note := "live runtimes: every agent served here runs its coder and reviewer runs live"
	if len(served) == 0 {
		note = ""
	} else if len(lines) > 0 {
		note = "live runtimes: these agents can't run live, so their coder and reviewer runs are one-shot: " + strings.Join(lines, "; ")
	}
	r.mu.Lock()
	r.oneShotAgents = blocked
	changed := note != r.liveNote
	r.liveNote = note
	r.mu.Unlock()
	if changed && note != "" {
		r.logf("%s", note)
	}
}

// agentCapabilities are the capabilities granted to an agent in any room.
func (r *Runner) agentCapabilities(handle string) []string {
	if r.GrantsPath == "" {
		return nil
	}
	g, err := LoadGrants(r.GrantsPath)
	if err != nil {
		return nil
	}
	h := normHandle(handle)
	var out []string
	for _, x := range g.Grants {
		if slices.Contains(x.Agents, h) || slices.Contains(x.Agents, AllAgents) {
			out = append(out, x.Capability)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// noteOneShot records whether a coder's run was live, for the claim's
// one_shot (0187).
func (r *Runner) noteOneShot(run *Run, live bool) {
	if !r.LiveRuntimes || run.Agent.ID == "" || run.queueRole() != RoleCoder {
		return
	}
	why := ""
	if !live {
		why = orStr(r.notLiveReason(run), "one-shot")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.oneShotRuns == nil {
		r.oneShotRuns = map[string]string{}
	}
	if live {
		delete(r.oneShotRuns, run.Agent.ID)
	} else {
		r.oneShotRuns[run.Agent.ID] = why
	}
}

// oneShotIDs are the agents named in the claim's one_shot, sorted.
func (r *Runner) oneShotIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for id := range r.oneShotAgents {
		out = append(out, id)
	}
	for id := range r.oneShotRuns {
		if _, ok := r.oneShotAgents[id]; !ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// runtimesHash is a short hash of the runtimes report, "" when it can't
// be encoded (the report is then always sent).
func runtimesHash(rts any) string {
	b, err := json.Marshal(rts)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// HeartbeatWorker is one worker process in the runner's heartbeat, so
// Agora's activity page can show a worker draining after a reload (0038).
type HeartbeatWorker struct {
	Pid          int        `json:"pid"`
	Version      string     `json:"version,omitempty"`
	State        string     `json:"state"`
	Concurrency  int        `json:"concurrency,omitempty"`
	DrainStarted *time.Time `json:"drain_started,omitempty"`
	Runs         []string   `json:"runs"`
}

// heartbeatWorkers lists this worker (active) and the runner's other
// workers, from OtherWorkers.
func (r *Runner) heartbeatWorkers() []HeartbeatWorker {
	pid := r.Pid
	if pid == 0 {
		pid = os.Getpid()
	}
	me := HeartbeatWorker{Pid: pid, Version: r.Version, State: WorkerActive, Concurrency: r.Concurrency, Runs: []string{}}
	for _, ri := range r.Runs() {
		me.Runs = append(me.Runs, ri.ID)
	}
	out := []HeartbeatWorker{me}
	if r.OtherWorkers != nil {
		for _, w := range r.OtherWorkers() {
			if w.Pid != pid {
				out = append(out, w)
			}
		}
	}
	return out
}

// claimKinds are the claim kinds the runner takes besides agent runs.
func (r *Runner) claimKinds() []string {
	var kinds []string
	if !r.GitOff {
		kinds = append(kinds, KindGitStatus)
	}
	if r.Pipeline {
		kinds = append(kinds, KindTaskJob, KindTaskReview)
	}
	if r.LiveRuntimes && r.Live != nil {
		// Live runtimes (0173): an agent may run in several rooms at once,
		// and a coder's task run may be delivered into its running turn.
		kinds = append(kinds, KindLive)
	}
	return kinds
}

// KindLive is the claim kind a runner with live runtimes sends (0173).
const KindLive = "live"

func (r *Runner) claim(ctx context.Context, runtimes []string) (*Run, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(r.ClaimWait+30)*time.Second)
	defer cancel()
	body := map[string]any{"runtimes": runtimes, "wait": r.ClaimWait}
	r.mu.Lock()
	legacy := r.legacyClaim
	r.mu.Unlock()
	if kinds := r.claimKinds(); !legacy && kinds != nil {
		body["kinds"] = kinds
	}
	// Agents whose coder runs kolo runs one-shot here: Agora keeps them to
	// one run per room, as for a runner without live runtimes (0187).
	r.mu.Lock()
	legacyOneShot := r.legacyOneShot
	r.mu.Unlock()
	if ids := r.oneShotIDs(); len(ids) > 0 && !legacyOneShot && slices.Contains(r.claimKinds(), KindLive) {
		body["one_shot"] = ids
	}
	// A claim sent on a reused connection the proxy already closed is
	// resent once on a fresh one (0118). Should the first have reached
	// the server after all, its run's lease runs out and it is requeued.
	raw, err := r.Client.JSONHeader(ctx, "POST", "/api/v1/runner/claim", body, nil, client.Retryable(nil))
	if err != nil && body["one_shot"] != nil && client.IsStatus(err, http.StatusBadRequest) && strings.Contains(err.Error(), "one_shot") {
		// An Agora from before 0187 refuses one_shot.
		r.mu.Lock()
		r.legacyOneShot = true
		r.mu.Unlock()
		delete(body, "one_shot")
		raw, err = r.Client.JSONHeader(ctx, "POST", "/api/v1/runner/claim", body, nil, client.Retryable(nil))
	}
	if err != nil && body["kinds"] != nil && client.IsStatus(err, http.StatusBadRequest) && strings.Contains(err.Error(), "unknown field") {
		// An Agora from before 0034 refuses the kinds field.
		r.mu.Lock()
		r.legacyClaim = true
		r.mu.Unlock()
		delete(body, "kinds")
		raw, err = r.Client.JSONHeader(ctx, "POST", "/api/v1/runner/claim", body, nil, client.Retryable(nil))
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var env struct {
		Run *Run `json:"run"`
	}
	var run *Run
	if json.Unmarshal(raw, &env) == nil && env.Run != nil && env.Run.ID != "" {
		run = env.Run
	} else {
		run = &Run{}
		if err := json.Unmarshal(raw, run); err != nil {
			return nil, fmt.Errorf("decoding the claimed run: %w", err)
		}
	}
	if run.ID == "" {
		return nil, nil
	}
	return run, nil
}

// errCancelled is the cause when Agora cancels a run (409 on heartbeat).
var errCancelled = errors.New("run cancelled in Agora")

func (r *Runner) agentLock(id string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.agentMu[id]
	if m == nil {
		m = &sync.Mutex{}
		r.agentMu[id] = m
	}
	return m
}

// Handle runs one claimed run to the end: wait for the agent's previous run,
// run the CLI, post the reply and finish.
func (r *Runner) Handle(ctx context.Context, run *Run) {
	tag := fmt.Sprintf("run %s (@%s in #%s, %s)", short(run.ID), run.Agent.Handle, run.roomRef(), orStr(run.Agent.Runtime, "?"))
	r.logf("%s: claimed (attempt %d, %s)", tag, run.Attempt, run.Reason)
	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Progress, for the stall window (0064), from the moment of the claim.
	run.live = guard.NewLiveness()
	run.budget = r.budgetFor(run.Agent.Handle)
	if run.queueRole() == RoleCoder {
		// A coder's run works its queue (0175): a longer budget.
		run.budget = max(run.budget, r.queueBudget())
	}
	run.steps = newStepSender(r, run.ID, tag)
	stepsDone := make(chan struct{})
	go func() {
		defer close(stepsDone)
		run.steps.Run(rctx, cancel)
	}()
	// Keep the lease alive from the moment of the claim, and tell Agora
	// the run's budget (for report_progress's answers).
	hbDone := make(chan struct{})
	kick := make(chan struct{}, 1)
	run.curMu.Lock()
	run.watchKick = kick
	run.curMu.Unlock()
	go func() {
		defer close(hbDone)
		every := r.every()
		if run.LeaseSeconds > 0 {
			every = min(every, time.Duration(run.LeaseSeconds)*time.Second/3)
		}
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-rctx.Done():
				return
			case <-t.C:
			case <-kick:
				// The run's watch link changed (0182): send it now.
			}
			{
				hctx, hc := context.WithTimeout(rctx, 20*time.Second)
				var hb struct {
					ProgressAt    *time.Time `json:"progress_at"`
					ProgressDoing string     `json:"progress_doing"`
					WatchURLError string     `json:"watch_url_error"`
				}
				body := map[string]any{"budget_seconds": int(run.budget.Seconds())}
				watch, sendWatch := run.watchToSend()
				if sendWatch {
					body["watch_url"] = watch
				}
				_, err := r.Client.JSON(hctx, "POST", "/api/v1/runner/runs/"+client.Esc(run.ID)+"/heartbeat", body, &hb)
				hc()
				if err != nil && sendWatch && client.IsStatus(err, http.StatusBadRequest) && strings.Contains(err.Error(), "watch_url") {
					// An Agora before 0182: no watch links.
					run.watchSentAs(watch)
					err = nil
				} else if err == nil && sendWatch {
					run.watchSentAs(watch)
					if hb.WatchURLError != "" {
						r.logf("%s: Agora refused the watch link: %s", tag, hb.WatchURLError)
					}
				}
				if err == nil && hb.ProgressAt != nil {
					run.live.ReportedAt(*hb.ProgressAt, hb.ProgressDoing)
				}
				if client.IsStatus(err, http.StatusConflict) || client.IsStatus(err, http.StatusNotFound) {
					r.logf("%s: cancelled in Agora; stopping", tag)
					cancel(errCancelled)
					return
				}
				if err != nil && rctx.Err() == nil {
					r.logf("%s: heartbeat: %v", tag, err)
				}
			}
		}
	}()

	// One run at a time per agent and room (0173): an agent can work in
	// two rooms at once, within the run slots. A run delivered into its
	// live process's running turn (0181) doesn't wait: that turn holds the
	// lock, and the runtime takes the message at its boundary or steers it
	// in.
	lock := r.agentLock(orStr(run.Agent.ID, run.Agent.Handle) + "/" + orStr(run.Room.ID, run.Room.Slug))
	if r.liveDelivery(run) {
		lock = &sync.Mutex{}
	}
	locked := make(chan struct{})
	if lock.TryLock() {
		close(locked)
	} else {
		r.logf("%s: waiting for @%s's run in #%s to end (one run at a time per agent and room)", tag, run.Agent.Handle, run.roomRef())
		go func() { lock.Lock(); close(locked) }()
	}
	select {
	case <-locked:
	case <-rctx.Done():
		go func() { <-locked; lock.Unlock() }()
		cancel(nil)
		<-hbDone
		<-stepsDone
		r.finishAbandoned(ctx, run, tag, rctx)
		return
	}
	start := time.Now()
	run.baseSeq = r.lastSeq(rctx, run)
	if !r.GitOff {
		// A room's project folder that is a git checkout is the room's
		// repository (0128), until Agora has it from a report.
		if run.Repo == nil || run.Repo.Remote == "" {
			if f := r.roomFolder(run.Room, run.Agent.Handle); f != "" {
				run.Repo = folderRepo(rctx, f)
			}
		}
		if run.Repo != nil {
			run.repoDir = r.roomCheckout(run.Room, run.Agent.Handle, run.Repo.Remote)
			r.goGit(func(gctx context.Context) { r.RelayGit(gctx, run.Room, run.Agent, run.Repo, false) })
		}
	}
	r.reposBefore(run)
	out, err := r.Execute(rctx, run)
	r.reposAfter(run)
	lock.Unlock()
	defer r.sayRepos(run, nil) // if deliver didn't
	// Once the run is finished in Agora: a task's files folder goes when the
	// task is done, cancelled or moved (0053).
	defer r.afterTaskRun(ctx, run, run.taskFolder)
	cancelledByAgora := errors.Is(context.Cause(rctx), errCancelled)
	cancel(nil)
	<-hbDone
	<-stepsDone
	if cancelledByAgora {
		r.logf("%s: stopped after %s (cancelled)", tag, time.Since(start).Round(time.Second))
		r.reportCancelledUsage(context.WithoutCancel(ctx), run, tag)
		return
	}
	if errors.Is(err, ErrLiveClosed) {
		// A person closed its live process's terminal (0179): a stop,
		// not a failure. The next run resumes the saved session.
		r.logf("%s: stopped after %s (%v)", tag, time.Since(start).Round(time.Second), err)
		r.finishStopped(context.WithoutCancel(ctx), run, tag)
		return
	}
	if err != nil && ctx.Err() != nil {
		err = errors.New("the runner shut down during the run")
		if errors.Is(context.Cause(ctx), errDrainDeadline) {
			r.logf("%s: stopped at the drain deadline", tag)
			err = errors.New("the runner was reloading and stopped the run at its drain deadline")
		}
	}
	r.deliver(context.WithoutCancel(ctx), run, tag, out, err)
	r.logf("%s: finished after %s", tag, time.Since(start).Round(time.Second))
	if run.Repo != nil {
		gctx, gc := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		r.RelayGit(gctx, run.Room, run.Agent, run.Repo, false)
		gc()
	}
}

func (r *Runner) finishAbandoned(ctx context.Context, run *Run, tag string, rctx context.Context) {
	if errors.Is(context.Cause(rctx), errCancelled) {
		return
	}
	if errors.Is(context.Cause(ctx), errDrainDeadline) {
		r.logf("%s: stopped at the drain deadline before it started", tag)
		r.deliver(context.WithoutCancel(ctx), run, tag, nil, errors.New("the runner was reloading and reached its drain deadline before the run started"))
		return
	}
	r.deliver(context.WithoutCancel(ctx), run, tag, nil, errors.New("the runner shut down before the run started"))
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// Output is what a run produced.
type Output struct {
	Text  string
	Files []outFile // files to attach

	dirs []*os.Root // the folders Files are in, open until close
}

// close closes the folders of the output's files.
func (o *Output) close() {
	if o != nil {
		for _, d := range o.dirs {
			d.Close()
		}
	}
}

var unsafeRE = strings.NewReplacer("/", "_", "\\", "_", "..", "_", "\x00", "")

func safeName(s, d string) string {
	s = strings.TrimSpace(unsafeRE.Replace(s))
	s = strings.TrimLeft(s, ".")
	if s == "" {
		return d
	}
	return s
}

// WorkDir is the agent's directory in a room.
func (r *Runner) WorkDir(run *Run) string {
	return filepath.Join(r.Dir, safeName(run.Agent.Handle, "agent"), safeName(run.Room.Slug, safeName(run.Room.ID, "room")))
}

// syncTasks mirrors the tasks of the run's room's team as Markdown files
// in the agent's scratch directory (<scratch>/tasks/<team>/<id>.md), read
// with the run token, so they are exactly the tasks the agent may see. The
// copy is one-way and rewritten every run. It returns the folder, or ""
// when the room has no tasks or they could not be read.
func (r *Runner) syncTasks(ctx context.Context, run *Run, scratch string) string {
	if run.Token == "" {
		return ""
	}
	sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	m := &taskfiles.Mirror{Root: filepath.Join(scratch, "tasks"), Strict: true}
	ts, err := taskfiles.List(sctx, client.New(r.Client.BaseURL, run.Token), "", run.roomRef())
	if err != nil {
		r.logf("run %s: reading tasks: %v", short(run.ID), err)
		return ""
	}
	if _, err := m.Sync(ts); err != nil {
		r.logf("run %s: writing task files: %v", short(run.ID), err)
		return ""
	}
	if len(ts) == 0 {
		return ""
	}
	return filepath.Join(m.Root, taskfiles.TeamDir(ts[0]))
}

// Execute runs the CLI for a run and collects its answer and files.
func (r *Runner) Execute(ctx context.Context, run *Run) (*Output, error) {
	rt := run.Agent.Runtime
	if !slices.Contains(cli.AllRuntimes, rt) {
		return nil, fmt.Errorf("unknown runtime %q", rt)
	}
	bin := r.Detector.Bin(rt)
	if bin == "" {
		return nil, fmt.Errorf("%s is not installed on runner %s", rt, r.Name)
	}
	r.mu.Lock()
	run.ownAgents = r.ownAgents
	run.trustedPeople = trustedSet(r.Trusted)
	r.mu.Unlock()
	for _, n := range r.Policy.Decide(run) {
		r.logf("run %s: %s", short(run.ID), n)
	}
	if !run.FromOwner() {
		r.logf("run %s: requested by %s, not the owner (access %s)", short(run.ID), run.Requester(), run.access())
	}
	if out := r.preflight(ctx, run); out != nil {
		return out, nil
	}
	work := r.WorkDir(run)
	if w, err := filepath.EvalSymlinks(filepath.Dir(work)); err == nil {
		work = filepath.Join(w, filepath.Base(work))
	}
	outbox := filepath.Join(work, "outbox")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	for _, d := range []string{filepath.Dir(work), work} {
		_ = os.Chmod(d, 0o700)
	}
	if ob, err := openOutbox(outbox); err != nil {
		return nil, fmt.Errorf("the outbox: %w", err)
	} else {
		_ = ob.Chmod(".", 0o700)
		ob.Close()
	}
	// A new one: a crash may have left what an earlier try of this run put
	// there.
	stateDir := filepath.Join(r.Dir, ".runs", safeName(run.ID, "run"))
	if d, err := newDir(stateDir); err != nil {
		return nil, err
	} else {
		d.Close()
	}
	defer os.RemoveAll(stateDir)
	ws := r.workspace(run, work, outbox)
	// A pipeline coder works in its task's worktree, and only there (0018).
	if p := run.Pipeline; p != nil && p.Role == "coder" && run.access() != AccessChat {
		if wt, _, err := r.taskWorktree(ctx, run); err != nil {
			run.wtNote = err.Error()
			r.logf("run %s: no task worktree: %v", short(run.ID), err)
		} else {
			run.worktree = wt
			ws.Dir, ws.Shared = wt, true
			ws.Deny = confine.DenyPatterns(wt, r.Home, append(confine.DefaultWorkspaceDeny(), r.WorkspaceDeny...))
			ws.Allow = confine.DenyPatterns(wt, r.Home, r.WorkspaceAllow)
		}
	}
	run.ws = ws
	// A room with a project folder: the run starts and works there (0128).
	if dir, why := r.projectDir(run, ws); dir != "" {
		run.projectDir, run.startDir = dir, dir
	} else if why != "" {
		run.projectNote = why
		r.logf("run %s: not starting in #%s's project folder %s: %s", short(run.ID), run.Room.Slug, run.Room.ProjectPath, why)
	}
	// Any other run in a room linked to a repository starts in the agent's
	// own worktree of it, never in the owner's checkout (0116).
	if checkout := chatStartDir(run, ws.Dir); run.startDir == "" && checkout != "" && realPath(r.OwnerCheckout(run.Agent.Handle, run.Repo.Remote)) == checkout {
		if wt, err := r.chatWorktree(ctx, run, checkout, work); err != nil {
			r.logf("run %s: no worktree of %s: %v; starting in the workspace", short(run.ID), checkout, err)
		} else {
			run.startDir = wt
		}
	}
	run.tasksDir = r.syncTasks(ctx, run, work)
	run.pgClosed = r.postgresClosedTo(run)
	run.envNote = r.environmentNote(ctx, run, rt)

	agentKey := orStr(run.Agent.ID, run.Agent.Handle)
	// Per agent and task for a task run, else per agent and room (0043).
	roomKey := run.sessionScope()
	maxSeq := run.Trigger.Seq
	for _, m := range run.Context {
		maxSeq = max(maxSeq, m.Seq)
	}

	fp := sessionFingerprint(run)
	sess, resumed := r.state.Get(agentKey, roomKey, rt)
	// Why this run starts a fresh session, for its usage (0097).
	freshWhy := ""
	if !resumed {
		freshWhy = usage.FreshNoSession
	}
	if run.freshEachRun() {
		// A lead's wake starts from the board, never from earlier wakes
		// (0177).
		if resumed {
			_ = r.state.Forget(agentKey, roomKey)
		}
		resumed, freshWhy = false, FreshLeadWake
	}
	ocMajor := sess.OpenCode
	if rt == cli.OpenCode {
		if v, err := runtime.OpenCodeVersion(bin, r.Environ); err == nil { // else the run says why
			ocMajor = openCodeMajor(v)
		}
	}
	if resumed && sess.OpenCode != ocMajor {
		// OpenCode 2 would answer in an empty session with the old one's id,
		// and the prompt holds only what is new since then (0215).
		r.logf("run %s: OpenCode's major version changed since the last session; starting a new one", short(run.ID))
		_ = r.state.Forget(agentKey, roomKey)
		resumed, freshWhy = false, FreshOpenCode
	}
	if resumed && sess.Fingerprint != fp {
		r.logf("run %s: instructions, rules or requester changed since the last session; starting a new one", short(run.ID))
		_ = r.state.Forget(agentKey, roomKey)
		resumed, freshWhy = false, usage.FreshChanged
	}
	in := r.sessionWorkspace(run.Agent.Handle)
	if resumed && sess.Workspace != "" && sess.Workspace != in {
		// The conversation holds what the agent read in the old one.
		r.logf("run %s: @%s has another workspace since the last session; starting a new one", short(run.ID), run.Agent.Handle)
		_ = r.state.Forget(agentKey, roomKey)
		resumed, freshWhy = false, usage.FreshChanged
	}
	if resumed && profileSwitched(sess, run) {
		// A new profile never continues another profile's conversation
		// (0037), even with the same runtime, model and effort.
		r.logf("run %s: @%s switched to profile %s since the last session; starting a new one", short(run.ID), run.Agent.Handle, orStr(run.Agent.ActiveProfile, "?"))
		_ = r.state.Forget(agentKey, roomKey)
		resumed, freshWhy = false, usage.FreshProfile
	}
	if resumed {
		if why := r.sessionFull(sess, run.compacts()); why != "" {
			r.logf("run %s: the session %s; starting a fresh one with the pinned notes and the selected context", short(run.ID), why)
			_ = r.state.Forget(agentKey, roomKey)
			resumed, freshWhy = false, usage.FreshFull
		}
	}
	// A queue or review session spans tasks (0175, 0176). One that holds
	// third-party content (0166) is not carried into another task: that
	// task starts clean instead of narrowed, from its status note.
	if resumed && sess.Untrusted && run.compacts() && sess.Task != "" && sess.Task != run.TaskID {
		r.logf("run %s: the queue's session holds third-party content and this run is for another task; starting a new one", short(run.ID))
		_ = r.state.Forget(agentKey, roomKey)
		resumed, freshWhy = false, FreshUntrusted
	}
	// A session a run read a connected server's content in (0138), or a
	// restricted schedule's run (0162), holds that content: a run that
	// resumes it is narrowed from its first turn (0166). A fresh session
	// starts clean.
	if resumed && sess.Untrusted {
		run.markUntrusted()
		r.logf("run %s: resumes a session that holds third-party content; narrowed from the start", short(run.ID))
	}
	// A run that read such content and then fails saves no session, but
	// its CLI session holds what it read: mark the one it resumed.
	defer func() {
		if run.isUntrusted() && sess.SessionID != "" {
			_ = r.state.MarkUntrusted(agentKey, roomKey, sess.SessionID)
		}
	}()
	start := time.Now()

	// The run's files folder (0041): the trigger's attachments, and what
	// fetch_file saves. Deleted when Execute returns, however the run ends;
	// a task's is kept for its next runs (0053), and emptied when its
	// session starts over.
	files, err := r.filesFor(run, work)
	if err != nil {
		return nil, fmt.Errorf("making the run's files folder: %w", err)
	}
	if files.task != nil {
		run.taskFolder = files.task.key
		if !resumed {
			files.Clear()
		}
		run.kept, run.taskFiles = files.Existing(), true
	}
	defer files.Close()
	run.filesDir, run.filesRoot = files.Dir, files.root
	run.fetched = files.Prefetch(ctx, run.Trigger.Attachments, func(f string, a ...any) {
		r.logf("run %s: "+f, append([]any{short(run.ID)}, a...)...)
	})
	if rt == cli.Codex && r.Outer == "" && ws.Shared {
		r.mu.Lock()
		first := !r.codexReadsNoted
		r.codexReadsNoted = true
		r.mu.Unlock()
		if first {
			r.logf("note: without the outer sandbox Codex cannot restrict reads: a Codex agent can read files outside %s (writes stay inside)", ws.Dir)
		}
	}

	// Everything goes to the URL this runner was configured with, never to
	// the URLs the run names: the server's BASE_URL may not be reachable
	// from here (a different name inside a network, a proxy in front), and a
	// run must not be able to send its token somewhere else.
	mcpURL := r.Client.BaseURL + "/mcp"
	run.bearer, run.ports = run.Token, nil
	// A coder's queue run or a reviewer's run with --live-runtimes is a
	// turn of its live process (0173): its tools are bound to the
	// process's own endpoint for the turn instead.
	live := r.liveEligible(run)
	// kolo serves the tools itself, so fetch_file can write here; if it
	// cannot start, the CLI uses the server's endpoint (without it).
	if why := r.notLiveReason(run); !live && why != "" && r.LiveRuntimes {
		// A coder's or reviewer's run that could have been live, plainly
		// (0187); with live runtimes off every run is one-shot by choice.
		r.logf("run %s: one-shot, not live: %s", short(run.ID), why)
	}
	r.noteOneShot(run, live)
	if live {
		r.logf("run %s: live runtime (%s session)", short(run.ID), strings.SplitN(roomKey, ":", 2)[0])
	} else if lm, err := r.serveMCP(ctx, run, files); err != nil {
		r.logf("run %s: serving MCP locally: %v; using %s (fetch_file cannot save files)", short(run.ID), err, mcpURL)
		run.noFetch = true
	} else {
		defer lm.Close()
		mcpURL = lm.URL
		run.bearer, run.ports = lm.secret, append(run.ports, lm.port)
		r.logf("run %s: Agora tools: %s profile", short(run.ID), run.toolProfile)
	}
	r.noteURL(run)
	agentNames, agentSet := r.agentEnvFor(run)
	env := setEnv(CleanEnv(r.Environ, confine.EnvOptions{Runtime: rt, Extra: r.ExtraEnv, Pass: r.PassEnv, Full: run.access() == AccessFull, Agent: agentNames}), agentSet)
	env = setEnv(env, r.presetEnv(run, work))
	env = setEnv(env, r.capabilityEnv(run))
	// Tart VMs go through the runner, leased and one at a time (0148). A
	// live run's process has its own gateway, bound to the run for its turn
	// (0187).
	if !live {
		if gate, err := r.startVMGate(ctx, run, ws); err != nil {
			r.logf("run %s: Tart VM gateway: %v (tart is unavailable this run)", short(run.ID), err)
		} else if gate != nil {
			defer gate.Close()
			run.vm = gate
			run.ports = append(run.ports, confine.Port(gate.ln))
			env = setEnv(env, gate.Env(envValue(env, "PATH")))
		}
	}
	codexHome := codexhome.Dir(r.homeDir(), env)
	codexEnvHome := codexHome
	if rt == cli.Codex && !live {
		// Agent runs see the user's Codex login and settings, but not the
		// user's own sessions and global AGENTS.md. Each agent keeps its own.
		r.mu.Lock()
		mirror := codexMirror(codexHome, codexhome.AgentDir(r.homeDir(), work))
		err := mirror.Link()
		r.mu.Unlock()
		if err != nil {
			return nil, fmt.Errorf("preparing CODEX_HOME: %w", err)
		}
		codexEnvHome = mirror.Dir
		env = append(env, "CODEX_HOME="+mirror.Dir)
		defer func() { r.mu.Lock(); _ = mirror.Relink(); r.mu.Unlock() }()
	}
	var res runtime.Result
	var prompt Prompt
	// The run's usage over every attempt (0097), kept on the run so a
	// failed run reports it too.
	used := &usage.Usage{Runtime: rt}
	run.usage = used
	cliStart := time.Now()
	authTries := 0
	if live {
		a := &liveArgs{run: run, rt: rt, bin: bin, ws: ws, work: work, agentKey: agentKey, roomKey: roomKey, fp: fp,
			sess: sess, resumed: resumed, freshWhy: freshWhy, files: files, env: env, codexHome: codexHome, usage: used, cliStart: cliStart}
		var err error
		res, prompt, resumed, err = r.executeLive(ctx, a)
		sess = a.sess
		used.DurationMS = time.Since(cliStart).Milliseconds()
		if err != nil {
			return nil, err
		}
	}
	for attempt := 0; !live; attempt++ {
		if rt == cli.Claude {
			// Claude sign-in is failing for another run here (0159): wait
			// with it rather than fail the same way.
			if d := r.auth.ClosedFor(); d > 0 && run.steps != nil {
				run.steps.Push(runtime.Step{Text: fmt.Sprintf("Waiting for Claude to answer again (another run here is retrying); next try in %s", d.Round(time.Second)), At: time.Now()})
			}
			if d := r.auth.Wait(ctx); d >= time.Second && ctx.Err() == nil {
				r.logf("run %s: waited %s for Claude sign-in to work again", short(run.ID), d.Round(time.Second))
			}
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
		}
		last := int64(0)
		if resumed {
			last = sess.LastSeq
		}
		run.seen = nil
		if resumed && sess.Seen != nil {
			run.seen = map[string]bool{}
			for _, id := range sess.Seen {
				run.seen[id] = true
			}
		}
		prompt = BuildPrompt(run, last)
		if attempt == 0 || !resumed {
			used.Fresh, used.FreshReason = !resumed, freshWhy
			used.SessionTurns, used.SessionChars = 0, 0
			if resumed {
				used.SessionTurns, used.SessionChars = sess.Turns, sess.Chars
			}
			used.PromptChars = len(prompt.System) + len(prompt.User)
			used.Prompt = PromptParts(run, last, prompt)
		}
		job := newJob(runtime.Job{ID: run.ID, Model: run.Agent.Model, Effort: run.Agent.Effort, Access: run.access(),
			System: prompt.System, Prompt: prompt.User,
			WorkDir: ws.Dir, StartDir: run.startDir, Scratch: work, StateDir: stateDir,
			MCPURL: mcpURL, MCPSecret: run.bearer, CodexHome: codexHome, CodexEnvHome: codexEnvHome,
			Deny: ws.Deny, Outer: r.Outer != "", UnsandboxedShell: r.Policy.UnsandboxedShell, CodexNetwork: r.CodexNetwork, NetHosts: r.netHosts(run, rt),
			Home: r.homeDir(), Env: env, OpenCodePlugins: r.OpenCodePlugins})
		if run.compacts() {
			job.Compact = r.compactAt()
		}
		if r.Home != "" {
			job.Skills = filepath.Join(r.Home, ".claude", "skills")
		}
		if resumed {
			job.SessionID = sess.SessionID
		}
		inv, err := runtime.Build(rt, bin, job)
		if err != nil {
			return nil, err
		}
		if inv.LastMessage != "" {
			os.Remove(inv.LastMessage)
		}
		written := inv.Remove
		inv, cleanup, err := r.confine(run, rt, inv, ws, stateDir, codexHome, codexEnvHome)
		if err != nil {
			removeAll(written)
			return nil, fmt.Errorf("outer sandbox: %w", err)
		}
		stdout, stderr, liveUsage, runErr := r.runCLI(ctx, inv, env, run)
		cleanup()
		removeAll(written)
		res, err = runtime.Parse(rt, stdout, inv)
		u := res.Usage
		if u == nil && liveUsage != nil {
			u = liveUsage.Usage()
		} else if u != nil && liveUsage != nil {
			if lu := liveUsage.Usage(); lu != nil {
				u.Context = lu.Context
			}
		}
		if u != nil {
			switch rt {
			case cli.Codex:
				// exec resume prints the thread's running totals (0185).
				if job.SessionID != "" && !usage.CodexRunUsage(u, codexEnvHome, orStr(res.SessionID, job.SessionID)) {
					r.logf("run %s: Codex rollout for thread %s not found; usage is the thread's total so far", short(run.ID), orStr(res.SessionID, job.SessionID))
				}
				// The agent's sessions are in its own mirror.
				usage.CodexPriced(u, orStr(strings.TrimSpace(run.Agent.Model), usage.CodexSessionModel(codexEnvHome, res.SessionID)), codexHome, env, "")
			case cli.OpenCode:
				u.Model = strings.TrimSpace(run.Agent.Model)
				u.CostKind = usage.OpenCodeCostKind(u)
			}
			used.Add(u)
		}
		used.DurationMS = time.Since(cliStart).Milliseconds()
		if errors.Is(runErr, guard.ErrStalled) {
			return nil, runErr
		}
		if errors.Is(runErr, guard.ErrLooping) {
			// The session now holds the loop, and a resumed model tends to
			// repeat it: the next run starts a new one (0130).
			_ = r.state.Forget(agentKey, roomKey)
			r.logf("run %s: %v", short(run.ID), runErr)
			return nil, runErr
		}
		if ctx.Err() != nil {
			if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
				return nil, fmt.Errorf("timed out after %s", r.timeoutFor(run))
			}
			return nil, context.Cause(ctx)
		}
		if errors.Is(runErr, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%s timed out after %s", rt, r.timeoutFor(run))
		}
		if err == nil && res.Err == "" && runErr == nil {
			if rt == cli.Claude {
				r.auth.Clear()
			}
			break
		}
		if why := describe(runErr, err, res.Err, stderr); authretry.Failure(rt, why) {
			// A sign-in failure (0159) says nothing about the session or the
			// work: keep the session, pause and try again.
			ok, health := r.authWait(ctx, run, authTries, why)
			authTries++
			if ok {
				continue
			}
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			return nil, fmt.Errorf("Claude sign-in failed %d times over %s (%s): %s", authTries, authretry.TotalWait(authRetryWaits), health, why)
		}
		if resumed && attempt == 0 {
			// The saved session may be gone or broken: start a new one.
			r.logf("run %s: resuming session failed (%s); starting a new session", short(run.ID), describe(runErr, err, res.Err, stderr))
			_ = r.state.Forget(agentKey, roomKey)
			resumed, freshWhy = false, usage.FreshResumeError
			continue
		}
		return nil, fmt.Errorf("%s failed: %s", rt, describe(runErr, err, res.Err, stderr))
	}
	// The agent may have changed tasks during the turn: refresh the copy
	// for whoever looks at the folder before the next run.
	r.syncTasks(ctx, run, work)
	if res.SessionID != "" {
		next := Session{Runtime: rt, OpenCode: ocMajor, SessionID: res.SessionID, LastSeq: maxSeq, Fingerprint: fp, Workspace: in, Profile: run.Agent.ActiveProfileID, Turns: 1,
			Chars: len(prompt.System) + len(prompt.User) + len(res.Text)}
		if resumed {
			next.Turns, next.Chars, next.Seen = sess.Turns+1, sess.Chars+len(prompt.User)+len(res.Text), sess.Seen
		}
		next.Seen = addSeen(next.Seen, run)
		next.Context = used.Context
		next.Task = run.currentTask()
		// The mark stays with the session (0166).
		next.Untrusted = run.isUntrusted()
		if err := r.state.Put(agentKey, roomKey, next); err != nil {
			r.logf("run %s: saving session: %v", short(run.ID), err)
		}
	}
	out := &Output{Text: res.Text}
	if ob, err := openOutbox(outbox); err != nil {
		r.logf("run %s: the outbox: %v", short(run.ID), err)
	} else {
		out.dirs = append(out.dirs, ob)
		for _, n := range listFiles(ob, time.Time{}) {
			out.Files = append(out.Files, outFile{dir: ob, name: n, outbox: true})
		}
	}
	// Codex keeps its own copy of every generated image. Attach those only
	// when the agent did not curate an outbox, and never the same bytes twice.
	if rt == cli.Codex && res.SessionID != "" && len(out.Files) == 0 {
		if d, err := codexImages(codexhome.Mirror{Real: codexHome, Dir: codexEnvHome}, safeName(res.SessionID, "x")); err == nil {
			out.dirs = append(out.dirs, d)
			seen := map[[32]byte]bool{}
			for _, n := range listFiles(d, start) {
				f := outFile{dir: d, name: n}
				h, err := f.hash()
				if err != nil || seen[h] {
					continue
				}
				seen[h] = true
				out.Files = append(out.Files, f)
			}
		}
	}
	return out, nil
}

func describe(runErr, parseErr error, reported, stderr string) string {
	var parts []string
	if reported != "" {
		parts = append(parts, reported)
	}
	if runErr != nil {
		parts = append(parts, runErr.Error())
	}
	if parseErr != nil && reported == "" {
		parts = append(parts, parseErr.Error())
	}
	if s := strings.TrimSpace(stderr); s != "" && reported == "" {
		parts = append(parts, lastLines(s, 3))
	}
	if len(parts) == 0 {
		return "no answer"
	}
	return strings.Join(parts, ": ")
}

func lastLines(s string, n int) string {
	ls := strings.Split(s, "\n")
	if len(ls) > n {
		ls = ls[len(ls)-n:]
	}
	return strings.Join(ls, " / ")
}

const maxAttachments = 20

// tail keeps the last n bytes written.
type tail struct {
	n int
	b []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.n {
		t.b = t.b[len(t.b)-t.n:]
	}
	return len(p), nil
}

// runCLI runs the CLI until it exits, it stalls (no output and no
// report_progress for Stall), or Timeout, the backstop, passes.
func (r *Runner) runCLI(ctx context.Context, inv *runtime.Invocation, env []string, run *Run) (stdout []byte, stderr string, liveUsage *usage.ClaudeLive, err error) {
	timeout := r.timeoutFor(run)
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rctx, stop := context.WithCancelCause(tctx)
	defer stop(nil)
	if run.live == nil {
		run.live = guard.NewLiveness()
	}
	run.live.Touch()
	go guard.WatchStall(rctx, stop, run.live, r.stall())
	cmd := exec.CommandContext(rctx, inv.Bin, inv.Args...)
	cmd.Dir = inv.Dir
	cmd.Env = append(slices.Clone(env), inv.Env...)
	cmd.Env = append(cmd.Env,
		TokenEnv+"="+run.bearer,
		"AGORA_RUN_ID="+run.ID,
		"AGORA_ROOM="+run.roomRef(),
		"NO_COLOR=1",
	)
	if run.filesDir != "" {
		cmd.Env = append(cmd.Env, "AGORA_FILES_DIR="+run.filesDir)
	}
	out := guard.NewStreamSink(run.live, guard.KeepFor(run.Agent.Runtime), 64<<20)
	extractor := newStepExtractor(run.Agent.Runtime, run.startDir, run.ws, r.Home)
	if run.Agent.Runtime == cli.Claude {
		liveUsage = &usage.ClaudeLive{}
	}
	loop := newLoopGuard(run.Agent.Runtime)
	out.OnLine = func(line []byte) {
		if r.streamTap != nil {
			r.streamTap(line)
		}
		if err := loop.Feed(line); err != nil {
			stop(err)
		}
		if run.steps != nil {
			if st := extractor.Feed(line); len(st) > 0 {
				run.steps.Push(st...)
			}
		}
		if liveUsage != nil {
			liveUsage.Feed(line)
		}
	}
	errTail := &tail{n: 8 << 10}
	cmd.Stdout = out
	// Stderr shows progress too (a CLI's own log lines).
	cmd.Stderr = io.MultiWriter(errTail, touchWriter{run.live})
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killGroup(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Run()
	if cause := context.Cause(rctx); (errors.Is(cause, guard.ErrStalled) || errors.Is(cause, guard.ErrLooping)) && ctx.Err() == nil {
		err = cause
	} else if rctx.Err() != nil && ctx.Err() == nil {
		err = context.DeadlineExceeded
	}
	return out.Bytes(), string(errTail.b), liveUsage, err
}

// finishStopped finishes a run kolo stopped on a person's word (its
// terminal closed, 0179) as cancelled, with what it used.
func (r *Runner) finishStopped(ctx context.Context, run *Run, tag string) {
	u := run.usage
	body := map[string]any{"status": "cancelled"}
	if u != nil {
		if u.CostKind == "" {
			u.CostKind = usage.CostUnknown
		}
		body["usage"] = u
	}
	fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := r.Client.JSON(fctx, "POST", "/api/v1/runner/runs/"+client.Esc(run.ID)+"/finish", body, nil); err != nil {
		r.logf("%s: finishing the stopped run: %v", tag, err)
	}
}

// reportCancelledUsage sends any partial usage collected before the CLI
// was stopped so Agora records what a cancelled run spent (0101).
func (r *Runner) reportCancelledUsage(ctx context.Context, run *Run, tag string) {
	u := run.usage
	if u == nil || (u.Tokens() == 0 && u.CostUSD == nil && u.PromptChars == 0) {
		return
	}
	if u.CostKind == "" {
		u.CostKind = usage.CostUnknown
	}
	uctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := r.Client.JSON(uctx, "POST", "/api/v1/runner/runs/"+client.Esc(run.ID)+"/finish",
		map[string]any{"status": "cancelled", "usage": u}, nil)
	if err != nil {
		r.logf("%s: recording cancelled usage: %v", tag, err)
	}
}

// touchWriter counts writes as progress.
type touchWriter struct{ l *guard.Liveness }

func (t touchWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		t.l.Touch()
	}
	return len(p), nil
}

// deliver posts the reply (or an error note) with the run token and
// finishes the run with the runner key.
func (r *Runner) deliver(ctx context.Context, run *Run, tag string, out *Output, runErr error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	defer out.close()
	rc := client.New(r.Client.BaseURL, run.Token)
	rc.HTTP = r.Client.HTTP
	room := run.roomRef()

	post := func(body string, ids []string) (string, error) {
		in := map[string]any{"body": body, "attachments": ids}
		if run.ThreadID != nil && *run.ThreadID != "" {
			in["thread_id"] = *run.ThreadID
		}
		var resp struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
			ID string `json:"id"`
		}
		// A 502/503/504 or a refused connection means the post never reached
		// Agora, so trying again cannot post twice.
		err := retry(ctx, func() error {
			_, err := rc.JSON(ctx, "POST", "/api/v1/rooms/"+client.Esc(room)+"/messages", in, &resp)
			return err
		})
		if err != nil {
			return "", err
		}
		return orStr(resp.Message.ID, resp.ID), nil
	}
	finish := func(status, errMsg, replyID string) {
		// Before the run is finished, while its token can post.
		r.sayRepos(run, func(body string) error { _, err := post(body, nil); return err })
		in := map[string]any{"status": status}
		if u := run.usage; u != nil && (u.Tokens() > 0 || u.CostUSD != nil || u.PromptChars > 0) {
			if u.CostKind == "" {
				u.CostKind = usage.CostUnknown
			}
			in["usage"] = u
		}
		if errMsg != "" {
			in["error"] = truncate(errMsg, 2000)
		}
		if replyID != "" {
			in["reply_message_id"] = replyID
		}
		err := retry(ctx, func() error {
			_, err := r.Client.JSON(ctx, "POST", "/api/v1/runner/runs/"+client.Esc(run.ID)+"/finish", in, nil)
			return err
		})
		if err != nil {
			// If Stop raced with normal finish (409), still record the run's
			// usage on the cancelled run (0101).
			if client.IsStatus(err, http.StatusConflict) && status != "cancelled" {
				r.reportCancelledUsage(ctx, run, tag)
				return
			}
			r.logf("%s: finish: %v", tag, err)
		}
	}
	fail := func(err error) {
		msg, kinds := Redact(err.Error())
		if len(kinds) > 0 {
			r.logf("%s: redacted %s from the error", tag, strings.Join(kinds, ", "))
		}
		r.logf("%s: failed: %s", tag, truncate(msg, 500))
		if _, perr := post("⚠️ run failed: "+truncate(oneLine(msg), 300), nil); perr != nil {
			r.logf("%s: posting the error: %v", tag, perr)
		}
		finish("failed", msg, "")
	}
	if runErr != nil {
		fail(runErr)
		return
	}
	reply, kinds := Redact(FinalReply(out.Text))
	if len(kinds) > 0 {
		r.logf("%s: redacted %s from the reply", tag, strings.Join(kinds, ", "))
	}
	var ids []string
	var uploaded []outFile
	var notes []string
	var blocked []outFile
	n := 0
	var denied confine.Globs
	if run.ws != nil {
		denied = basenamePatterns(run.ws.Deny)
	}
	for _, f := range out.Files {
		if BlockedFile(f.name) || denied.Match("/"+f.name) {
			r.logf("%s: not uploading %s: the name looks like a secrets file", tag, f.name)
			notes = append(notes, fmt.Sprintf("(not attached: %s looks like a secrets file)", f.name))
			blocked = append(blocked, f)
			continue
		}
		if n >= maxAttachments {
			notes = append(notes, fmt.Sprintf("(%d more files not attached)", len(out.Files)-n))
			break
		}
		n++
		as, kinds, err := uploadOut(ctx, rc, room, f)
		if len(kinds) > 0 && err == nil {
			r.logf("%s: redacted %s from %s before uploading", tag, strings.Join(kinds, ", "), f.name)
		}
		if err != nil {
			r.logf("%s: uploading %s: %v", tag, f.name, err)
			notes = append(notes, fmt.Sprintf("(could not attach %s: %s)", f.name, truncate(err.Error(), 200)))
			continue
		}
		ids = append(ids, as.ID)
		uploaded = append(uploaded, f)
	}
	if len(notes) > 0 && (reply != "" || len(ids) > 0) {
		reply = strings.TrimSpace(reply + "\n\n" + strings.Join(notes, "\n"))
	}
	if reply == "" && len(ids) == 0 {
		r.logf("%s: nothing to post (NO_REPLY)", tag)
		finish("done", "", "")
		return
	}
	// An agent that already answered with Agora's post tool would otherwise
	// be posted twice: its final text is usually the same answer, or a note
	// that it posted. Files still go out, with the text.
	if len(ids) == 0 {
		if posted := r.postedDuring(ctx, rc, run); posted != "" {
			r.logf("%s: already posted during the run; not posting the final text", tag)
			finish("done", "", posted)
			return
		}
	}
	id, err := post(reply, ids)
	if err != nil {
		fail(fmt.Errorf("posting the reply: %w", err))
		return
	}
	// Uploaded files go to outbox/sent, so they are not attached again.
	moveAside(uploaded, "sent")
	moveAside(blocked, "blocked")
	r.logf("%s: replied (%d attachments)", tag, len(ids))
	finish("done", "", id)
}

// lastSeq is the room's latest message seq when the run starts (0 when it
// cannot be read), so postedDuring can tell the agent's new messages from
// older ones by the server's own numbering rather than by clocks.
func (r *Runner) lastSeq(ctx context.Context, run *Run) int64 {
	rc := client.New(r.Client.BaseURL, run.Token)
	rc.HTTP = r.Client.HTTP
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var resp struct {
		LastSeq int64 `json:"last_seq"`
	}
	if _, err := rc.JSON(ctx, "GET", "/api/v1/rooms/"+client.Esc(run.roomRef())+"/messages?limit=1", nil, &resp); err != nil {
		return 0
	}
	return resp.LastSeq
}

// postedDuring returns the id of the latest message the agent itself posted
// in the run's room (top level, and the run's thread) since the run started,
// task announcements aside, or "" when there is none or it cannot tell.
func (r *Runner) postedDuring(ctx context.Context, rc *client.Client, run *Run) string {
	if run.baseSeq <= 0 || run.Agent.ID == "" {
		return ""
	}
	paths := []string{"?since=" + strconv.FormatInt(run.baseSeq, 10) + "&limit=100"}
	if run.ThreadID != nil && *run.ThreadID != "" {
		paths = append(paths, paths[0]+"&thread="+url.QueryEscape(*run.ThreadID))
	}
	var last client.Message
	for _, q := range paths {
		var resp struct {
			Messages []client.Message `json:"messages"`
		}
		if _, err := rc.JSON(ctx, "GET", "/api/v1/rooms/"+client.Esc(run.roomRef())+"/messages"+q, nil, &resp); err != nil {
			return ""
		}
		for _, m := range resp.Messages {
			if m.Author.ID == run.Agent.ID && !m.Deleted && len(m.Task) == 0 && m.Seq > last.Seq {
				last = m
			}
		}
	}
	return last.ID
}

// looksText reports whether b starts as UTF-8 text without NUL bytes.
func looksText(b []byte) bool {
	head := b
	if len(head) > 8192 {
		head = head[:8192]
	}
	for i := 0; i < len(head); {
		c, size := utf8.DecodeRune(head[i:])
		if c == 0 {
			return false
		}
		if c == utf8.RuneError && size == 1 {
			// A rune cut off by the 8 KiB window is fine.
			return len(head) < len(b) && len(head)-i < utf8.UTFMax
		}
		i += size
	}
	return true
}

// sessionWorkspace is agentWorkspace for Session.Workspace. (A task's worktree
// isn't in it: one session can span tasks.)
func (r *Runner) sessionWorkspace(handle string) string {
	if d := r.agentWorkspace(handle); d != "" {
		return realPath(d)
	}
	return "none"
}

// workspace decides where a run's CLI works.
func (r *Runner) workspace(run *Run, scratch, outbox string) *Workspace {
	dir := r.agentWorkspace(run.Agent.Handle)
	ws := &Workspace{Dir: scratch, Scratch: scratch, Outbox: outbox}
	if dir != "" {
		ws.Dir, ws.Shared = dir, true
	}
	ws.Deny = confine.DenyPatterns(ws.Dir, r.Home, append(confine.DefaultWorkspaceDeny(), r.WorkspaceDeny...))
	ws.Allow = confine.DenyPatterns(ws.Dir, r.Home, r.WorkspaceAllow)
	return ws
}

// netHosts are the hosts a run may reach: its provider, the Agora server,
// git hosts for agents with a shell, and --allow-host. Full access, and
// Codex with --codex-network, may reach any host.
func (r *Runner) netHosts(run *Run, rt string) []string {
	access := run.access()
	if access == AccessFull || (rt == cli.Codex && r.CodexNetwork) {
		return []string{"*"}
	}
	hosts := confine.ProviderHosts(rt)
	if u, err := url.Parse(r.Client.BaseURL); err == nil && u.Hostname() != "" {
		hosts = append(hosts, u.Hostname())
	}
	if access == AccessWorkspace && rt != cli.Codex {
		hosts = append(hosts, confine.GitHosts()...)
	}
	return append(append(append(hosts, r.AllowHosts...), r.presetHosts(run)...), r.capabilityHosts(run)...)
}

// untrustedHosts are what a run may still reach once it has read a
// connected server's content (0138): its model provider and Agora.
func (r *Runner) untrustedHosts(rt string) []string {
	hosts := confine.ProviderHosts(rt)
	if u, err := url.Parse(r.Client.BaseURL); err == nil && u.Hostname() != "" {
		hosts = append(hosts, u.Hostname())
	}
	return hosts
}

// removeAll removes the files an invocation wrote outside its state folder.
func removeAll(files []string) {
	for _, f := range files {
		os.Remove(f)
	}
}

// confine wraps an invocation in the outer sandbox and starts the run's
// network proxy. cleanup stops the proxy.
func (r *Runner) confine(run *Run, rt string, inv *runtime.Invocation, ws *Workspace, stateDir, codexHome, codexEnvHome string) (*runtime.Invocation, func(), error) {
	sb := r.sandbox(run, rt, ws, stateDir, codexHome, codexEnvHome)
	if sb == nil {
		return inv, func() {}, nil
	}
	run.vm.setTemp(sb)
	sb.Narrow = run.isUntrusted
	sb.Ports = append(sb.Ports, run.ports...)
	sb.Logf = func(f string, a ...any) { r.logf("run %s: "+f, append([]any{short(run.ID)}, a...)...) }
	cmd, cleanup, err := sb.Confine(&inv.Command)
	if err != nil {
		return nil, nil, err
	}
	out := *inv
	out.Command = *cmd
	return &out, cleanup, nil
}

// sandbox is a run's outer sandbox (nil without one), for a one-shot run
// (confine) and a live process alike. Its paths and hosts are fixed for the
// process's life.
func (r *Runner) sandbox(run *Run, rt string, ws *Workspace, stateDir, codexHome, codexEnvHome string) *confine.Sandbox {
	if r.Outer == "" {
		return nil
	}
	return NewSandbox(confine.Sandbox{Mech: r.Outer, Runtime: rt, Home: r.Home, Work: ws.Dir, Scratch: ws.Scratch, State: stateDir,
		Prebuilt: r.runJail(run, rt, ws, stateDir, codexHome, codexEnvHome),
		Hosts:    r.netHosts(run, rt), NarrowHosts: r.untrustedHosts(rt)})
}

// runJail is a run's file policy in the outer sandbox.
func (r *Runner) runJail(run *Run, rt string, ws *Workspace, stateDir, codexHome, codexEnvHome string) *confine.Jail {
	j := r.jail(rt, ws, stateDir, codexHome)
	j.Temp = confine.TempPath(r.Home)
	if codexEnvHome != "" && codexEnvHome != codexHome {
		j.RW = append(j.RW, codexEnvHome)
	}
	if r.keychainFor(run, rt, r.netHosts(run, rt)) {
		j.ROFiles = append(j.ROFiles, confine.LoginKeychain(r.Home))
	}
	if run.access() == AccessFull || !ws.Shared {
		j.NoWrite = nil
	}
	r.presetJail(run, j, ws.Scratch)
	r.capabilityJail(run, j)
	r.brokerJail(j, ws)
	if run.pgClosed {
		closePostgres(j)
	}
	j.Checkouts = r.ownerCheckouts(run, ws)
	if run.worktree != "" {
		// The worktree shares the checkout's objects (alternates).
		if checkout := r.OwnerCheckout(run.Agent.Handle, run.Pipeline.Repo.Remote); checkout != "" {
			if objects, err := gitstatus.Objects(checkout); err == nil {
				j.RO = append(j.RO, objects)
			}
		}
	}
	return j
}

// ownerCheckouts are the owner's checkouts a run must not change (0116):
// the agent's checkout of the room's repository, and the --repo-path and every
// agent's --repo-path-for checkouts, those of them inside a shared workspace. One
// outside it is not writable to the run anyway, and left alone.
func (r *Runner) ownerCheckouts(run *Run, ws *Workspace) []string {
	if !ws.Shared {
		return nil
	}
	cands := []string{run.repoDir}
	for _, d := range r.RepoPaths {
		cands = append(cands, d)
	}
	for _, m := range r.RepoPathsFor { // other agents' too
		for _, d := range m {
			cands = append(cands, d)
		}
	}
	root := realPath(ws.Dir)
	if root == "" {
		root = ws.Dir
	}
	var out []string
	for _, d := range cands {
		if d = confine.ExpandHome(d, r.Home); d == "" {
			continue
		}
		d = realPath(d)
		if d == "" || d == root || !within(d, root) || slices.Contains(out, d) {
			continue
		}
		// The room's project folder, and checkouts inside it, are the
		// run's to work in (0128).
		if p := run.projectDir; p != "" && (d == p || within(d, p)) {
			continue
		}
		out = append(out, d)
	}
	slices.Sort(out)
	return out
}

// keychainFor reports whether a run may read the login Keychain file:
// Claude Code needs it to sign in (unless CLAUDE_CODE_OAUTH_TOKEN or
// ANTHROPIC_API_KEY is set), and git needs it to push over HTTPS. A shell
// in such a run can ask the Keychain for what the security tool and git's
// credential helper may read; see docs/kolo.md.
func (r *Runner) keychainFor(run *Run, rt string, hosts []string) bool {
	if rt == cli.Claude {
		token := false
		for _, kv := range r.Environ {
			if strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") || strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") {
				token = len(kv) > strings.Index(kv, "=")+1
			}
		}
		if !token {
			return true
		}
	}
	if run.access() == AccessChat {
		return false
	}
	return slices.Contains(hosts, "*") || slices.Contains(hosts, "github.com")
}

// jail is the outer sandbox's file policy for a run.
func (r *Runner) jail(rt string, ws *Workspace, stateDir, codexHome string) *confine.Jail {
	j := NewSandbox(confine.Sandbox{Runtime: rt, Home: r.Home, CodexHome: codexHome, Work: ws.Dir, Scratch: ws.Scratch, State: stateDir,
		Shared: true, Deny: ws.Deny, Allow: ws.Allow, Environ: r.environ()}).Jail()
	j.RO = append(j.RO, r.SandboxRead...)
	j.RW = append(j.RW, r.SandboxWrite...)
	if r.GrantsPath != "" {
		// kolo's configuration folder, wherever XDG_CONFIG_HOME puts it:
		// keys, grants and approvals.
		j.Hide = append(j.Hide, filepath.Dir(r.GrantsPath))
	}
	return j
}

// describeSandbox logs the workspace, deny list and sandbox at start, and
// scans each workspace for secret-looking files the deny list misses.
func (r *Runner) describeSandbox() {
	switch r.Outer {
	case "seatbelt":
		r.logf("outer sandbox: Seatbelt (sandbox-exec): your home folder, other disks and everything but system folders are closed to agents, except their workspace, scratch and CLI state (open a path with --sandbox-read or --sandbox-write); network only through the runner's allow-list proxy")
	case "bwrap":
		r.logf("outer sandbox: bubblewrap: your home folder, other disks and everything but system folders are hidden from agents, except their workspace, scratch and CLI state (open a path with --sandbox-read or --sandbox-write; no network filtering on Linux)")
	default:
		r.logf("WARNING: no outer sandbox (--outer-sandbox=false): agents are confined only by their CLI's own sandbox, and Codex can read your home folder")
	}
	if r.Outer != "" && r.postgresOpen() {
		r.logf("WARNING: %s: %s. %s", PostgresTrustWarning, PostgresTrustFix, PostgresClosedNote)
	}
	r.CheckGrants()
	dirs := map[string]bool{}
	if r.Workspace != "" {
		dirs[r.Workspace] = true
		r.logf("workspace: %s (agents work here; their outbox and notes stay in %s)", r.Workspace, r.Dir)
	}
	var hs []string
	for h, d := range r.WorkspaceFor {
		hs = append(hs, "@"+h+"="+d)
		dirs[d] = true
	}
	sort.Strings(hs)
	if len(hs) > 0 {
		r.logf("workspace for %s", strings.Join(hs, ", "))
	}
	if len(dirs) == 0 {
		r.logf("workspace: none (each agent works in its private directory under %s; --workspace ~/Developer shares your projects)", r.Dir)
	}
	var shown, exts []string
	for _, g := range confine.DefaultWorkspaceDeny() {
		if ext, ok := strings.CutPrefix(g, "**/credentials*."); ok {
			exts = append(exts, ext)
		} else if !strings.HasPrefix(g, "**/secrets*.") {
			shown = append(shown, g)
		}
	}
	shown = append(shown, "**/{credentials,secrets}*.{"+strings.Join(exts, ",")+"}")
	r.logf("denied in workspaces (read, write and upload): %s", strings.Join(append(shown, r.WorkspaceDeny...), " "))
	r.logf("write-protected in shared workspaces: %s", strings.Join(WriteProtected(), " "))
	if r.CodexNetwork {
		r.logf("--codex-network: Codex agents may reach any host")
	}
	var ds []string
	for d := range dirs {
		ds = append(ds, d)
	}
	sort.Strings(ds)
	for _, d := range ds {
		deny := confine.DenyPatterns(d, r.Home, append(confine.DefaultWorkspaceDeny(), r.WorkspaceDeny...))
		res := ScanWorkspace(d, deny, 6, 50000, 3*time.Second)
		more := ""
		if res.Truncated {
			more = " (scan stopped early; there may be more)"
		}
		if len(r.WorkspaceAllow) > 0 {
			allow := confine.NewGlobs(confine.DenyPatterns(d, r.Home, r.WorkspaceAllow))
			var denied, opened []string
			for _, f := range res.Denied {
				if allow.Match(f) {
					opened = append(opened, f)
				} else {
					denied = append(denied, f)
				}
			}
			res.Denied = denied
			if len(opened) > 0 {
				r.logf("%s: %d secret-looking files readable by agents under --workspace-allow %s (still never uploaded): %s", d, len(opened), strings.Join(r.WorkspaceAllow, " "), listShort(opened, d, 8))
			}
		}
		if len(res.Denied) > 0 {
			r.logf("%s: %d secret-looking files, denied to agents%s: %s", d, len(res.Denied), more, listShort(res.Denied, d, 8))
		}
		if len(res.Uncovered) > 0 {
			r.logf("WARNING: %s: %d secret-looking files NOT on the deny list%s: %s; add --workspace-deny for them", d, len(res.Uncovered), more, listShort(res.Uncovered, d, 8))
		}
		if len(res.Denied) == 0 && len(res.Uncovered) == 0 {
			r.logf("%s: no secret-looking files found%s", d, more)
		}
	}
}

func listShort(paths []string, base string, n int) string {
	var out []string
	for i, p := range paths {
		if i == n {
			out = append(out, fmt.Sprintf("and %d more", len(paths)-n))
			break
		}
		if rel, err := filepath.Rel(base, p); err == nil {
			p = rel
		}
		out = append(out, p)
	}
	return strings.Join(out, ", ")
}

// Defaults for kolo runner's --session-turns and --session-chars.
const (
	DefaultSessionTurns   = 20
	DefaultSessionChars   = 200000
	DefaultSessionContext = 100000
)

// CompactTurns is how many times --session-turns a compacting session
// (a coder's queue, a reviewer's room; 0175) may run before starting over.
const CompactTurns = 5

// compactAt is the context, in tokens, at which a compacting session
// compacts (0175): --session-context, at least runtime.MinCompact; 0 (no limit
// set) leaves it to the CLI ("auto").
func (r *Runner) compactAt() int64 {
	if r.SessionContext <= 0 {
		return -1
	}
	return max(r.SessionContext, runtime.MinCompact)
}

// sessionFull says why a saved session should not be resumed: it reached
// the runner's turn or size limit. "" means resume it. A compacting
// session (compacts) bounds its own context, so only its turns count, at
// CompactTurns times the limit.
func (r *Runner) sessionFull(s Session, compacts bool) string {
	turns := r.SessionTurns
	if compacts {
		turns *= CompactTurns
	}
	switch {
	case turns > 0 && s.Turns >= turns:
		return fmt.Sprintf("has had %d turns (the limit is %d)", s.Turns, turns)
	case compacts:
	case r.SessionChars > 0 && s.Chars >= r.SessionChars:
		return fmt.Sprintf("has reached %d characters of prompts and replies (the limit is %d)", s.Chars, r.SessionChars)
	case r.SessionContext > 0 && s.Context >= r.SessionContext:
		return fmt.Sprintf("holds %d tokens of context (the limit is %d)", s.Context, r.SessionContext)
	}
	return ""
}

// maxSeen bounds the message ids a session remembers quoting.
const maxSeen = 2000

// addSeen records the messages a run quoted (or that the session already
// had) as seen by its session, keeping the newest maxSeen.
func addSeen(seen []string, run *Run) []string {
	have := map[string]bool{}
	for _, id := range seen {
		have[id] = true
	}
	out := append([]string(nil), seen...)
	add := func(id string) {
		if id != "" && !have[id] {
			have[id] = true
			out = append(out, id)
		}
	}
	for _, m := range run.Context {
		add(m.ID)
	}
	add(run.Trigger.ID)
	if len(out) > maxSeen {
		out = out[len(out)-maxSeen:]
	}
	return out
}

// profileSwitched reports whether the agent's active profile differs from
// the one the session was started with. Sessions saved before profiles
// (or from servers without them) carry none and are kept.
func profileSwitched(s Session, run *Run) bool {
	return s.Profile != "" && run.Agent.ActiveProfileID != "" && s.Profile != run.Agent.ActiveProfileID
}

// openCodeMajor is OpenCode version v as Session.OpenCode has it: the major
// version from 2 on, else 0.
func openCodeMajor(v string) int {
	major, _, _ := strings.Cut(v, ".")
	if n, _ := strconv.Atoi(major); n > 1 {
		return n
	}
	return 0
}

// sessionFingerprint hashes what a session's behaviour depends on:
// instructions, owner, the security rules, who is asking, model, effort and
// access. (Paths are left out: the same directory can be spelled two ways.)
func sessionFingerprint(run *Run) string {
	h := sha256.New()
	who := "owner"
	if !run.FromOwner() {
		who = requesterNote(run)
	}
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s", run.Agent.Instructions, run.Agent.Owner.ID+"/"+run.Agent.Owner.Handle,
		security, who, run.Agent.Model, run.Agent.Effort, run.access(), run.Agent.Runtime)
	if run.startDir != "" {
		// A CLI's sessions belong to the directory it started in (0098).
		fmt.Fprintf(h, "\x00start=%s", run.startDir)
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

// chatStartDir is the checkout a run's CLI starts in a worktree of, when
// that isn't its workspace (0098, 0116): the agent's checkout of the
// room's repository, when the runner found one inside the workspace, so
// the CLI loads the repository's AGENTS.md or CLAUDE.md. A task worktree
// run already starts in its worktree. "" starts in the workspace.
func chatStartDir(run *Run, ws string) string {
	if run.worktree != "" || run.projectDir != "" || run.repoDir == "" || ws == "" {
		return ""
	}
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return filepath.Clean(p)
	}
	dir, root := real(run.repoDir), real(ws)
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return ""
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

// projectDir is the room's project folder a run starts and works in
// (0128), or "" with why not ("" for both when the room has none). The
// runner keeps its sandbox: the folder must be inside the agent's
// workspace on this computer, so a room's setting never opens another
// folder. Chat-access runs and pipeline task worktrees don't use it.
func (r *Runner) projectDir(run *Run, ws *Workspace) (string, string) {
	p := strings.TrimSpace(run.Room.ProjectPath)
	switch {
	case p == "":
		return "", ""
	case run.worktree != "":
		return "", "" // a pipeline coder works in its task's worktree
	case run.access() == AccessChat:
		return "", "@" + run.Agent.Handle + " has chat access, which has no folder"
	case ws == nil || !ws.Shared:
		return "", "this runner has no --workspace for @" + run.Agent.Handle
	}
	dir := realPath(confine.ExpandHome(p, r.Home))
	if dir == "" {
		return "", "it isn't on this computer"
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", "it isn't a folder on this computer"
	}
	root := realPath(ws.Dir)
	if root == "" || (dir != root && !within(dir, root)) {
		return "", "it is outside @" + run.Agent.Handle + "'s workspace " + ws.Dir
	}
	return dir, ""
}
