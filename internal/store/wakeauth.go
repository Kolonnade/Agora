package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Who a rule's wake comes from (0220). The resting rule and the status
// wakes start a run with no message, so nothing else checks who is behind
// it: here the agent's wake policy (0107) is applied to the members whose
// changes put the task where it is, as it is to a message's author. The
// run keeps that member (agent_runs.wake_by) and is shown to the runner
// as theirs, never as the owner's unless the owner made the change.

// wakeAuth is the decision on one wake.
type wakeAuth struct {
	Handle string
	// Allowed: every director may wake the agent.
	Allowed bool
	// By is the member the run is shown as from ("" for none known).
	By string
	// Mixed: the request quotes, or its content comes from, someone the
	// agent's owner doesn't answer for.
	Mixed bool
	// DropNote: the task's status note is from someone who may not wake
	// the agent, so the request leaves it out.
	DropNote bool
}

// wakeAsk is what a wake is made of.
type wakeAsk struct {
	AgentID, RoomID, TeamID string
	// Directors are the members whose changes ask for the wake, the one
	// it is shown as from first ("" when unknown). All must be allowed.
	Directors []string
	// Voices are the members whose words the request quotes ("" unknown).
	Voices []string
	// Note: the request quotes a status note, written by NoteBy.
	Note   bool
	NoteBy string
	// Board: the request is the whole team's board, so everyone on the
	// team is a voice.
	Board bool
}

// authorizeWake applies the agent's wake policy in the room to ask.
func authorizeWake(ctx context.Context, q querier, ask wakeAsk) (wakeAuth, error) {
	var out wakeAuth
	var owner, policy string
	// alone: nobody on the team but the agent's owner and their agents.
	// others: an agent on the team other than this one.
	var alone, others bool
	err := q.QueryRow(ctx, `SELECT m.handle, m.owner_id::text, `+wakePolicySQL("rm", "g")+`,
			NOT EXISTS (SELECT 1 FROM team_members x JOIN members xm ON xm.id = x.member_id WHERE x.team_id = $3 AND COALESCE(xm.owner_id, xm.id) <> m.owner_id),
			EXISTS (SELECT 1 FROM team_members x JOIN members xm ON xm.id = x.member_id WHERE x.team_id = $3 AND xm.kind = 'agent' AND xm.id <> m.id)
		FROM members m JOIN agents g ON g.member_id = m.id JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
		WHERE m.id = $1`, ask.AgentID, ask.RoomID, ask.TeamID).Scan(&out.Handle, &owner, &policy, &alone, &others)
	if err != nil {
		return out, notFound(err)
	}
	// own: the agent's owner answers for id, as its policy reads it: under
	// owner_only the owner's other agents count as someone else.
	own := func(id string) (bool, error) {
		switch {
		case id == owner || id == ask.AgentID:
			return true, nil
		case policy == "owner_only":
			return false, nil
		case id == "":
			return alone, nil
		}
		var person string
		err := q.QueryRow(ctx, `SELECT COALESCE(owner_id, id)::text FROM members WHERE id = $1`, id).Scan(&person)
		if err == pgx.ErrNoRows {
			return false, nil
		}
		return person == owner, err
	}
	out.Allowed = true
	byOwn := false
	for i, d := range ask.Directors {
		ok, err := own(d)
		if err != nil {
			return out, err
		}
		if !ok && policy != "room" {
			out.Allowed = false
		}
		if i == 0 {
			byOwn = ok
			if out.By = d; d == "" && ok {
				out.By = ask.AgentID // its own work, with nobody recorded
			}
		} else if !ok {
			out.Mixed = true
		}
	}
	for _, v := range ask.Voices {
		ok, err := own(v)
		if err != nil {
			return out, err
		}
		out.Mixed = out.Mixed || !ok
	}
	if ask.Note {
		ok, err := own(ask.NoteBy)
		if err != nil {
			return out, err
		}
		if !ok {
			if policy == "room" {
				out.Mixed = true
			} else {
				out.DropNote = true
			}
		}
	}
	if ask.Board && (!alone || (policy == "owner_only" && others)) {
		out.Mixed = true
	}
	// Shown as from someone who isn't the owner, whose words it quotes
	// doesn't matter.
	out.Mixed = out.Mixed && (byOwn || out.By == "")
	return out, nil
}

