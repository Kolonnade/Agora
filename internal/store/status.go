package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// System status entries (0101): a separate room entry kind from messages.
// They have no author, never wake agents, never notify, never count as
// unread, and never appear in read_room, get_thread, search or agent
// context. They live in room_status_entries and are kept briefly for reload
// and reconnect.

// Status entry limits and retention.
const (
	MaxStatusSteps    = 30
	MaxStatusStepLen  = 160
	MaxStatusToolLen  = 40
	StatusRetention   = 24 * time.Hour
	MaxSettledPerRoom = 30
)

// StatusStep is one short, redacted step reported by kolo while a run works.
type StatusStep struct {
	Text string    `json:"text"`
	Tool string    `json:"tool,omitempty"`
	At   time.Time `json:"at"`
}

// StatusSubject is the member (agent) a status entry is about — its subject,
// never its author.
type StatusSubject struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
}

// StatusActor is the member who acted on the status (for example, who
// stopped a run).
type StatusActor struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

// StatusEntry is one system status entry in a room (or thread). It has no
// author field.
type StatusEntry struct {
	ID       string  `json:"id"`
	Kind     string  `json:"kind"`
	RoomID   string  `json:"room_id"`
	Room     string  `json:"room"`
	ThreadID *string `json:"thread_id"`
	RunID    *string `json:"run_id,omitempty"`
	State    string  `json:"state"`
	Reason   string  `json:"reason,omitempty"`
	// Schedule names the schedule that fired the run (0126).
	Schedule    string         `json:"schedule,omitempty"`
	WaitReason  string         `json:"wait_reason,omitempty"`
	Subject     *StatusSubject `json:"subject,omitempty"`
	Actor       *StatusActor   `json:"actor,omitempty"`
	Summary     string         `json:"summary,omitempty"`
	CurrentStep string         `json:"current_step,omitempty"`
	Steps       []StatusStep   `json:"steps"`
	CanSeeSteps bool           `json:"can_see_steps"`
	CanStop     bool           `json:"can_stop"`
	// WatchURL is the run's terminal in Belfry's web UI (0182), set only
	// for the agent's owner (a person) and only while the run is running.
	WatchURL  string     `json:"watch_url,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	SettledAt *time.Time `json:"settled_at,omitempty"`

	// Internal visibility metadata: used by the stream hub to tailor each
	// connection's view, and never exposed on the REST API.
	SubjectOwnerID string `json:"-"`
	RoomOwnerID    string `json:"-"`
	ShareSteps     bool   `json:"-"`
	// RunWatchURL is the run's stored watch link (0182); Tailor copies it
	// into WatchURL for the owner only.
	RunWatchURL string `json:"-"`
}

// StatusEventData is the payload of a "status" event. In the events table
// it stores only {action, id, run_id, thread_id} (never step text, so the
// events log stays tiny and honors room_status_entries retention); stream.Hub
// attaches a viewer-tailored Entry on delivery.
type StatusEventData struct {
	Action   string       `json:"action"` // "upsert" or "remove"
	Entry    *StatusEntry `json:"entry,omitempty"`
	ID       string       `json:"id,omitempty"`
	RunID    string       `json:"run_id,omitempty"`
	ThreadID *string      `json:"thread_id,omitempty"`
}

// Tailor returns a copy of e filtered for viewerPersonID (the person owning
// the caller, or the caller themselves) and viewerIsPerson (true for a
// person, false for an agent). Steps are stripped when the viewer is not
// allowed to see them.
func (e StatusEntry) Tailor(viewerPersonID string, viewerIsPerson bool) StatusEntry {
	out := e
	canSee := viewerPersonID != "" && (viewerPersonID == e.SubjectOwnerID || e.ShareSteps)
	out.CanSeeSteps = canSee
	if !canSee {
		out.Steps = []StatusStep{}
		out.CurrentStep = ""
	} else {
		if out.Steps == nil {
			out.Steps = []StatusStep{}
		}
		if len(out.Steps) > 0 {
			out.CurrentStep = out.Steps[len(out.Steps)-1].Text
		} else {
			out.CurrentStep = ""
		}
	}
	active := e.State == "queued" || e.State == "running"
	out.CanStop = active && viewerPersonID != "" && (viewerPersonID == e.SubjectOwnerID || (viewerIsPerson && viewerPersonID == e.RoomOwnerID))
	// Watch (0182) is for the agent's owner, as a person (not their agents,
	// and not the room's other members), while the run is running.
	out.WatchURL = ""
	if e.State == "running" && viewerIsPerson && viewerPersonID != "" && viewerPersonID == e.SubjectOwnerID {
		out.WatchURL = e.RunWatchURL
	}
	return out
}

// statusWaitReasonSQL computes why a queued run is waiting, mirroring
// waitReason in activity.go. Alias x is agent_runs, sm is agent member,
// g is agents.
func statusWaitReasonSQL() string {
	online := runnerOnlineSQL("sm.owner_id", "g.runtime", "g.runner_key_id")
	hasSlot := `EXISTS (SELECT 1 FROM runners u JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL
		AND (k.expires_at IS NULL OR k.expires_at > now())
		WHERE u.member_id = sm.owner_id AND u.runtimes ? g.runtime
		  AND (g.runner_key_id IS NULL OR u.key_id = g.runner_key_id) AND u.remove_requested_at IS NULL
		  AND u.seen_at > now() - interval '90 seconds'
		  AND (u.concurrency <= 0 OR (SELECT count(*) FROM agent_runs ar WHERE ar.status = 'running' AND ar.runner_key_id = u.key_id) < u.concurrency))`
	return `CASE WHEN x.status <> 'queued' THEN ''
		WHEN sm.status <> 'active' THEN 'disabled'
		WHEN EXISTS (SELECT 1 FROM agent_runs y WHERE y.agent_id = x.agent_id AND y.status = 'running') THEN 'agent_busy'
		WHEN NOT ` + online + ` THEN 'no_runner'
		WHEN ` + hasSlot + ` THEN 'claiming'
		ELSE 'no_slot' END`
}

var statusEntryCols = `e.id, e.kind, e.room_id, r.slug, e.thread_id, e.run_id, e.state,
	COALESCE(x.reason, ''), COALESCE((SELECT sc.name FROM agent_schedules sc WHERE sc.id = x.schedule_id), ''), ` + statusWaitReasonSQL() + `,
	e.summary, e.steps, x.started_at, e.created_at, e.updated_at, e.settled_at,
	sm.id, sm.handle, sm.name, ` + avatarExpr("sm") + `, COALESCE(sm.owner_id::text, ''),
	COALESCE(g.share_steps, false), r.owner_id::text,
	am.id, am.handle, am.name,
	CASE WHEN x.status = 'running' THEN x.watch_url ELSE '' END`

const statusEntryFrom = ` FROM room_status_entries e
	JOIN rooms r ON r.id = e.room_id
	LEFT JOIN agent_runs x ON x.id = e.run_id
	LEFT JOIN members sm ON sm.id = e.subject_id
	LEFT JOIN agents g ON g.member_id = e.subject_id
	LEFT JOIN members am ON am.id = e.actor_id`

func scanStatusEntry(row pgx.Row) (StatusEntry, error) {
	var (
		e                        StatusEntry
		stepsRaw                 []byte
		subID, subH, subN, subAv *string
		actID, actH, actN        *string
	)
	err := row.Scan(
		&e.ID, &e.Kind, &e.RoomID, &e.Room, &e.ThreadID, &e.RunID, &e.State,
		&e.Reason, &e.Schedule, &e.WaitReason,
		&e.Summary, &stepsRaw, &e.StartedAt, &e.CreatedAt, &e.UpdatedAt, &e.SettledAt,
		&subID, &subH, &subN, &subAv, &e.SubjectOwnerID,
		&e.ShareSteps, &e.RoomOwnerID,
		&actID, &actH, &actN,
		&e.RunWatchURL,
	)
	if err != nil {
		return e, notFound(err)
	}
	if subID != nil {
		s := &StatusSubject{ID: *subID}
		if subH != nil {
			s.Handle = *subH
		}
		if subN != nil {
			s.Name = *subN
		}
		if subAv != nil {
			s.Avatar = *subAv
		}
		e.Subject = s
	}
	if actID != nil {
		a := &StatusActor{ID: *actID}
		if actH != nil {
			a.Handle = *actH
		}
		if actN != nil {
			a.Name = *actN
		}
		e.Actor = a
	}
	if len(stepsRaw) > 0 {
		_ = json.Unmarshal(stepsRaw, &e.Steps)
	}
	if e.Steps == nil {
		e.Steps = []StatusStep{}
	}
	if len(e.Steps) > 0 {
		e.CurrentStep = e.Steps[len(e.Steps)-1].Text
	}
	return e, nil
}

// syncRunStatus keeps room_status_entries in step with agent_runs and emits
// a "status" event (upsert or remove) inside the caller's transaction.
func syncRunStatus(ctx context.Context, q querier, runID string) error {
	var (
		roomID, status, errText, agentID string
		threadID, cancelledBy            *string
		finishedAt                       *time.Time
	)
	err := q.QueryRow(ctx, `SELECT room_id, status, error, agent_id, thread_id, cancelled_by, finished_at
		FROM agent_runs WHERE id = $1`, runID).
		Scan(&roomID, &status, &errText, &agentID, &threadID, &cancelledBy, &finishedAt)
	if err != nil {
		return err
	}
	if status != "running" {
		// A watch link lives only while its run runs (0182).
		if _, err := q.Exec(ctx, `UPDATE agent_runs SET watch_url = '' WHERE id = $1 AND watch_url <> ''`, runID); err != nil {
			return err
		}
	}
	if status == "done" {
		var entryID string
		err := q.QueryRow(ctx, `DELETE FROM room_status_entries WHERE run_id = $1 RETURNING id`, runID).Scan(&entryID)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = emit(ctx, q, roomID, "", "status", StatusEventData{
			Action:   "remove",
			ID:       entryID,
			RunID:    runID,
			ThreadID: threadID,
		})
		return err
	}

	var state string
	var settled *time.Time
	var actorID *string
	switch status {
	case "queued", "running":
		state = status
	case "cancelled":
		state = "stopped"
		actorID = cancelledBy
		if finishedAt != nil {
			settled = finishedAt
		} else {
			now := time.Now().UTC()
			settled = &now
		}
	case "failed":
		state = "failed"
		if finishedAt != nil {
			settled = finishedAt
		} else {
			now := time.Now().UTC()
			settled = &now
		}
	default:
		return nil
	}

	var entryID string
	err = q.QueryRow(ctx, `INSERT INTO room_status_entries (room_id, thread_id, run_id, kind, state, subject_id, actor_id, summary, settled_at)
		VALUES ($1, $2, $3, 'agent_run', $4, $5, $6, $7, $8)
		ON CONFLICT (run_id) DO UPDATE SET
			thread_id  = EXCLUDED.thread_id,
			state      = EXCLUDED.state,
			actor_id   = CASE WHEN EXCLUDED.state IN ('queued', 'running') THEN NULL ELSE COALESCE(EXCLUDED.actor_id, room_status_entries.actor_id) END,
			summary    = EXCLUDED.summary,
			steps      = CASE WHEN EXCLUDED.state = 'queued' THEN '[]'::jsonb ELSE room_status_entries.steps END,
			settled_at = EXCLUDED.settled_at,
			updated_at = now()
		RETURNING id`,
		roomID, threadID, runID, state, agentID, actorID, errText, settled).Scan(&entryID)
	if err != nil {
		return err
	}
	return emitStatusUpsert(ctx, q, roomID, entryID, runID, threadID)
}

func emitStatusUpsert(ctx context.Context, q querier, roomID, entryID, runID string, threadID *string) error {
	_, err := emit(ctx, q, roomID, "", "status", StatusEventData{
		Action:   "upsert",
		ID:       entryID,
		RunID:    runID,
		ThreadID: threadID,
	})
	return err
}

// StatusEntryByID returns one raw (untailored) status entry by id, or
// ErrNotFound if it was removed or pruned. Callers must call Tailor before
// sending it to a viewer.
func (s *Store) StatusEntryByID(ctx context.Context, id string) (StatusEntry, error) {
	return scanStatusEntry(s.Pool.QueryRow(ctx, `SELECT `+statusEntryCols+statusEntryFrom+` WHERE e.id = $1`, id))
}

// sanitizeStep normalises one step before storing it. Returns false if empty.
func sanitizeStep(s StatusStep) (StatusStep, bool) {
	text := strings.Join(strings.Fields(s.Text), " ")
	if text == "" {
		return StatusStep{}, false
	}
	if utf8.RuneCountInString(text) > MaxStatusStepLen {
		text = string([]rune(text)[:MaxStatusStepLen-1]) + "…"
	}
	tool := strings.Join(strings.Fields(s.Tool), " ")
	if utf8.RuneCountInString(tool) > MaxStatusToolLen {
		tool = string([]rune(tool)[:MaxStatusToolLen])
	}
	at := s.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return StatusStep{Text: text, Tool: tool, At: at.UTC()}, true
}

// AppendRunSteps appends a batch of steps to a running run's status entry
// (keeping only the last MaxStatusSteps) and emits a status upsert event.
// It returns stop = true when the run is no longer running (for example, it
// was cancelled), so the runner stops the CLI promptly. ErrNotFound means
// the run does not exist or belongs to another runner.
func (s *Store) AppendRunSteps(ctx context.Context, runID, runnerKeyID string, in []StatusStep) (bool, error) {
	var stop bool
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var status, roomID string
		var threadID *string
		err := tx.QueryRow(ctx, `SELECT status, room_id, thread_id FROM agent_runs WHERE id = $1 AND runner_key_id = $2`, runID, runnerKeyID).Scan(&status, &roomID, &threadID)
		if err != nil {
			return notFound(err)
		}
		if status != "running" {
			stop = true
			return nil
		}
		var clean []StatusStep
		for _, st := range in {
			if c, ok := sanitizeStep(st); ok {
				clean = append(clean, c)
			}
		}
		if len(clean) == 0 {
			return nil
		}
		var entryID string
		var existingRaw []byte
		err = tx.QueryRow(ctx, `SELECT id, steps FROM room_status_entries WHERE run_id = $1 FOR UPDATE`, runID).Scan(&entryID, &existingRaw)
		if err == pgx.ErrNoRows {
			if err := syncRunStatus(ctx, tx, runID); err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `SELECT id, steps FROM room_status_entries WHERE run_id = $1 FOR UPDATE`, runID).Scan(&entryID, &existingRaw)
		}
		if err != nil {
			return err
		}
		var steps []StatusStep
		if len(existingRaw) > 0 {
			_ = json.Unmarshal(existingRaw, &steps)
		}
		steps = append(steps, clean...)
		if len(steps) > MaxStatusSteps {
			steps = steps[len(steps)-MaxStatusSteps:]
		}
		b, err := json.Marshal(steps)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE room_status_entries SET steps = $2, updated_at = now() WHERE id = $1`, entryID, b); err != nil {
			return err
		}
		return emitStatusUpsert(ctx, tx, roomID, entryID, runID, threadID)
	})
	return stop, err
}

