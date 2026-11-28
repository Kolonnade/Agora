package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Kolonnade/Agora/internal/mention"
)

// RouteAgent is a hosted agent the router may wake for a message.
type RouteAgent struct {
	ID     string
	Handle string
	Name   string
	Role   string
	// Own is set when the message's author owns the agent (or, for an
	// agent's message, the author's owner does).
	Own bool
}

// RouteContext is what the System 1 router needs to know about a message.
type RouteContext struct {
	// Agents are the room's active agents (with active owners) whose
	// mention policy lets the message's author wake them, except the author.
	// An agent whose owner has no runner online for its runtime, or that has
	// used its daily runs, is left out: it could not answer.
	Agents []RouteAgent
	// People are the display names of the room's other people.
	People []string
	// Persons are the room's other people with their descriptions
	// (0103): whom System 1 may suggest mentioning.
	Persons []RoomPerson
	// Prev are up to 8 earlier messages in the conversation, oldest first:
	// the thread (root first) for a reply, else the room's top level.
	Prev []Message
	// Woke reports that the message already started runs (a mention or a
	// thread reply), which the router leaves alone.
	Woke bool
	// Woken maps each message in Prev to the agents it started runs for.
	Woken map[string][]string
	// RouteAgentMessages: the room lets the router route agents' unmentioned
	// messages (off by default).
	RouteAgentMessages bool
	// Limits are the room's limits on agents waking agents.
	Limits Limits
	// ThreadAgents are the agents (by id) that started or posted in the
	// message's thread: whom System 1 picks from for a person's reply there
	// (0104). Empty at the top level.
	ThreadAgents map[string]bool
	// Fallback is the agent a person's unmentioned reply in a thread wakes
	// when System 1 is down or unsure (0104): in a task's thread, whoever
	// claimed the task, else its assignee; else the thread's starter. Only
	// a hosted agent; "" for none.
	Fallback string
}

// RoutingContext loads what the router needs for msg.
func (s *Store) RoutingContext(ctx context.Context, msg Message) (RouteContext, error) {
	var rc RouteContext
	var hops, budget *int
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs WHERE message_id = $1), r.route_agent_messages, r.agent_hops, r.agent_budget
		FROM rooms r WHERE r.id = $2`, msg.ID, msg.RoomID).Scan(&rc.Woke, &rc.RouteAgentMessages, &hops, &budget); err != nil {
		return rc, notFound(err)
	}
	rc.Limits = DefaultLimits.ForRoom(hops, budget)
	rows, err := s.Pool.Query(ctx, `SELECT m.id, m.handle, m.name, g.role,
		m.owner_id = (SELECT COALESCE(owner_id, id) FROM members WHERE id = $2) FROM members m
		JOIN agents g ON g.member_id = m.id JOIN members o ON o.id = m.owner_id
		JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $1
		WHERE m.status = 'active' AND o.status = 'active' AND m.id <> $2
		  AND (COALESCE(rm.wake_policy, g.mention_policy) = 'room' OR m.owner_id = (SELECT COALESCE(owner_id, id) FROM members WHERE id = $2))
		  AND `+runnerOnlineSQL("m.owner_id", "g.runtime", "g.runner_key_id")+` AND `+underLimitSQL("g")+`
		ORDER BY lower(m.name)`, msg.RoomID, msg.Author.ID)
	if err != nil {
		return rc, err
	}
	rc.Agents, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (RouteAgent, error) {
		var a RouteAgent
		err := r.Scan(&a.ID, &a.Handle, &a.Name, &a.Role, &a.Own)
		return a, err
	})
	if err != nil {
		return rc, err
	}
	rows, err = s.Pool.Query(ctx, `SELECT COALESCE(NULLIF(m.name, ''), m.handle) FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $1
		WHERE m.kind = 'person' AND m.status = 'active' AND m.id <> $2`, msg.RoomID, msg.Author.ID)
	if err != nil {
		return rc, err
	}
	if rc.People, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return rc, err
	}
	if rc.Persons, err = s.RoomPeople(ctx, msg.RoomID, msg.Author.ID); err != nil {
		return rc, err
	}
	if msg.ThreadID != nil {
		root, err := s.MessageByID(ctx, *msg.ThreadID)
		if err != nil {
			return rc, err
		}
		replies, err := s.ListMessages(ctx, msg.RoomID, ListOptions{ThreadID: *msg.ThreadID, Before: msg.Seq, Limit: 7})
		if err != nil {
			return rc, err
		}
		rc.Prev = append([]Message{root}, replies...)
		rows, err := s.Pool.Query(ctx, `SELECT DISTINCT m.author_id::text FROM messages m JOIN members a ON a.id = m.author_id AND a.kind = 'agent'
			WHERE (m.id = $1 OR m.thread_id = $1) AND m.deleted_at IS NULL`, *msg.ThreadID)
		if err != nil {
			return rc, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return rc, err
		}
		rc.ThreadAgents = map[string]bool{}
		for _, id := range ids {
			rc.ThreadAgents[id] = true
		}
		err = s.Pool.QueryRow(ctx, `SELECT COALESCE(
			(SELECT a.id::text FROM tasks t JOIN members a ON a.id = COALESCE(t.claimed_member_id, t.assignee_member_id) AND a.kind = 'agent'
				WHERE t.message_id = $1),
			(SELECT m.author_id::text FROM messages m JOIN members a ON a.id = m.author_id AND a.kind = 'agent' WHERE m.id = $1), '')`,
			*msg.ThreadID).Scan(&rc.Fallback)
		if err != nil {
			return rc, err
		}
	} else {
		if rc.Prev, err = s.ListMessages(ctx, msg.RoomID, ListOptions{Before: msg.Seq, Limit: 8}); err != nil {
			return rc, err
		}
	}
	ids := make([]string, len(rc.Prev))
	for i, m := range rc.Prev {
		ids[i] = m.ID
	}
	rc.Woken = map[string][]string{}
	rows, err = s.Pool.Query(ctx, `SELECT DISTINCT message_id::text, agent_id::text FROM agent_runs WHERE message_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return rc, err
	}
	defer rows.Close()
	for rows.Next() {
		var mid, aid string
		if err := rows.Scan(&mid, &aid); err != nil {
			return rc, err
		}
		rc.Woken[mid] = append(rc.Woken[mid], aid)
	}
	return rc, rows.Err()
}

