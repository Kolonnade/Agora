package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Kolonnade/Agora/internal/agentrisk"
	"github.com/jackc/pgx/v5"
)

// The agents activity page (0038): for each agent a person can see, whether
// it is running now, waiting in the queue (and why), or idle, and how full
// each of their runners is.

// Agent activity states. Someone else's shared agent is only ever
// ActivityBusy or ActivityIdle.
const (
	ActivityRunning  = "running"
	ActivityQueued   = "queued"
	ActivityIdle     = "idle"
	ActivityDisabled = "disabled"
	ActivityOffline  = "offline"
	ActivityBusy     = "busy"
)

// Why a queued run is waiting.
const (
	WaitNoSlot    = "no_slot"    // every runner that can run it is at its --concurrency
	WaitAgentBusy = "agent_busy" // the agent is running another run (one at a time)
	WaitNoRunner  = "no_runner"  // no runner online for the agent's runtime
	WaitDisabled  = "disabled"   // the agent is disabled
	WaitClaiming  = "claiming"   // a runner has a free slot and claims it within seconds
)

// Activity is the agents activity page's data.
type Activity struct {
	Runners []RunnerActivity `json:"runners"`
	Agents  []AgentActivity  `json:"agents"`
	// Counts are of the caller's own agents by state.
	Counts ActivityCounts `json:"counts"`
	// Recent are the caller's own agents' latest finished runs, newest
	// first, each with its usage (0097).
	Recent []ActivityRun `json:"recent"`
}

// ActivityCounts counts the caller's agents by state.
type ActivityCounts struct {
	Running  int `json:"running"`
	Queued   int `json:"queued"`
	Idle     int `json:"idle"`
	Offline  int `json:"offline"`
	Disabled int `json:"disabled"`
}

// RunnerActivity is one of the caller's runners and how full it is.
type RunnerActivity struct {
	KeyID   string    `json:"key_id"`
	Name    string    `json:"name"`
	Online  bool      `json:"online"`
	SeenAt  time.Time `json:"seen_at"`
	Version string    `json:"version"`
	// Concurrency is the runner's cap (0: a kolo too old to report it).
	// Running counts the runs in progress on its key, a draining worker's
	// included: they count against the cap during a reload.
	Concurrency int            `json:"concurrency"`
	Running     int            `json:"running"`
	Workers     []RunnerWorker `json:"workers"`
	runtimes    map[string]bool
}

// Full reports whether the runner has no free slot.
func (r RunnerActivity) Full() bool { return r.Concurrency > 0 && r.Running >= r.Concurrency }

// AgentActivity is one agent's state.
type AgentActivity struct {
	ID     string     `json:"id"`
	Handle string     `json:"handle"`
	Name   string     `json:"name"`
	Avatar string     `json:"avatar"`
	Owner  AgentOwner `json:"owner"`
	// Mine is set for the caller's own agents (or their owner's, for an
	// agent). Only those show runs, rooms and runners.
	Mine   bool   `json:"mine"`
	Shared bool   `json:"shared"`
	Status string `json:"status"`
	State  string `json:"state"`
	// Runner is whether a runner for the agent's runtime is online.
	Runner *AgentRunner `json:"runner,omitempty"`
	// Running is the run in progress; Queued the runs waiting, oldest
	// first; Last the last finished run.
	Running *ActivityRun  `json:"running,omitempty"`
	Queued  []ActivityRun `json:"queued,omitempty"`
	Last    *ActivityRun  `json:"last,omitempty"`
	// Held are the wakes a team instruction's pause holds back for the
	// agent (0048): they start when it is lifted.
	Held []HeldActivity `json:"held,omitempty"`
	// BusyIn is, for someone else's busy agent, the room it is busy in when
	// the caller is a member there.
	BusyIn *ActivityRoom `json:"busy_in,omitempty"`
	// Warnings are the risky setups of the caller's own full-access agent
	// (0107), dismissed ones included and marked.
	Warnings []agentrisk.Warning `json:"warnings,omitempty"`
}

