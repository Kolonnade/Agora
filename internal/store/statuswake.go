package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Status-driven tasks (0153, 0154, 0156; docs/status-driven-tasks.md). A
// task's status says who acts next, so a status change wakes exactly that
// one member by a fixed rule: no model decides it and nothing is posted.
// The wake is a run on the task, in its thread, whose request is the
// change (agent_runs.wake_text, in place of a trigger message).
//
//	needs_review              the task's reviewer
//	approved, changes_req.    the assignee (its coder); changes asked a
//	                          second time also wake the lead (0177)
//	in_review, claimed        nobody: the actor is already working
//	blocked                   the team's lead, with the board
//	done, cancelled           nobody, unless it was the team's last
//	                          unfinished task: the lead, to close out
//	done (waited on)          the owners of tasks waiting on it alone
//	                          (continue); a task blocked on it goes back
//	                          to claimed or open first (0191)
//
// The lead plans once and is woken only for exceptions (0177, leadwake.go):
// a task blocked, changes asked twice, a coder's queue run dry while
// unassigned tasks remain, new tasks, and the project finished. One wake
// at a time: several close together make one, its request listing each.
//
// A change made by the member who would be woken wakes nobody. Teams with
// the pipeline (0018) route their own changes. These wakes are bounded by
// transitions, not loops, so the room's budget and hop limit don't apply;
// the team pause and the agent's daily runs do.

// Reasons of runs woken by a rule.
const (
	// ReasonStatus: the one member a status change is for.
	ReasonStatus = "status"
	// ReasonQueue: the team's lead, with the queue.
	ReasonQueue = "queue"
	// ReasonContinue: the owner of a task, woken again (0154), or a task
	// whose dependencies are done (0156).
	ReasonContinue = "continue"
)

// ownerSQL is the member who acts next on task t by the resting rule
// (0154), or NULL when the task rests: done, cancelled, blocked, open
// with no assignee, or waiting on a task that holds it back (0156, 0176).
const ownerSQL = `(CASE
	WHEN t.status IN ('done', 'cancelled', 'blocked') THEN NULL
	WHEN ` + waitingSQL + ` THEN NULL
	WHEN t.status IN ('needs_review', 'in_review') THEN t.reviewer_member_id
	WHEN t.status IN ('open', 'claimed', 'approved', 'changes_requested') THEN COALESCE(t.assignee_member_id, t.claimed_member_id)
	END)`

// hostedAgentSQL: member id expression m is an active hosted agent in
// task t's room whose owner is active.
func hostedAgentSQL(m string) string {
	return `EXISTS (SELECT 1 FROM members ha JOIN agents hg ON hg.member_id = ha.id JOIN members ho ON ho.id = ha.owner_id
		JOIN room_members hr ON hr.member_id = ha.id AND hr.room_id = t.room_id
		WHERE ha.id = ` + m + ` AND ha.status = 'active' AND ho.status = 'active')`
}

// onTaskSQL: agent a has a run queued or running on task t (on the task,
// or in its thread), or a task run running in t's room: a coder's run
// works its queue there (0175), and takes t up at its next task boundary.
// A coder's queue run queued in the room counts too when t is the coder's
// to act on (0192): it lists its tasks when it starts, so the coder's
// other tasks wake no run of their own.
func onTaskSQL(a string) string {
	return `EXISTS (SELECT 1 FROM agent_runs ox WHERE ox.agent_id = ` + a + ` AND ox.status IN ('queued', 'running')
		AND (ox.task_id = t.id OR ox.thread_id = COALESCE((SELECT tm.thread_id FROM messages tm WHERE tm.id = t.message_id), t.message_id)
			OR ` + queueRunSQL("ox") + `
			OR (ox.status = 'queued' AND ox.room_id = t.room_id AND ox.task_id IS NOT NULL AND t.status IN ('open', 'claimed', 'approved', 'changes_requested')
				AND ` + fmt.Sprintf(coderRunSQL, "ox", strings.ReplaceAll(runTaskSQL, "x.", "ox.")) + `)))`
}