// appendProgressStep adds a report_progress line as a step on the run's
// status entry inside an existing transaction.
func appendProgressStep(ctx context.Context, tx pgx.Tx, runID, doing string) error {
	c, ok := sanitizeStep(StatusStep{Text: doing, Tool: "report_progress", At: time.Now().UTC()})
	if !ok {
		return nil
	}
	var entryID string
	var existingRaw []byte
	err := tx.QueryRow(ctx, `SELECT id, steps FROM room_status_entries WHERE run_id = $1 FOR UPDATE`, runID).Scan(&entryID, &existingRaw)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	var steps []StatusStep
	if len(existingRaw) > 0 {
		_ = json.Unmarshal(existingRaw, &steps)
	}
	if len(steps) > 0 && steps[len(steps)-1].Text == c.Text {
		return nil
	}
	steps = append(steps, c)
	if len(steps) > MaxStatusSteps {
		steps = steps[len(steps)-MaxStatusSteps:]
	}
	b, err := json.Marshal(steps)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE room_status_entries SET steps = $2, updated_at = now() WHERE id = $1`, entryID, b)
	return err
}

// PruneStatusEntries deletes settled status entries older than
// StatusRetention. Called from the server's periodic run-expiry sweep so
// GET /status stays read-only.
func (s *Store) PruneStatusEntries(ctx context.Context) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM room_status_entries WHERE settled_at IS NOT NULL AND settled_at < now() - make_interval(secs => $1)`,
		StatusRetention.Seconds())
	return tag.RowsAffected(), err
}