// RouteBurst is the window for RouteRuns' burst limit.
const RouteBurst = time.Minute

// RouteRuns starts runs with reason "routed" for the agents the router
// picked for msg. It applies the same rules as a mention, again, inside one
// transaction: the agent and its owner are active, the agent is in the room
// and is not the author, its mention policy lets the author wake it, the hop
// limit and room budget hold for key-posted messages, and the message has
// not already woken anyone. An agent is skipped when it already has a
// queued (not yet claimed) run in the same conversation, which will answer
// soon, or when it already got burst routed runs there in the last minute.
// A running run does not count: it will not see the new message. It returns
// the agents that got a run. An agent whose owner has no runner online, or
// that has used its daily runs, is skipped too: a routed run is a guess, so
// it is never left waiting or refused in the room.
func (s *Store) RouteRuns(ctx context.Context, msg Message, agentIDs []string, lim Limits, burst int) ([]string, error) {
	var started []string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var (
			authorOwner    string
			viaKey         bool
			hop            int
			deleted        bool
			woke           bool
			hops, budgetsz *int
		)
		err := tx.QueryRow(ctx, `SELECT COALESCE(a.owner_id, a.id)::text, m.via_key_id IS NOT NULL OR m.via_label <> '', m.hop, m.deleted_at IS NOT NULL,
			EXISTS (SELECT 1 FROM agent_runs WHERE message_id = m.id), r.agent_hops, r.agent_budget
			FROM messages m JOIN members a ON a.id = m.author_id JOIN rooms r ON r.id = m.room_id AND r.status = 'active'
			WHERE m.id = $1 FOR UPDATE OF m`, msg.ID).Scan(&authorOwner, &viaKey, &hop, &deleted, &woke, &hops, &budgetsz)
		if err != nil {
			return notFound(err)
		}
		lim = lim.ForRoom(hops, budgetsz)
		if deleted || woke {
			return nil
		}
		thread := ""
		if msg.ThreadID != nil {
			thread = *msg.ThreadID
		}
		for _, id := range agentIDs {
			var ok bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM members m
				JOIN agents g ON g.member_id = m.id JOIN members o ON o.id = m.owner_id
				JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
				WHERE m.id = $1 AND m.id <> $3 AND m.status = 'active' AND o.status = 'active'
				  AND (COALESCE(rm.wake_policy, g.mention_policy) = 'room' OR m.owner_id::text = $4)
				  AND `+runnerOnlineSQL("m.owner_id", "g.runtime", "g.runner_key_id")+`)`, id, msg.RoomID, msg.Author.ID, authorOwner).Scan(&ok)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			// Two messages routed at once must not both see "no queued run".
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || '/' || $2 || '/' || $3, 0))`, id, msg.RoomID, thread); err != nil {
				return err
			}
			var queued bool
			var recent int
			err = tx.QueryRow(ctx, `SELECT
				EXISTS (SELECT 1 FROM agent_runs WHERE agent_id = $1 AND room_id = $2
					AND thread_id IS NOT DISTINCT FROM NULLIF($3,'')::uuid AND status = 'queued'),
				(SELECT count(*) FROM agent_runs WHERE agent_id = $1 AND room_id = $2
					AND thread_id IS NOT DISTINCT FROM NULLIF($3,'')::uuid AND reason = 'routed'
					AND created_at > now() - make_interval(secs => $4))`,
				id, msg.RoomID, thread, RouteBurst.Seconds()).Scan(&queued, &recent)
			if err != nil {
				return err
			}
			if queued || (burst > 0 && recent >= burst) {
				continue
			}
			if limit, used, err := runBudget(ctx, tx, id); err != nil {
				return err
			} else if limit > 0 && used >= limit {
				continue
			}
			if viaKey {
				if hop > lim.MaxHops {
					return nil
				}
				var n int
				err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM inbox i JOIN messages m ON m.id = i.message_id
					WHERE i.room_id = $1 AND i.key_id IS NOT NULL AND m.via_label <> '' AND i.created_at > now() - interval '10 minutes')
					+ (SELECT count(*) FROM agent_runs x JOIN messages m ON m.id = x.message_id
					WHERE x.room_id = $1 AND m.via_label <> '' AND x.created_at > now() - interval '10 minutes')`, msg.RoomID).Scan(&n)
				if err != nil {
					return err
				}
				if n >= lim.RoomBudget {
					return nil
				}
			}
			if err := insertRun(ctx, tx, id, msg.RoomID, msg.ID, thread, "routed"); err != nil {
				return err
			}
			started = append(started, id)
		}
		return nil
	})
	return started, err
}

// WakeTargets lists the hosted agents a new post would wake by mention or
// by replying in a thread an agent started, or by assigning it a task
// (Post.Assign, 0045): active agents in the room, other than the author. A
// notice wakes only its assignee. Wake policy, hop limit and budget are
// applied later, by PostMessage.
func (s *Store) WakeTargets(ctx context.Context, p Post) ([]RouteAgent, error) {
	var handles []string
	for _, mm := range mention.Parse(p.Body) {
		if mm.Label == "" && !p.Notice {
			handles = append(handles, mm.Handle)
		}
	}
	thread := p.ThreadID
	if p.Notice {
		thread = ""
	}
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT m.id, m.handle, m.name, g.role FROM members m
		JOIN agents g ON g.member_id = m.id JOIN members o ON o.id = m.owner_id
		JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $1
		WHERE m.status = 'active' AND o.status = 'active' AND m.id <> $2
		  AND (m.handle = ANY($3) OR m.id = (SELECT author_id FROM messages WHERE id = NULLIF($4, '')::uuid AND room_id = $1)
			OR m.id = NULLIF($5, '')::uuid)`,
		p.RoomID, p.AuthorID, handles, thread, p.Assign)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RouteAgent, error) {
		var a RouteAgent
		err := r.Scan(&a.ID, &a.Handle, &a.Name, &a.Role)
		return a, err
	})
}