// queueRunSQL: run x (of the agent) is a task run running in task t's
// room, so it works the agent's queue there (0175).
func queueRunSQL(x string) string {
	return x + `.status = 'running' AND ` + x + `.task_id IS NOT NULL AND ` + x + `.room_id = t.room_id`
}

// Wake is a member woken by a rule.
type Wake struct {
	AgentID, Handle, Reason, TaskID, RunID string
	// Refused: the agent was not woken, because its wake policy doesn't
	// let the member who made the change wake it (0220).
	Refused bool
}

func (w Wake) String() string { return w.Handle + " " + w.Reason }

// insertWakeRun queues a run of agentID with no trigger message, told
// text. A run of it already queued for the same thing (the same task; for
// the lead's queue, the same team) is the wake: nothing is added, and
// the empty id says so. A run past the agent's daily limit is recorded
// failed, as insertTaskRun does. au is who it comes from (authorizeWake).
func insertWakeRun(ctx context.Context, tx pgx.Tx, agentID, roomID, threadID, reason, taskID, text string, au wakeAuth) (string, error) {
	var dup bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = $1 AND x.status = 'queued' AND
		CASE WHEN $3 = '' THEN x.reason = 'queue' AND x.room_id IN (SELECT r2.id FROM rooms r1 JOIN rooms r2 ON r2.team_id = r1.team_id WHERE r1.id = $2)
		ELSE x.task_id = NULLIF($3, '')::uuid END)`, agentID, roomID, taskID).Scan(&dup); err != nil {
		return "", err
	}
	if dup {
		if taskID == "" && text != "" {
			// The lead's queued wake is the wake: it says what else
			// happened too, up to a few lines (0177).
			// It is then from the one of them who isn't the owner.
			if _, err := tx.Exec(ctx, `UPDATE agent_runs x SET wake_text = x.wake_text || E'\n' || $3, wake_mixed = x.wake_mixed OR $6,
				wake_by = CASE WHEN x.wake_by = (SELECT owner_id FROM members WHERE id = $1) THEN NULLIF($5, '')::uuid ELSE x.wake_by END
				WHERE x.agent_id = $1 AND x.status = 'queued' AND x.reason = 'queue' AND length(x.wake_text) < $4
				  AND position($3 IN x.wake_text) = 0
				  AND x.room_id IN (SELECT r2.id FROM rooms r1 JOIN rooms r2 ON r2.team_id = r1.team_id WHERE r1.id = $2)`,
				agentID, roomID, text, maxLeadWhy, au.By, au.Mixed); err != nil {
				return "", err
			}
		}
		return "", nil
	}
	limit, used, err := runBudget(ctx, tx, agentID)
	if err != nil {
		return "", err
	}
	status, errText := "queued", ""
	if limit > 0 && used >= limit {
		var handle string
		if err := tx.QueryRow(ctx, `SELECT handle FROM members WHERE id = $1`, agentID).Scan(&handle); err != nil {
			return "", err
		}
		status, errText = "failed", LimitError(handle, limit)
	}
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO agent_runs (agent_id, room_id, thread_id, reason, status, error, finished_at, task_id, wake_text, wake_by, wake_mixed)
		VALUES ($1, $2, NULLIF($3,'')::uuid, $4, $5, $6, CASE WHEN $5 = 'failed' THEN now() END, NULLIF($7,'')::uuid, $8, NULLIF($9,'')::uuid, $10) RETURNING id`,
		agentID, roomID, threadID, reason, status, errText, taskID, text, au.By, au.Mixed).Scan(&id)
	if err != nil {
		return "", err
	}
	return id, emitRun(ctx, tx, id)
}

// teamPaused reports whether the team's instruction pauses new work now.
func (s *Store) teamPaused(ctx context.Context, teamID string) (bool, error) {
	in, err := s.ActiveInstruction(ctx, teamID, time.Now())
	return in.PausedAt(time.Now()), err
}