// ListRoomStatus returns the room's active and recently settled system
// status entries, oldest first, tailored for the viewer (steps stripped
// unless viewer is the agent's owner or share_steps is enabled).
func (s *Store) ListRoomStatus(ctx context.Context, roomID, viewerPersonID string, viewerIsPerson bool) ([]StatusEntry, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+statusEntryCols+statusEntryFrom+`
		WHERE e.room_id = $1
		  AND (e.settled_at IS NULL OR e.id IN (
		      SELECT id FROM room_status_entries
		      WHERE room_id = $1 AND settled_at IS NOT NULL AND settled_at >= now() - make_interval(secs => $2)
		      ORDER BY settled_at DESC LIMIT $3
		  ))
		ORDER BY e.created_at ASC, e.id ASC`, roomID, StatusRetention.Seconds(), MaxSettledPerRoom)
	if err != nil {
		return nil, err
	}
	entries, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (StatusEntry, error) {
		e, err := scanStatusEntry(r)
		if err != nil {
			return e, err
		}
		return e.Tailor(viewerPersonID, viewerIsPerson), nil
	})
	if err != nil {
		return nil, err
	}
	if entries == nil {
		entries = []StatusEntry{}
	}
	return entries, nil
}

// RunCancelAccess checks whether a caller can cancel runID. It returns:
//   - exists: whether the run exists
//   - isAgentOwner: caller's person owns the run's agent
//   - isRoomOwner: caller (a person) owns the run's room
func (s *Store) RunCancelAccess(ctx context.Context, runID, callerPersonID string) (exists, isAgentOwner, isRoomOwner bool) {
	var agentOwner, roomOwner string
	err := s.Pool.QueryRow(ctx, `SELECT m.owner_id::text, r.owner_id::text
		FROM agent_runs x JOIN members m ON m.id = x.agent_id JOIN rooms r ON r.id = x.room_id
		WHERE x.id = $1`, runID).Scan(&agentOwner, &roomOwner)
	if err != nil {
		return false, false, false
	}
	return true, agentOwner == callerPersonID, roomOwner == callerPersonID
}
