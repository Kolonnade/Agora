package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// RouteAgent is a hosted agent the router may wake for a message.
type RouteAgent struct {
	ID     string
	Handle string
	Name   string
	Role   string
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
	// Prev are up to 8 earlier messages in the conversation, oldest first:
	// the thread (root first) for a reply, else the room's top level.
	Prev []Message
	// Woke reports that the message already started runs (a mention or a
	// thread reply), which the router leaves alone.
	Woke bool
	// Woken maps each message in Prev to the agents it started runs for.
	Woken map[string][]string
}

// RoutingContext loads what the router needs for msg.
func (s *Store) RoutingContext(ctx context.Context, msg Message) (RouteContext, error) {
	var rc RouteContext
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM agent_runs WHERE message_id = $1)`, msg.ID).Scan(&rc.Woke); err != nil {
		return rc, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT m.id, m.handle, m.name, g.role FROM members m
		JOIN agents g ON g.member_id = m.id JOIN members o ON o.id = m.owner_id
		JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $1
		WHERE m.status = 'active' AND o.status = 'active' AND m.id <> $2
		  AND (g.mention_policy = 'room' OR m.owner_id = (SELECT COALESCE(owner_id, id) FROM members WHERE id = $2))
		  AND `+runnerOnlineSQL("m.owner_id", "g.runtime")+` AND `+underLimitSQL("g")+`
		ORDER BY lower(m.name)`, msg.RoomID, msg.Author.ID)
	if err != nil {
		return rc, err
	}
	rc.Agents, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (RouteAgent, error) {
		var a RouteAgent
		err := r.Scan(&a.ID, &a.Handle, &a.Name, &a.Role)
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
			authorOwner string
			viaKey      bool
			hop         int
			deleted     bool
			woke        bool
		)
		err := tx.QueryRow(ctx, `SELECT COALESCE(a.owner_id, a.id)::text, m.via_key_id IS NOT NULL OR m.via_label <> '', m.hop, m.deleted_at IS NOT NULL,
			EXISTS (SELECT 1 FROM agent_runs WHERE message_id = m.id)
			FROM messages m JOIN members a ON a.id = m.author_id JOIN rooms r ON r.id = m.room_id AND r.status = 'active'
			WHERE m.id = $1 FOR UPDATE OF m`, msg.ID).Scan(&authorOwner, &viaKey, &hop, &deleted, &woke)
		if err != nil {
			return notFound(err)
		}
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
				  AND (g.mention_policy = 'room' OR m.owner_id::text = $4)
				  AND `+runnerOnlineSQL("m.owner_id", "g.runtime")+`)`, id, msg.RoomID, msg.Author.ID, authorOwner).Scan(&ok)
			if err != nil {
				return err
			}
			if !ok {
				continue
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