// wakeAgent wakes agentID on task t (in its thread) with text, if it is a
// hosted agent in the task's room and its wake policy lets the members
// whose changes ask for it wake it (taskDirectors, 0220). text is given
// the task, without its status note when that is from someone who may not.
// quoted are the writers of anything else text quotes. A person gets an
// assignment inbox item on the task's announcement instead.
func (s *Store) wakeAgent(ctx context.Context, t Task, agentID, reason string, text func(Task) string, quoted ...string) (*Wake, error) {
	var w *Wake
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var handle string
		var hosted, person bool
		err := tx.QueryRow(ctx, `SELECT m.handle, `+strings.ReplaceAll(hostedAgentSQL("m.id"), "t.room_id", "$2")+`, m.kind = 'person'
			FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2 WHERE m.id = $1 AND m.status = 'active'`,
			agentID, t.RoomID).Scan(&handle, &hosted, &person)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if person {
			return insertInbox(ctx, tx, recipient{memberID: agentID, reason: "assignment"}, t.RoomID, t.MessageID, t.ID)
		}
		if !hosted {
			return nil
		}
		ds, writer, noteBy, err := taskDirectors(ctx, tx, t.ID, agentID)
		if err != nil {
			return err
		}
		au, err := authorizeWake(ctx, tx, wakeAsk{AgentID: agentID, RoomID: t.RoomID, TeamID: t.TeamID, Directors: ds,
			Voices: append([]string{writer}, quoted...), Note: strings.TrimSpace(t.StatusNote) != "", NoteBy: noteBy})
		if err != nil {
			return err
		}
		if !au.Allowed {
			w = &Wake{AgentID: agentID, Handle: handle, Reason: reason, TaskID: t.ID, Refused: true}
			return nil
		}
		if au.DropNote {
			t.StatusNote = ""
		}
		root := t.MessageID
		if err := tx.QueryRow(ctx, `SELECT COALESCE(thread_id, id)::text FROM messages WHERE id = $1`, t.MessageID).Scan(&root); err != nil {
			return err
		}
		id, err := insertWakeRun(ctx, tx, agentID, t.RoomID, root, reason, t.ID, text(t), au)
		if err != nil || id == "" {
			return err
		}
		w = &Wake{AgentID: agentID, Handle: handle, Reason: reason, TaskID: t.ID, RunID: id}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if w != nil && w.Refused {
		s.log().Info("status wake refused by the agent's wake policy", "task", t.ID, "agent", w.Handle, "reason", reason, "status", t.Status)
	} else if w != nil {
		s.log().Info("status wake", "task", t.ID, "agent", w.Handle, "reason", reason, "status", t.Status)
	}
	return w, nil
}