// ActivityRoom is the room a run is in.
type ActivityRoom struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// ActivityRun is a run on the activity page.
type ActivityRun struct {
	ID string `json:"id"`
	// Agent is the run's agent's handle (in Recent).
	Agent     string       `json:"agent,omitempty"`
	Status    string       `json:"status"`
	Reason    string       `json:"reason"`
	Room      ActivityRoom `json:"room"`
	MessageID *string      `json:"message_id"`
	ThreadID  *string      `json:"thread_id"`
	CreatedAt time.Time    `json:"created_at"`
	StartedAt *time.Time   `json:"started_at,omitempty"`
	// FinishedAt and Result are set for a finished run: done, NO_REPLY
	// (done without a reply), failed or cancelled.
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Result     string     `json:"result,omitempty"`
	Error      string     `json:"error,omitempty"`
	// Runner names the runner running it, and Worker the worker process
	// when the runner reported it.
	Runner      string        `json:"runner,omitempty"`
	RunnerKeyID string        `json:"runner_key_id,omitempty"`
	Worker      *RunnerWorker `json:"worker,omitempty"`
	// Waiting says why a queued run has not started (Wait*).
	Waiting string `json:"waiting,omitempty"`
	// NextStep, EndAction, EndReason and EndBy are a task run's next step
	// and what the server did when it ended (0060).
	NextStep  string `json:"next_step,omitempty"`
	EndAction string `json:"end_action,omitempty"`
	EndReason string `json:"end_reason,omitempty"`
	EndBy     string `json:"end_by,omitempty"`
	// Progress is a running run's last report_progress (0064), nil when
	// it has not reported.
	Progress *RunProgress `json:"progress,omitempty"`
	// Usage is a finished run's usage (0097), for the agent's owner.
	Usage *RunUsage `json:"usage,omitempty"`

	agentID  string
	member   bool // the viewer is a member of the room
	hasReply bool
}

const activityRunCols = `x.id, x.agent_id, x.status, x.reason, r.id, r.slug, r.name, x.message_id, x.thread_id, x.created_at, x.started_at,
	x.finished_at, x.error, x.reply_message_id IS NOT NULL, COALESCE(x.runner_key_id::text, ''),
	COALESCE(CASE WHEN u.name <> '' THEN u.name ELSE u.hostname END, ''),
	EXISTS (SELECT 1 FROM room_members rm WHERE rm.room_id = x.room_id AND rm.member_id = $2),
	x.next_step, x.end_action, x.end_reason, x.end_by,
	x.progress_at, x.progress_doing, x.progress_eta_at, x.progress_percent, ` + usageCols

const activityRunFrom = ` FROM agent_runs x JOIN rooms r ON r.id = x.room_id LEFT JOIN runners u ON u.key_id = x.runner_key_id`

func (s *Store) activityRuns(ctx context.Context, query string, args ...any) ([]ActivityRun, error) {
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ActivityRun, error) {
		var x ActivityRun
		var pAt, pETA *time.Time
		var pDoing string
		var pPct *int
		var us usageScan
		err := r.Scan(append([]any{&x.ID, &x.agentID, &x.Status, &x.Reason, &x.Room.ID, &x.Room.Slug, &x.Room.Name, &x.MessageID, &x.ThreadID, &x.CreatedAt,
			&x.StartedAt, &x.FinishedAt, &x.Error, &x.hasReply, &x.RunnerKeyID, &x.Runner, &x.member,
			&x.NextStep, &x.EndAction, &x.EndReason, &x.EndBy, &pAt, &pDoing, &pETA, &pPct}, us.dest()...)...)
		x.Usage = us.usage()
		if x.Status == "running" {
			x.Progress = progressOf(pAt, pDoing, pETA, pPct)
		}
		return x, err
	})
}