// RunSiblings returns, for the run whose token is keyID, the other agents
// that the same message woke, when a person wrote that message themselves
// (on the web, or with their own key, 0105): one fan-out, such as
// "everyone introduce yourself" routed to every agent. Their replies don't
// wake each other (0084). Empty when the key is not a run token or an
// agent's message woke the run.
func (s *Store) RunSiblings(ctx context.Context, keyID string) (map[string]bool, error) {
	if keyID == "" {
		return nil, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT DISTINCT o.agent_id::text FROM agent_runs x
		JOIN messages t ON t.id = x.message_id
		JOIN members a ON a.id = t.author_id
		JOIN agent_runs o ON o.message_id = t.id
		WHERE x.token_key_id = $1 AND a.kind = 'person' AND ((t.via_key_id IS NULL AND t.via_label = '') OR (t.via_key_id IS NOT NULL AND t.hop = 0))
		  AND o.agent_id <> x.agent_id`, keyID)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// RoomAgentCount is how many active agents (with active owners) are in a
// room: a sequence a person asks for ("go around the room") runs at most
// that many turns.
func (s *Store) RoomAgentCount(ctx context.Context, roomID string) (int, error) {
	var n int
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM members m JOIN agents g ON g.member_id = m.id
		JOIN members o ON o.id = m.owner_id JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $1
		WHERE m.status = 'active' AND o.status = 'active'`, roomID).Scan(&n)
	return n, err
}

// ConversationTail returns the latest messages of a conversation, oldest
// first: a thread (its root first) or the room's top level.
func (s *Store) ConversationTail(ctx context.Context, roomID, threadID string, limit int) ([]Message, error) {
	if threadID == "" {
		return s.ListMessages(ctx, roomID, ListOptions{Limit: limit})
	}
	root, err := s.MessageByID(ctx, threadID)
	if err != nil {
		return nil, err
	}
	replies, err := s.ListMessages(ctx, roomID, ListOptions{ThreadID: threadID, Limit: limit - 1})
	if err != nil {
		return nil, err
	}
	return append([]Message{root}, replies...), nil
}