// WakeOnStatus wakes the one member task t's change from status from to
// its status is for, unless by (the member who made the change) is that
// member. A task done also wakes the coders of tasks that were waiting on
// it alone (0156). It does nothing for a pipeline team or while the
// team's instruction pauses new work. An agent whose wake policy doesn't
// let by wake it is returned as Refused.
func (s *Store) WakeOnStatus(ctx context.Context, t Task, from, by string) ([]Wake, error) {
	if from == t.Status {
		return nil, nil
	}
	var pipeline bool
	var lead, assignee, reviewer string
	err := s.Pool.QueryRow(ctx, `SELECT tm.pipeline, COALESCE(tm.pm_id::text, ''),
			COALESCE(COALESCE(t.assignee_member_id, t.claimed_member_id)::text, ''), COALESCE(t.reviewer_member_id::text, '')
		FROM tasks t JOIN teams tm ON tm.id = t.team_id WHERE t.id = $1`, t.ID).Scan(&pipeline, &lead, &assignee, &reviewer)
	if err != nil {
		return nil, notFound(err)
	}
	if pipeline {
		return nil, nil
	}
	if paused, err := s.teamPaused(ctx, t.TeamID); err != nil || paused {
		return nil, err
	}
	// A task the server's own rules blocked is its coder's doing.
	actor := by
	if actor == "" {
		actor = assignee
	}
	var out []Wake
	add := func(w *Wake, err error) error {
		if w != nil {
			out = append(out, *w)
		}
		return err
	}
	switch t.Status {
	case "needs_review":
		if reviewer != "" && reviewer != by {
			err = add(s.wakeAgent(ctx, t, reviewer, ReasonStatus, func(t Task) string { return statusText(t, from) }))
		}
	case "approved", "changes_requested":
		// A task that waits on an earlier task of its coder (0176) rests
		// until that one is done (approved: it merges after it) or back
		// under review (changes asked on both: the earlier is fixed first);
		// its coder takes it up then, at a task boundary of its queue.
		var waiting bool
		if err = s.Pool.QueryRow(ctx, `SELECT `+waitingSQL+` FROM tasks t WHERE t.id = $1`, t.ID).Scan(&waiting); err != nil {
			return nil, err
		}
		if assignee != "" && assignee != by && !waiting {
			err = add(s.wakeAgent(ctx, t, assignee, ReasonStatus, func(t Task) string { return statusText(t, from) }))
		}
		// Changes asked a second time on the same task (0177): the lead
		// looks, as well as the coder fixing them.
		if err == nil && t.Status == "changes_requested" && lead != "" && lead != by && t.ReviewRounds >= 2 {
			err = add(s.WakeLead(ctx, t.TeamID, t.RoomID, fmt.Sprintf(WhyChangesAgain, oneLine(t.Title), shortID(t.ID), t.ReviewRounds), by))
		}
	case "blocked":
		if lead != "" && lead != by {
			err = add(s.WakeLead(ctx, t.TeamID, t.RoomID, fmt.Sprintf(WhyBlocked, oneLine(t.Title), shortID(t.ID)), actor))
		}
	case "done", "cancelled":
		// Not woken for a task finished (0177): coders work their own
		// queues. Only the team's last unfinished task closes the project.
		if lead != "" && lead != by {
			var open bool
			if open, err = s.teamHasUnfinished(ctx, t.TeamID); err == nil && !open {
				err = add(s.WakeLead(ctx, t.TeamID, t.RoomID, WhyFinished, by))
			}
		}
		if err == nil && t.Status == "done" {
			var ws []Wake
			ws, err = s.wakeWaiting(ctx, t, by)
			out = append(out, ws...)
		}
	}
	return out, err
}

// statusText is what the member a status change is for is told: the
// change and what to do now.
func statusText(t Task, from string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "**Status → %s** (was %s).", t.Status, from)
	if n := strings.TrimSpace(t.StatusNote); n != "" {
		fmt.Fprintf(&b, " Status note: %s", oneLine(n))
	}
	b.WriteString("\n\n")
	switch t.Status {
	case "needs_review":
		b.WriteString("You are this task's reviewer. Set it to in_review (update_task) and review the change following the project's workflow (AGENTS.md, issues/Issues.md). " +
			"Then set approved, or changes_requested with your findings posted in this thread. Never merge, and don't fix the code yourself.")
	case "approved":
		b.WriteString("Your change was approved. Merge it following the project's workflow, then set the task to done with a status note saying what landed where. " +
			"Then go on with your next ready task, if you have one.")
	case "changes_requested":
		b.WriteString("Changes were requested: read the reviewer's findings in this thread, make the changes, verify them, and set needs_review again (the same reviewer is kept). " +
			"Then go on with your next ready task, if you have one.")
	}
	return b.String()
}