// AgentActivity reports what agents (from ListAgents, as the caller may see
// them) are doing, for viewerID: the caller, or an agent's owner. The
// viewer's own agents show their runs; anyone else's show only busy or
// idle, and the room only when the viewer is a member of it.
func (s *Store) AgentActivity(ctx context.Context, viewerID string, agents []Agent) (Activity, error) {
	out := Activity{Runners: []RunnerActivity{}, Agents: []AgentActivity{}, Recent: []ActivityRun{}}
	runners, err := s.Runners(ctx, viewerID)
	if err != nil {
		return out, err
	}
	keys := make([]string, 0, len(runners))
	for _, u := range runners {
		ra := RunnerActivity{KeyID: u.KeyID, Name: u.Name, Online: u.Online, SeenAt: u.SeenAt, Version: u.Version,
			Concurrency: u.Concurrency, Workers: u.Workers, runtimes: map[string]bool{}}
		if ra.Name == "" {
			ra.Name = u.Hostname
		}
		if !u.Online {
			// What an offline runner last said about its workers is stale.
			ra.Workers = []RunnerWorker{}
		}
		var rts map[string]json.RawMessage
		if json.Unmarshal(u.Runtimes, &rts) == nil {
			for k := range rts {
				ra.runtimes[k] = true
			}
		}
		out.Runners = append(out.Runners, ra)
		keys = append(keys, u.KeyID)
	}
	if len(keys) > 0 {
		rows, err := s.Pool.Query(ctx, `SELECT runner_key_id::text, count(*) FROM agent_runs
			WHERE status = 'running' AND runner_key_id = ANY($1::uuid[]) GROUP BY runner_key_id`, keys)
		if err != nil {
			return out, err
		}
		running := map[string]int{}
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				rows.Close()
				return out, err
			}
			running[k] = n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return out, err
		}
		for i := range out.Runners {
			out.Runners[i].Running = running[out.Runners[i].KeyID]
		}
	}
	if len(agents) == 0 {
		return out, nil
	}

	ids := make([]string, len(agents))
	for i, a := range agents {
		ids[i] = a.ID
	}
	open, err := s.activityRuns(ctx, `SELECT `+activityRunCols+activityRunFrom+`
		WHERE x.agent_id = ANY($1::uuid[]) AND x.status IN ('queued', 'running') ORDER BY x.created_at`, ids, viewerID)
	if err != nil {
		return out, err
	}
	last, err := s.activityRuns(ctx, `SELECT DISTINCT ON (x.agent_id) `+activityRunCols+activityRunFrom+`
		WHERE x.agent_id = ANY($1::uuid[]) AND x.status IN ('done', 'failed', 'cancelled')
		ORDER BY x.agent_id, x.created_at DESC`, ids, viewerID)
	if err != nil {
		return out, err
	}
	held, err := s.heldByAgent(ctx, ids)
	if err != nil {
		return out, err
	}
	// The viewer's own agents' latest finished runs (0097).
	var mine []string
	handles := map[string]string{}
	for _, a := range agents {
		if a.Owner.ID == viewerID {
			mine = append(mine, a.ID)
			handles[a.ID] = a.Handle
		}
	}
	if len(mine) > 0 {
		recent, err := s.activityRuns(ctx, `SELECT `+activityRunCols+activityRunFrom+`
			WHERE x.agent_id = ANY($1::uuid[]) AND x.status IN ('done', 'failed', 'cancelled') AND x.finished_at IS NOT NULL
			ORDER BY x.finished_at DESC LIMIT 20`, mine, viewerID)
		if err != nil {
			return out, err
		}
		for _, x := range recent {
			x.Agent = handles[x.agentID]
			x.Result = runResult(x)
			out.Recent = append(out.Recent, x)
		}
	}
	openBy := map[string][]ActivityRun{}
	for _, x := range open {
		openBy[x.agentID] = append(openBy[x.agentID], x)
	}
	lastBy := map[string]ActivityRun{}
	for _, x := range last {
		x.Result = runResult(x)
		lastBy[x.agentID] = x
	}
	// Which worker holds each run in progress, from the runners' reports.
	workerOf := map[string]*RunnerWorker{}
	for i := range out.Runners {
		for j := range out.Runners[i].Workers {
			w := &out.Runners[i].Workers[j]
			for _, id := range w.Runs {
				workerOf[id] = w
			}
		}
	}

	for _, a := range agents {
		aa := AgentActivity{ID: a.ID, Handle: a.Handle, Name: a.Name, Avatar: a.Avatar, Owner: a.Owner, Mine: a.Owner.ID == viewerID,
			Shared: a.Shared, Status: a.Status}
		var running *ActivityRun
		var queued []ActivityRun
		for _, x := range openBy[a.ID] {
			if x.Status == "running" && running == nil {
				x := x
				if w := workerOf[x.ID]; w != nil {
					wc := *w
					wc.Runs = nil
					x.Worker = &wc
				}
				running = &x
			} else if x.Status == "queued" {
				queued = append(queued, x)
			}
		}
		if !aa.Mine {
			aa.State = ActivityIdle
			if running != nil || len(queued) > 0 {
				aa.State = ActivityBusy
				if running != nil && running.member {
					rm := running.Room
					aa.BusyIn = &rm
				}
			}
			out.Agents = append(out.Agents, aa)
			continue
		}
		runner := a.Runner
		aa.Runner = &runner
		for i := range queued {
			queued[i].Waiting = waitReason(a, running != nil, out.Runners)
		}
		aa.Running, aa.Queued, aa.Held = running, queued, held[a.ID]
		if l, ok := lastBy[a.ID]; ok {
			aa.Last = &l
		}
		switch {
		case a.Status != "" && a.Status != "active":
			aa.State = ActivityDisabled
			out.Counts.Disabled++
		case running != nil:
			aa.State = ActivityRunning
			out.Counts.Running++
		case len(queued) > 0:
			aa.State = ActivityQueued
			out.Counts.Queued++
		case !a.Runner.Online:
			aa.State = ActivityOffline
			out.Counts.Offline++
		default:
			aa.State = ActivityIdle
			out.Counts.Idle++
		}
		out.Agents = append(out.Agents, aa)
	}
	return out, nil
}