// runOrigin is the member behind agentID's latest run on task taskID: who
// posted its message, or whose change woke it; "" when not known. A run
// that goes on with its own work goes on with their request.
func runOrigin(ctx context.Context, q querier, agentID, taskID string) (string, error) {
	var id string
	err := q.QueryRow(ctx, `SELECT COALESCE(x.wake_by, (SELECT m.author_id FROM messages m WHERE m.id = x.message_id),
			CASE WHEN x.reason = 'schedule' THEN a.owner_id END)::text
		FROM agent_runs x JOIN members a ON a.id = x.agent_id
		WHERE x.agent_id = $1 AND x.task_id = $2 AND x.started_at IS NOT NULL
		  AND COALESCE(x.wake_by, (SELECT m.author_id FROM messages m WHERE m.id = x.message_id), CASE WHEN x.reason = 'schedule' THEN a.owner_id END) IS NOT NULL
		ORDER BY x.created_at DESC LIMIT 1`, agentID, taskID).Scan(&id)
	if err == pgx.ErrNoRows || id == agentID {
		return "", nil
	}
	return id, err
}

// taskDirectors are the members whose changes to task taskID ask agentID
// to act on it now: who changed the status, for one that names it
// (approved, needs_review, ...), with who made it the reviewer; or else who
// assigned it the task, or whom it claimed the task for. text is who
// wrote the task's title and body, and note who wrote its status note.
func taskDirectors(ctx context.Context, q querier, taskID, agentID string) (ds []string, text, note string, err error) {
	var status, assigned, reviewer, by string
	var claimed bool
	err = q.QueryRow(ctx, `SELECT status, COALESCE(assigned_by::text, ''), COALESCE(reviewer_by::text, ''), COALESCE(status_by::text, ''),
			COALESCE(text_by::text, ''), COALESCE(status_note_by::text, ''), claimed_member_id IS NOT DISTINCT FROM $2::uuid
		FROM tasks WHERE id = $1`, taskID, agentID).Scan(&status, &assigned, &reviewer, &by, &text, &note, &claimed)
	if err != nil {
		return nil, "", "", notFound(err)
	}
	var first, second string
	switch status {
	case "needs_review", "in_review":
		first, second = by, reviewer
	case "approved", "changes_requested":
		first = by
	default:
		if first, second = assigned, by; claimed {
			first = agentID
		}
	}
	if first == agentID {
		if first, err = runOrigin(ctx, q, agentID, taskID); err != nil {
			return nil, "", "", err
		}
	}
	ds = []string{first}
	if second != "" && second != agentID && second != first {
		ds = append(ds, second)
	}
	return ds, text, note, nil
}

// taskWriter is who wrote task taskID's title and body ("" unknown).
func (s *Store) taskWriter(ctx context.Context, taskID string) (string, error) {
	var by string
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(text_by::text, '') FROM tasks WHERE id = $1`, taskID).Scan(&by)
	return by, notFound(err)
}

// MayWake reports whether by may wake memberID in roomID: always for
// anyone but a hosted agent there. handle is the member's.
func (s *Store) MayWake(ctx context.Context, roomID, memberID, by string) (ok bool, handle string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT m.handle, m.id = $3::uuid OR `+wakeAllowedSQL("rm", "g", "m", "$3::uuid", "(SELECT COALESCE(owner_id, id) FROM members WHERE id = $3::uuid)")+`
		FROM members m JOIN agents g ON g.member_id = m.id JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $1
		WHERE m.id = $2 AND m.kind = 'agent'`, roomID, memberID, by).Scan(&handle, &ok)
	if err == pgx.ErrNoRows {
		return true, "", nil
	}
	return ok, handle, err
}

// RunWake is who a rule's run runID is shown as from: the member whose
// change woke it, or "" for Agora itself (more than one person's words,
// or not known).
func (s *Store) RunWake(ctx context.Context, runID string) (string, error) {
	var by string
	err := s.Pool.QueryRow(ctx, `SELECT CASE WHEN wake_mixed THEN '' ELSE COALESCE(wake_by::text, '') END FROM agent_runs WHERE id = $1`, runID).Scan(&by)
	return by, notFound(err)
}