// WakeLead wakes team teamID's lead with the queue (its run's request is
// built when it is claimed, so it is current), in room roomID at the top
// level: one queued wake at a time, so several changes close together
// make one. why says what changed, and by who made the change: the lead's
// wake policy must let them wake it (0220).
func (s *Store) WakeLead(ctx context.Context, teamID, roomID, why, by string) (*Wake, error) {
	var w *Wake
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var lead, handle string
		err := tx.QueryRow(ctx, `SELECT m.id, m.handle FROM teams tm JOIN members m ON m.id = tm.pm_id AND m.status = 'active'
			JOIN agents g ON g.member_id = m.id JOIN members o ON o.id = m.owner_id AND o.status = 'active'
			JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
			WHERE tm.id = $1`, teamID, roomID).Scan(&lead, &handle)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		au, err := authorizeWake(ctx, tx, wakeAsk{AgentID: lead, RoomID: roomID, TeamID: teamID, Directors: []string{by}, Board: true})
		if err != nil {
			return err
		}
		if !au.Allowed {
			w = &Wake{AgentID: lead, Handle: handle, Reason: ReasonQueue, Refused: true}
			s.log().Info("lead wake refused by its wake policy", "team", teamID, "lead", handle)
			return nil
		}
		id, err := insertWakeRun(ctx, tx, lead, roomID, "", ReasonQueue, "", why, au)
		if err != nil || id == "" {
			return err
		}
		w = &Wake{AgentID: lead, Handle: handle, Reason: ReasonQueue, RunID: id}
		return nil
	})
	return w, err
}