// runResult is a finished run's result: done, NO_REPLY (done without a
// reply), failed or cancelled.
func runResult(x ActivityRun) string {
	if x.Status == "done" && !x.hasReply {
		return "NO_REPLY"
	}
	return x.Status
}

// waitReason says why a queued run of a is waiting.
func waitReason(a Agent, busy bool, runners []RunnerActivity) string {
	switch {
	case a.Status != "" && a.Status != "active":
		return WaitDisabled
	case busy:
		return WaitAgentBusy
	case !a.Runner.Online:
		return WaitNoRunner
	}
	found := false
	for _, u := range runners {
		if !u.Online || !u.runtimes[a.Runtime] {
			continue
		}
		if a.PinKeyID != "" && u.KeyID != a.PinKeyID {
			continue // pinned to another runner (0067)
		}
		found = true
		if !u.Full() {
			return WaitClaiming
		}
	}
	if !found {
		return WaitNoRunner
	}
	return WaitNoSlot
}

// CancelRun cancels a queued or running run. A runner running it learns at
// its next step poll or run heartbeat and stops it. byMemberID is the
// member who stopped it ("" if unknown). A run that is no longer open is
// ErrConflict.
func (s *Store) CancelRun(ctx context.Context, runID, byMemberID, why string) (Run, error) {
	var out Run
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var tok *string
		err := tx.QueryRow(ctx, `UPDATE agent_runs SET status = 'cancelled', error = $2, cancelled_by = NULLIF($3, '')::uuid, finished_at = now(), lease_until = NULL
			WHERE id = $1 AND status IN ('queued', 'running') RETURNING token_key_id`, runID, why, byMemberID).Scan(&tok)
		if err == pgx.ErrNoRows {
			return ErrConflict
		}
		if err != nil {
			return notFound(err)
		}
		if tok != nil {
			if _, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, *tok); err != nil {
				return err
			}
		}
		if err := emitRun(ctx, tx, runID); err != nil {
			return err
		}
		out, err = scanRun(tx.QueryRow(ctx, `SELECT `+runCols+runFrom+` WHERE x.id = $1`, runID))
		return err
	})
	return out, err
}