// wakeWaiting wakes the owners of tasks waiting on t, now done, whose
// every dependency is finished (0156), with reason continue. A task
// already past open or claimed (the coder went on to it while t was under
// review, 0176) isn't waiting, unless it is approved and waits to be
// merged after t; and an owner whose queue run is running in the room
// takes it up there (0175): neither is woken. Blocked tasks waiting on t
// are unblockWaiting's (0191).
func (s *Store) wakeWaiting(ctx context.Context, t Task, by string) ([]Wake, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id::text, `+ownerSQL+`::text FROM tasks t
		WHERE $1::uuid = ANY(t.waits_on) AND t.status IN ('open', 'claimed', 'approved') AND `+ownerSQL+` IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM agent_runs qx WHERE qx.agent_id = `+ownerSQL+` AND `+queueRunSQL("qx")+`)`, t.ID)
	if err != nil {
		return nil, err
	}
	type waiting struct{ id, owner string }
	ws, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (waiting, error) {
		var w waiting
		err := r.Scan(&w.id, &w.owner)
		return w, err
	})
	if err != nil {
		return nil, err
	}
	// The requests quote t's title.
	titled, err := s.taskWriter(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	var out []Wake
	for _, x := range ws {
		if x.owner == by {
			continue
		}
		k, err := s.Task(ctx, x.id)
		if err != nil {
			continue
		}
		text := fmt.Sprintf("Task %q (%s), which this task waits on, is done. Go on with this task.", oneLine(t.Title), shortID(t.ID))
		if k.Status == "approved" {
			text = fmt.Sprintf("Task %q (%s), which this task builds on, is done. This task is approved: merge it following the project's workflow and set it done.", oneLine(t.Title), shortID(t.ID))
		}
		w, err := s.wakeAgent(ctx, k, x.owner, ReasonContinue, func(Task) string { return text }, titled)
		if err != nil {
			return out, err
		}
		if w != nil {
			out = append(out, *w)
		}
	}
	more, err := s.unblockWaiting(ctx, t, by)
	return append(out, more...), err
}

// unblockWaiting handles the blocked tasks waiting on t, now done (0191).
// One its coder blocked while one of its waits_on was unfinished
// (blocked_waiting), and that waits on nothing unfinished now, goes back
// to claimed (it has a claim) or open, with a status note naming t, and
// its coder is woken with reason continue, also when the coder's queue
// run is running in the room: a queue run doesn't take up a task that was
// blocked when it looked, and the wake reaches a live process as its next
// turn. A task blocked for another reason keeps its status; its coder is
// told, to decide. by, who finished t, is not woken.
func (s *Store) unblockWaiting(ctx context.Context, t Task, by string) ([]Wake, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id::text, COALESCE(COALESCE(t.assignee_member_id, t.claimed_member_id)::text, ''),
			t.claimed_member_id IS NOT NULL, t.blocked_waiting, `+waitingSQL+`
		FROM tasks t WHERE $1::uuid = ANY(t.waits_on) AND t.status = 'blocked'`, t.ID)
	if err != nil {
		return nil, err
	}
	type blocked struct {
		id, owner                string
		claimed, onWait, waiting bool
	}
	bs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (blocked, error) {
		var b blocked
		err := r.Scan(&b.id, &b.owner, &b.claimed, &b.onWait, &b.waiting)
		return b, err
	})
	if err != nil {
		return nil, err
	}
	done := fmt.Sprintf("%q (%s)", oneLine(t.Title), shortID(t.ID))
	titled, err := s.taskWriter(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	var out []Wake
	for _, b := range bs {
		if b.onWait && b.waiting {
			continue // still blocked on another of its waits_on: its last one unblocks it
		}
		k, err := s.Task(ctx, b.id)
		if err != nil {
			continue
		}
		var text func(Task) string
		if b.onWait {
			status := "open"
			if b.claimed {
				status = "claimed"
			}
			note := fmt.Sprintf("Unblocked: %s, which this task waited on, is done.", done)
			if k, err = s.UpdateTask(ctx, b.id, TaskUpdate{Status: &status, StatusNote: &note}); err != nil {
				return out, err
			}
			s.log().Info("unblocked", "task", k.ID, "status", status, "done", t.ID)
			text = func(Task) string {
				return fmt.Sprintf("Task %s, which this task waits on, is done. This task was blocked on it and is %s again: go on with it.", done, status)
			}
		} else {
			text = func(k Task) string {
				s := fmt.Sprintf("Task %s, which this task waits on, is done. This task stays blocked for its own reason", done)
				if n := strings.TrimSpace(k.StatusNote); n != "" {
					s += fmt.Sprintf(" (status note: %s)", oneLine(n))
				}
				return s + ". If that is resolved now, set it back to claimed (update_task) and go on with it; if not, leave it blocked."
			}
		}
		if b.owner == "" || b.owner == by {
			continue
		}
		w, err := s.wakeAgent(ctx, k, b.owner, ReasonContinue, text, titled)
		if err != nil {
			return out, err
		}
		if w != nil {
			out = append(out, *w)
		}
	}
	return out, nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// LeadQueue is the board a team's lead is woken with (0153, 0177): who
// works what, and every unfinished task with its status note, so a lead
// woken in a fresh session needs nothing from earlier wakes.
type LeadQueue struct {
	TeamID, Team, LeadID string
	// Free are the coders whose queue is empty: agents on the team, not
	// its lead, that have worked a task of this team (claimed or were
	// assigned one), with no task waiting on them (the resting rule's
	// owner) and no run queued or running.
	Free []string
	// Coders are the team's agents that may code (duty coder or none), not
	// its lead, with their queues, by handle (at most MaxBoardCoders).
	Coders []CoderQueue
	// Tasks are the team's tasks not done or cancelled in its active
	// rooms, oldest first.
	Tasks []Task
	// Stalled are the ids of tasks waiting on a task that rests (open
	// with no assignee, or blocked, 0156).
	Stalled map[string]bool
	// Done and Cancelled count the team's finished tasks in its active
	// rooms; Unassigned its open tasks nobody is assigned.
	Done, Cancelled, Unassigned int
	// FinishedRooms are the team's work rooms (0023), not retired, whose
	// tasks are all done or cancelled: the lead retires them.
	FinishedRooms []string
}

// CoderQueue is one coder's queue on the board (0177).
type CoderQueue struct {
	Handle string
	// Worked: it has claimed or been assigned a task of the team.
	Worked bool
	// Running: a run of it is queued or running.
	Running bool
	// Ready: its open tasks nothing holds back; Waiting: its open or
	// claimed tasks waiting on another; Active: claimed, changes
	// requested or approved (it acts next); Review: its tasks with a
	// reviewer (needs_review, in_review).
	Ready, Waiting, Active, Review int
}

// MaxBoardCoders bounds the coders listed on the lead's board.
const MaxBoardCoders = 30

// TeamLeadQueue is team teamID's board for its lead.
func (s *Store) TeamLeadQueue(ctx context.Context, teamID string) (LeadQueue, error) {
	q := LeadQueue{TeamID: teamID, Stalled: map[string]bool{}}
	err := s.Pool.QueryRow(ctx, `SELECT tm.slug, COALESCE(tm.pm_id::text, ''),
		ARRAY(SELECT c.handle FROM team_members tc JOIN members c ON c.id = tc.member_id AND c.status = 'active' AND c.kind = 'agent'
			JOIN agents cg ON cg.member_id = c.id
			WHERE tc.team_id = tm.id AND `+freeCoderSQL("c.id")+`
			ORDER BY c.handle),
		(SELECT count(*) FROM tasks k JOIN rooms kr ON kr.id = k.room_id WHERE k.team_id = tm.id AND k.status = 'done' AND kr.status = 'active' AND kr.retired_at IS NULL),
		(SELECT count(*) FROM tasks k JOIN rooms kr ON kr.id = k.room_id WHERE k.team_id = tm.id AND k.status = 'cancelled' AND kr.status = 'active' AND kr.retired_at IS NULL),
		(SELECT count(*) FROM tasks k JOIN rooms kr ON kr.id = k.room_id WHERE k.team_id = tm.id AND `+unassignedSQL("k")+` AND kr.status = 'active' AND kr.retired_at IS NULL),
		ARRAY(SELECT wr.slug FROM rooms wr WHERE wr.team_id = tm.id AND wr.opened_by IS NOT NULL AND wr.status = 'active' AND wr.retired_at IS NULL
			AND EXISTS (SELECT 1 FROM tasks k WHERE k.room_id = wr.id)
			AND NOT EXISTS (SELECT 1 FROM tasks k WHERE k.room_id = wr.id AND k.status NOT IN ('done', 'cancelled')) ORDER BY wr.slug)
		FROM teams tm WHERE tm.id = $1`, teamID).Scan(&q.Team, &q.LeadID, &q.Free, &q.Done, &q.Cancelled, &q.Unassigned, &q.FinishedRooms)
	if err != nil {
		return q, notFound(err)
	}
	rows, err := s.Pool.Query(ctx, `SELECT c.handle,
			EXISTS (SELECT 1 FROM tasks k WHERE k.team_id = tm.id AND c.id IN (k.claimed_member_id, k.assignee_member_id)),
			EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = c.id AND x.status IN ('queued', 'running')),
			(SELECT count(*) FROM tasks t WHERE t.team_id = tm.id AND COALESCE(t.assignee_member_id, t.claimed_member_id) = c.id AND t.status = 'open' AND NOT `+waitingSQL+`),
			(SELECT count(*) FROM tasks t WHERE t.team_id = tm.id AND COALESCE(t.assignee_member_id, t.claimed_member_id) = c.id AND t.status IN ('open', 'claimed') AND `+waitingSQL+`),
			(SELECT count(*) FROM tasks t WHERE t.team_id = tm.id AND COALESCE(t.assignee_member_id, t.claimed_member_id) = c.id AND t.status IN ('claimed', 'changes_requested', 'approved') AND NOT `+waitingSQL+`),
			(SELECT count(*) FROM tasks t WHERE t.team_id = tm.id AND COALESCE(t.assignee_member_id, t.claimed_member_id) = c.id AND t.status IN ('needs_review', 'in_review'))
		FROM teams tm JOIN team_members tc ON tc.team_id = tm.id JOIN members c ON c.id = tc.member_id AND c.status = 'active' AND c.kind = 'agent'
		JOIN agents cg ON cg.member_id = c.id
		WHERE tm.id = $1 AND c.id IS DISTINCT FROM tm.pm_id AND tc.duty IN ('', 'coder')
		ORDER BY c.handle LIMIT $2`, teamID, MaxBoardCoders)
	if err != nil {
		return q, err
	}
	if q.Coders, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (CoderQueue, error) {
		var c CoderQueue
		err := r.Scan(&c.Handle, &c.Worked, &c.Running, &c.Ready, &c.Waiting, &c.Active, &c.Review)
		return c, err
	}); err != nil {
		return q, err
	}
	if q.Tasks, err = s.tasksWhere(ctx, s.Pool, `t.team_id = $1 AND t.status NOT IN ('done', 'cancelled')
		AND r.status = 'active' AND r.retired_at IS NULL`, teamID); err != nil {
		return q, err
	}
	for i, j := 0, len(q.Tasks)-1; i < j; i, j = i+1, j-1 {
		q.Tasks[i], q.Tasks[j] = q.Tasks[j], q.Tasks[i]
	}
	rows, err = s.Pool.Query(ctx, `SELECT t.id::text FROM tasks t WHERE t.team_id = $1 AND t.status NOT IN ('done', 'cancelled')
		AND EXISTS (SELECT 1 FROM tasks w WHERE w.id = ANY(t.waits_on)
			AND (w.status = 'blocked' OR (w.status = 'open' AND w.assignee_member_id IS NULL AND w.assignee_key_id IS NULL)))`, teamID)
	if err != nil {
		return q, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		q.Stalled[id] = true
	}
	return q, err
}

// RunTeam is the team a run is for: its task's team, else its room's;
// and the team's owner, who the server acts for. ok is false for none.
func (s *Store) RunTeam(ctx context.Context, runID string) (teamID, ownerID string, ok bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT tm.id::text, tm.owner_id::text FROM agent_runs x JOIN rooms r ON r.id = x.room_id
		LEFT JOIN tasks k ON k.id = x.task_id
		JOIN teams tm ON tm.id = COALESCE(k.team_id, r.team_id) WHERE x.id = $1`, runID).Scan(&teamID, &ownerID)
	if err == pgx.ErrNoRows {
		return "", "", false, nil
	}
	return teamID, ownerID, err == nil, err
}

// DispatchLabel is the via label of the dispatch checks (0142) that woke
// a lead every minute before status wakes replaced them (0155); kept so
// their old messages still read as server checks.
const DispatchLabel = "dispatch check"

// DispatchWindow is how recently a task must have changed for the resting
// rule's sweep to look at it, and how far back the lead's queue counts
// done tasks.
const DispatchWindow = "3 hours"

// assignmentInQueue reports whether a new assignment to agentID in roomID
// needs no run of its own (0192): the agent's coder queue run there is
// pending (queued) or running, so the run's next list_tasks (at its start,
// or at its next task boundary) finds the task. Assigning many tasks at
// once then queues one run, not one per task (in a live session, one
// turn, not one each). The task is taskID once stored, or, while its
// announcement is delivered, one of team teamID. Only a team without a
// pipeline, the agent the task's assignee or claimant, and another task's
// coder run (coderRunSQL) count.
func assignmentInQueue(ctx context.Context, tx pgx.Tx, agentID, roomID, taskID, teamID string) (bool, error) {
	if taskID == "" && teamID == "" {
		return false, nil
	}
	var ok bool
	err := tx.QueryRow(ctx, `SELECT CASE WHEN $3 <> '' THEN EXISTS (SELECT 1 FROM tasks nt WHERE nt.id = NULLIF($3, '')::uuid AND nt.room_id = $2
				AND (nt.assignee_member_id = $1 OR nt.claimed_member_id = $1)
				AND NOT EXISTS (SELECT 1 FROM teams ntm WHERE ntm.id = nt.team_id AND ntm.pipeline))
			ELSE EXISTS (SELECT 1 FROM teams ntm WHERE ntm.id = NULLIF($4, '')::uuid AND NOT ntm.pipeline) END
		AND EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = $1 AND x.room_id = $2 AND x.status IN ('queued', 'running')
			AND x.task_id IS NOT NULL AND x.task_id IS DISTINCT FROM NULLIF($3, '')::uuid AND `+fmt.Sprintf(coderRunSQL, "x", runTaskSQL)+`)`,
		agentID, roomID, taskID, teamID).Scan(&ok)
	return ok, err
}
