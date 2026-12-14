package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Kolonnade/Agora/internal/mention"
)

// Author is who wrote something.
type Author struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Avatar string `json:"avatar,omitempty"`
	Kind   string `json:"kind"`
}

// Via names the API key a message was posted with.
type Via struct {
	KeyID string `json:"key_id,omitempty"`
	Label string `json:"label"`
	// Restricted marks a restricted schedule's request (0162): the run
	// starts as one that has read a connected server's content.
	Restricted bool `json:"restricted,omitempty"`
}

// Message is a message with everything needed to show it.
type Message struct {
	ID       string  `json:"id"`
	RoomID   string  `json:"room_id"`
	Room     string  `json:"room"`
	Seq      int64   `json:"seq"`
	ThreadID *string `json:"thread_id"`
	Author   Author  `json:"author"`
	Via      *Via    `json:"via"`
	// ViaSession is the interactive session the message was posted from
	// (0058): "<harness>:<presence session id>:<harness session id>",
	// only for a person's own key; "" otherwise.
	ViaSession  string     `json:"via_session,omitempty"`
	Body        string     `json:"body"`
	Mentions    []string   `json:"mentions"`
	Attachments []Asset    `json:"attachments"`
	ReplyCount  int        `json:"reply_count"`
	LastReplyAt *time.Time `json:"last_reply_at"`
	Hop         int        `json:"hop"`
	NeedsHuman  bool       `json:"needs_human"`
	// HeldReason says why the message's agent wakes were held for a person
	// when it was not the hop limit or budget ("going in circles").
	HeldReason string `json:"held_reason,omitempty"`
	// Held are the handles of the agents whose wake this message held for a
	// person: the room owner or their owner can let them continue.
	Held      []string   `json:"held,omitempty"`
	Task      *Task      `json:"task,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	EditedAt  *time.Time `json:"edited_at"`
	Deleted   bool       `json:"deleted"`
}

var msgCols = `m.id, m.room_id, r.slug, m.seq, m.thread_id, a.id, a.handle, a.name, ` + avatarExpr("a") + `, a.kind, m.via_key_id, m.via_label,
	m.body, m.reply_count, m.last_reply_at, m.hop, m.needs_human, m.created_at, m.edited_at, m.deleted_at IS NOT NULL, m.held_reason, m.via_session,
	COALESCE((SELECT array_agg(hm.handle ORDER BY hm.handle) FROM members hm WHERE hm.id = ANY(m.held_agents)), '{}') AS held_handles`

const msgFrom = ` FROM messages m JOIN rooms r ON r.id = m.room_id JOIN members a ON a.id = m.author_id`

func scanMessage(row pgx.Row) (Message, error) {
	var (
		m     Message
		keyID *string
		label string
	)
	err := row.Scan(&m.ID, &m.RoomID, &m.Room, &m.Seq, &m.ThreadID, &m.Author.ID, &m.Author.Handle, &m.Author.Name, &m.Author.Avatar, &m.Author.Kind,
		&keyID, &label, &m.Body, &m.ReplyCount, &m.LastReplyAt, &m.Hop, &m.NeedsHuman, &m.CreatedAt, &m.EditedAt, &m.Deleted, &m.HeldReason, &m.ViaSession, &m.Held)
	if err != nil {
		return m, notFound(err)
	}
	if label != "" {
		m.Via = &Via{Label: label}
		if keyID != nil {
			m.Via.KeyID = *keyID
		}
	}
	m.Mentions = []string{}
	if m.Deleted {
		m.Body = ""
	} else {
		for _, mm := range mention.Parse(m.Body) {
			m.Mentions = append(m.Mentions, mm.String())
		}
	}
	m.Attachments = []Asset{}
	return m, nil
}

// fill loads attachments and tasks for a page of messages.
func (s *Store) fill(ctx context.Context, q querier, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	ids := make([]string, len(msgs))
	idx := map[string]int{}
	for i, m := range msgs {
		ids[i] = m.ID
		idx[m.ID] = i
	}
	rows, err := q.Query(ctx, `SELECT ma.message_id, `+assetCols+` FROM message_assets ma JOIN assets s ON s.id = ma.asset_id
		WHERE ma.message_id = ANY($1::uuid[]) ORDER BY ma.position`, ids)
	if err != nil {
		return err
	}
	for rows.Next() {
		var mid string
		a, err := scanAssetWith(rows, &mid)
		if err != nil {
			rows.Close()
			return err
		}
		if !msgs[idx[mid]].Deleted {
			msgs[idx[mid]].Attachments = append(msgs[idx[mid]].Attachments, a)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	tasks, err := s.tasksWhere(ctx, q, `t.message_id = ANY($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	for i := range tasks {
		t := tasks[i]
		msgs[idx[t.MessageID]].Task = &t
	}
	return nil
}

// MessageByID returns one message.
func (s *Store) MessageByID(ctx context.Context, id string) (Message, error) {
	m, err := scanMessage(s.Pool.QueryRow(ctx, `SELECT `+msgCols+msgFrom+` WHERE m.id = $1 AND r.status = 'active'`, id))
	if err != nil {
		return m, err
	}
	ms := []Message{m}
	err = s.fill(ctx, s.Pool, ms)
	return ms[0], err
}

// ListOptions pages through messages. With Since set, messages after that seq
// come oldest first; otherwise the latest Limit before Before (or the end).
type ListOptions struct {
	ThreadID string
	Since    int64
	Before   int64
	Limit    int
	// NotBefore leaves out messages created before it (0025: a run's
	// context reads only recent activity). Zero: no limit.
	NotBefore time.Time
}

// ListMessages lists top-level messages in a room, or a thread's replies.
func (s *Store) ListMessages(ctx context.Context, roomID string, o ListOptions) ([]Message, error) {
	if o.Limit <= 0 || o.Limit > 200 {
		o.Limit = 50
	}
	where := ` WHERE m.room_id = $1 AND m.thread_id IS NULL`
	args := []any{roomID}
	if o.ThreadID != "" {
		where = ` WHERE m.room_id = $1 AND m.thread_id = $2`
		args = append(args, o.ThreadID)
	}
	if !o.NotBefore.IsZero() {
		args = append(args, o.NotBefore)
		where += ` AND m.created_at >= $` + itoa(int64(len(args)))
	}
	var sql string
	if o.Since > 0 {
		args = append(args, o.Since, o.Limit)
		sql = `SELECT ` + msgCols + msgFrom + where + ` AND m.seq > $` + itoa(int64(len(args)-1)) + ` ORDER BY m.seq LIMIT $` + itoa(int64(len(args)))
	} else {
		before := o.Before
		if before <= 0 {
			before = 1 << 62
		}
		args = append(args, before, o.Limit)
		sql = `SELECT * FROM (SELECT ` + msgCols + msgFrom + where + ` AND m.seq < $` + itoa(int64(len(args)-1)) +
			` ORDER BY m.seq DESC LIMIT $` + itoa(int64(len(args))) + `) page ORDER BY seq`
	}
	rows, err := s.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	msgs, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Message, error) { return scanMessage(r) })
	if err != nil {
		return nil, err
	}
	return msgs, s.fill(ctx, s.Pool, msgs)
}

// Post is a new message.
type Post struct {
	RoomID   string
	AuthorID string
	KeyID    string
	KeyLabel string
	// ViaSession is the session the message comes from (0058); the API
	// sets it only for a person's own key, validated.
	ViaSession string
	// PersonKey: posted with a person's own API key (kolo post, a script,
	// their own Claude Code session; not a hosted agent's run token, an
	// agent's key or a runner key), mentioning no key (@handle/label: keys
	// mentioning keys are agents handing off). It is the person speaking,
	// as on the web (0105): no agent hop, no hand-off guard, and its
	// mentions wake as a person's do. The API sets it.
	PersonKey bool
	// Routed: someone else decides who answers this person's unmentioned
	// reply in a thread (0104): System 1, which falls back to the thread's
	// starter (or the task's worker) when it is down or unsure, or the
	// pipeline, for a task note with a status change. PostMessage then
	// wakes none of the thread's agents itself. Without it (System 1 off),
	// PostMessage wakes that fallback agent itself.
	Routed   bool
	Body     string
	ThreadID string
	AssetIDs []string
	// Hold lists agents this message must not wake (System 1's guard on
	// agents waking agents). When one is held and HoldReason is set, the
	// message is flagged needs_human with that reason; with no reason the
	// wake is just dropped (a wrap-up, thanks or status report).
	Hold       map[string]bool
	HoldReason string
	// Attention: the message asks a person to decide or act (0139). It is
	// flagged needs_human with this text, and AttentionTo (member ids;
	// people only count) are told at once, whatever they are doing.
	// AttentionTask is the task it is about, if any.
	Attention     string
	AttentionTo   []string
	AttentionTask string
	// NoHop: this message does not add an agent hop (a task's
	// announcement).
	NoHop bool
	// Check: a lull check (lull.go) posted by the server on the team
	// owner's behalf. It starts a new agent chain (hop 1), its wakes are
	// runs with reason "check", and they go through the same limits as a
	// key-posted message's: the hop limit, the room budget, the agent's
	// daily runs and held wakes.
	Check bool
	// Notice: bookkeeping the room should see (a pin added, edited or
	// removed). It wakes nobody, delivers no mentions or thread notices,
	// and never adds an agent hop.
	Notice bool
	// System: the server's own notice about the room's retirement (0024),
	// the one kind of message a retired room still takes. Use with Notice.
	System bool
	// PastLimitHop: System 1 judged this agent hand-off the next step of
	// real work although it is past the room's hop limit (0036), at this
	// hop. PostMessage lets its agent wakes through only when the room has
	// agent_hops_check on, the message's hop is exactly this one, it is not
	// in a task's thread, and the hop is within HopCeiling. 0 (the default,
	// and whenever System 1 is off, down, slow or unsure) holds it.
	PastLimitHop int
	// SequenceHop: System 1 found this agent hand-off to be the next turn
	// in a sequence a person asked for ("start with @joey then call on the
	// next agent", 0084), to an agent that hasn't had its turn, at this hop.
	// PostMessage lets its wakes through past the room's hop limit when the
	// message's hop is exactly this one, it is not in a task's thread, and
	// the hop is within HopCeiling. 0 holds it as usual.
	SequenceHop int
	// Announce: this message announces a task (CreateTask, MoveTask). The
	// runs it starts are in the task's thread (the message's own, or the
	// thread it is posted in), so the room's running indicator shows there
	// (0045), and belong to TaskID; CreateTask sets their task_id once the
	// task is stored.
	Announce bool
	// Assign is a hosted agent this message assigns a task to (0045): it
	// is woken with reason "assignment", through the same limits as a
	// mention (its wake policy, Hold, the hop limit or the task's review
	// rounds, the room budget, its daily runs), and its run is in the
	// task's thread with TaskID. A Notice with Assign wakes only Assign.
	Assign string
	// TaskID is the task Announce or Assign is about, once it is stored.
	TaskID string
	// AssignTeam is the team of the task Assign is about, when the task
	// is not stored yet (its announcement, 0192).
	AssignTeam string
	// Continue: Assign's wake is a continue run on the task (0060), with
	// reason "continue" instead of "assignment".
	Continue bool
}

// fromPerson reports whether p is a person speaking: typed on the web, or
// posted with their own key (PersonKey, 0105), including from their
// interactive session (ViaSession, 0068). A lull check or a run end's line,
// which the server posts on a person's behalf, is not.
func (p Post) fromPerson() bool {
	return !p.Check && (p.KeyID == "" || p.ViaSession != "" || p.PersonKey)
}

// Limits on agents waking agents.
type Limits struct {
	MaxHops    int // consecutive key-posted messages before key mentions stop being delivered
	RoomBudget int // key-to-key deliveries per room per 10 minutes
	// MaxReviewRounds: in a task's thread, agent hand-offs don't count
	// hops; they are held once the task has gone back for changes
	// (needs_review → open) more than this many times. 0 means 3.
	MaxReviewRounds int
	// allowHop is a hop past MaxHops that System 1 let through
	// (Post.PastLimitHop), set by PostMessage only.
	allowHop int
}

// HopCeiling is the most agent turns in a row any judgment can allow:
// twice the room's hop limit. Past it every agent wake is held for a
// person, whatever System 1 says (0036).
func HopCeiling(maxHops int) int { return 2 * max(maxHops, 0) }

// pastLimit reports whether hop is past the hop limit and not let through.
func (l Limits) pastLimit(hop int) bool {
	return hop > l.MaxHops && (l.allowHop == 0 || hop != l.allowHop)
}

func (l Limits) reviewRounds() int {
	if l.MaxReviewRounds <= 0 {
		return 3
	}
	return l.MaxReviewRounds
}

// taskThread is the task whose announcement a message replies to.
type taskThread struct {
	id, title string
	rounds    int
	// assignee: who works the task, by member id: whoever claimed it,
	// else its assignee; "" for neither.
	assignee string
}

// reason says which limit held a message's wakes.
func (l Limits) reason(hop int, task *taskThread) string {
	if task != nil && task.rounds > l.reviewRounds() {
		return fmt.Sprintf("task %q went back for changes %d times (the limit is %d)", task.title, task.rounds, l.reviewRounds())
	}
	if task == nil && l.MaxHops >= 0 && l.pastLimit(hop) {
		return fmt.Sprintf("%d agent turns in a row (this room allows %d)", hop, l.MaxHops)
	}
	return fmt.Sprintf("this room's budget for agents waking agents (%d in 10 minutes) is used up", l.RoomBudget)
}

func nilIfEmpty(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	return ids
}

// DefaultLimits are the proposal's defaults.
// MaxHops is 6: a lead → worker → reviewer → worker → reviewer loop takes
// 4 or 5 turns, and unrelated agent work at a room's top level shares one
// count. System 1's guard and the room budget catch agents going in circles.
var DefaultLimits = Limits{MaxHops: 6, RoomBudget: 30}

// ForRoom applies a room's own settings (nil keeps l's).
func (l Limits) ForRoom(hops, budget *int) Limits {
	if hops != nil {
		l.MaxHops = *hops
	}
	if budget != nil {
		l.RoomBudget = *budget
	}
	return l
}

// taskOf is the task whose announcement threadID is, if any.
func taskOf(ctx context.Context, q querier, threadID string) (*taskThread, error) {
	if threadID == "" {
		return nil, nil
	}
	var t taskThread
	err := q.QueryRow(ctx, `SELECT id, title, review_rounds, COALESCE(COALESCE(claimed_member_id, assignee_member_id)::text, '') FROM tasks WHERE message_id = $1`, threadID).
		Scan(&t.id, &t.title, &t.rounds, &t.assignee)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// nextHop is the hop a new post would get. Hops count turns between
// speakers, not messages: a key-posted message continues the chain one hop
// past the previous key-posted message, unless the same author wrote that
// one too (an agent posting several messages in one run is one turn), or
// this is a task's announcement (NoHop), which never adds a hop. A reply in
// a task's thread is a hand-off about that task: it doesn't add a hop, and
// the task's review rounds cap it instead.
func nextHop(ctx context.Context, q querier, p Post, inTask bool) (int, error) {
	noHop := p.NoHop || p.Notice || inTask
	if p.Check {
		return 1, nil
	}
	// A person's own message starts no agent chain: from the web, or
	// through their own key (0105), from their interactive session too
	// (0068).
	if p.fromPerson() {
		return 0, nil
	}
	var prevHop int
	var prevKey bool
	var prevAuthor string
	err := q.QueryRow(ctx, `SELECT hop, via_key_id IS NOT NULL OR via_label <> '', author_id::text FROM messages
		WHERE room_id = $1 AND (CASE WHEN $2 = '' THEN thread_id IS NULL ELSE (thread_id::text = $2 OR id::text = $2) END)
		ORDER BY seq DESC LIMIT 1`, p.RoomID, p.ThreadID).Scan(&prevHop, &prevKey, &prevAuthor)
	if err != nil && err != pgx.ErrNoRows {
		return 0, err
	}
	switch {
	case prevKey && (prevAuthor == p.AuthorID || noHop):
		return max(prevHop, 1), nil
	case prevKey:
		return prevHop + 1, nil
	case noHop:
		return 0, nil
	default:
		return 1, nil
	}
}

// HopInfo is where a post would stand against its room's hop limit.
type HopInfo struct {
	Hop     int  // the hop the post would get
	Limit   int  // the room's hop limit
	Ceiling int  // HopCeiling(Limit)
	Check   bool // the room asks System 1 at the limit (agent_hops_check)
	Task    bool // a reply in a task's thread: review rounds cap it, not hops
}

// PastLimit reports whether the post's agent wakes would be held by the
// hop limit.
func (h HopInfo) PastLimit() bool { return !h.Task && h.Hop > h.Limit }

// NextHop works out, before a post is stored, the hop it would get and its
// room's limit, so System 1 can judge a hand-off past the limit. It is
// advisory: PostMessage works the hop out again in its transaction.
func (s *Store) NextHop(ctx context.Context, p Post, lim Limits) (HopInfo, error) {
	var hops, budget *int
	var h HopInfo
	if err := s.Pool.QueryRow(ctx, `SELECT agent_hops, agent_budget, agent_hops_check FROM rooms WHERE id = $1`, p.RoomID).
		Scan(&hops, &budget, &h.Check); err != nil {
		return h, notFound(err)
	}
	h.Limit = lim.ForRoom(hops, budget).MaxHops
	h.Ceiling = HopCeiling(h.Limit)
	task, err := taskOf(ctx, s.Pool, p.ThreadID)
	if err != nil {
		return h, err
	}
	h.Task = task != nil
	h.Hop, err = nextHop(ctx, s.Pool, p, h.Task)
	return h, err
}

// PostMessage stores a message, links its attachments, and delivers its
// mentions and thread-reply notices, all in one transaction.
func (s *Store) PostMessage(ctx context.Context, p Post, lim Limits) (Message, error) {
	var out Message
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = s.postTx(ctx, tx, p, lim)
		return err
	})
	if err == nil && p.Attention != "" {
		s.kickPush()
	}
	return out, err
}

// postTx is PostMessage inside tx.
func (s *Store) postTx(ctx context.Context, tx pgx.Tx, p Post, lim Limits) (Message, error) {
	var out Message
	err := func() error {
		var seq int64
		var hops, budget *int
		var hopsCheck bool
		if !p.System {
			if err := writable(ctx, tx, p.RoomID); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `UPDATE rooms SET last_seq = last_seq + 1 WHERE id = $1 AND status = 'active' RETURNING last_seq, agent_hops, agent_budget, agent_hops_check`,
			p.RoomID).Scan(&seq, &hops, &budget, &hopsCheck); err != nil {
			return notFound(err)
		}
		lim = lim.ForRoom(hops, budget)
		// Only a person's key is the person speaking (0105).
		if p.PersonKey {
			var kind string
			if err := tx.QueryRow(ctx, `SELECT kind FROM members WHERE id = $1`, p.AuthorID).Scan(&kind); err != nil {
				return notFound(err)
			}
			p.PersonKey = kind == "person"
		}
		// Thread parent must be a live top-level message in this room.
		var parentAuthor, parentKey string
		if p.ThreadID != "" {
			err := tx.QueryRow(ctx, `UPDATE messages SET reply_count = reply_count + 1, last_reply_at = now()
				WHERE id = $1 AND room_id = $2 AND thread_id IS NULL AND deleted_at IS NULL
				RETURNING author_id, COALESCE(via_key_id::text, '')`, p.ThreadID, p.RoomID).Scan(&parentAuthor, &parentKey)
			if err != nil {
				return notFound(err)
			}
		}
		task, err := taskOf(ctx, tx, p.ThreadID)
		if err != nil {
			return err
		}
		hop, err := nextHop(ctx, tx, p, task != nil)
		if err != nil {
			return err
		}
		// System 1 judged this hand-off past the hop limit worth waking
		// (0036): only in a room that asked for it, at the hop it judged,
		// and never past the ceiling.
		if p.PastLimitHop > 0 && hopsCheck && task == nil && hop == p.PastLimitHop &&
			hop > lim.MaxHops && hop <= HopCeiling(lim.MaxHops) {
			lim.allowHop = hop
		}
		// The next turn in a sequence a person asked for (0084): at the hop
		// System 1 judged, never past the ceiling.
		if p.SequenceHop > 0 && task == nil && hop == p.SequenceHop && hop > lim.MaxHops && hop <= HopCeiling(lim.MaxHops) {
			lim.allowHop = hop
		}
		// A scheduled run's messages are labelled with its schedule (0126).
		if sl, err := scheduleLabelFor(ctx, tx, p.KeyID); err != nil {
			return err
		} else if sl != "" {
			p.KeyLabel = sl
		}
		var id string
		err = tx.QueryRow(ctx, `INSERT INTO messages (room_id, seq, thread_id, author_id, via_key_id, via_label, body, hop, via_session)
			VALUES ($1, $2, NULLIF($3,'')::uuid, $4, NULLIF($5,'')::uuid, $6, $7, $8, $9) RETURNING id`,
			p.RoomID, seq, p.ThreadID, p.AuthorID, p.KeyID, p.KeyLabel, p.Body, hop, p.ViaSession).Scan(&id)
		if err != nil {
			return err
		}
		for i, aid := range p.AssetIDs {
			tag, err := tx.Exec(ctx, `INSERT INTO message_assets (message_id, asset_id, position)
				SELECT $1, id, $3 FROM assets WHERE id = $2 AND room_id = $4 AND uploader_id = $5 AND status = 'ready'
				ON CONFLICT DO NOTHING`, id, aid, i, p.RoomID, p.AuthorID)
			if err != nil {
				return notFound(err)
			}
			if tag.RowsAffected() == 0 {
				return ErrNotFound
			}
		}

		var needsHuman, guarded bool
		var heldIDs, guardIDs []string
		// A notice wakes nobody, except the hosted agent it assigns a task
		// to (0045).
		if !p.Notice || p.Assign != "" {
			needsHuman, guarded, heldIDs, guardIDs, err = s.deliverMentions(ctx, tx, id, p, hop, lim, task, parentAuthor, parentKey)
			if err != nil {
				return err
			}
		}
		// Away notifications: the people this message addresses (their
		// inbox got it), and everyone else at the "all" level. Lull checks
		// and notices wake nobody, so they notify nobody either.
		if !p.Notice && !p.Check {
			if err := s.notifyAwayFromInbox(ctx, tx, id, p.RoomID, p.AuthorID); err != nil {
				return err
			}
		}
		// The in-app feed (0030): everyone in the room not viewing it.
		// Notices wake nobody and make no entries.
		if !p.Notice {
			if err := s.feedMessage(ctx, tx, id, p.RoomID, p.AuthorID, p.ThreadID, seq); err != nil {
				return err
			}
		}
		reason := ""
		heldAgents := slices.Clone(heldIDs)
		if needsHuman {
			reason = lim.reason(hop, task)
		}
		if guarded && p.HoldReason != "" {
			needsHuman, reason = true, p.HoldReason
			heldAgents = append(heldAgents, guardIDs...)
		}
		if needsHuman {
			if _, err := tx.Exec(ctx, `UPDATE messages SET needs_human = true, held_reason = $2, held_agents = $3 WHERE id = $1`,
				id, reason, nilIfEmpty(heldAgents)); err != nil {
				return err
			}
			// Tell the held agents' owners, who can let them continue.
			if len(heldAgents) > 0 {
				rows, err := tx.Query(ctx, `SELECT DISTINCT owner_id::text FROM members WHERE id = ANY($1::uuid[]) AND owner_id IS NOT NULL`, heldAgents)
				if err != nil {
					return err
				}
				owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err
				}
				for _, o := range owners {
					if err := insertInbox(ctx, tx, recipient{memberID: o, reason: "held"}, p.RoomID, id, ""); err != nil {
						return err
					}
				}
			}
		}
		if p.Attention != "" {
			if err := s.attentionTx(ctx, tx, id, p.RoomID, p.AttentionTask, p.Attention, p.AttentionTo); err != nil {
				return err
			}
		}
		out, err = scanMessage(tx.QueryRow(ctx, `SELECT `+msgCols+msgFrom+` WHERE m.id = $1`, id))
		if err != nil {
			return err
		}
		ms := []Message{out}
		if err := s.fill(ctx, tx, ms); err != nil {
			return err
		}
		out = ms[0]
		if _, err := emit(ctx, tx, p.RoomID, "", "message.created", out); err != nil {
			return err
		}
		if p.ThreadID != "" {
			var rc int
			_ = tx.QueryRow(ctx, `SELECT reply_count FROM messages WHERE id = $1`, p.ThreadID).Scan(&rc)
			if _, err := emit(ctx, tx, p.RoomID, "", "thread.updated", map[string]any{"room": out.Room, "thread_id": p.ThreadID, "reply_count": rc}); err != nil {
				return err
			}
		}
		return nil
	}()
	return out, err
}

type recipient struct {
	memberID string
	keyID    string
	reason   string
	agent    bool // a hosted agent: gets a run, not an inbox item
}

// deliverMentions writes inbox rows for everyone a new message addresses. It
// reports whether a key mention was held back by the hop limit or the room
// budget, which flags the message as needing a human, and whether an agent
// wake was held by p.Hold.
func (s *Store) deliverMentions(ctx context.Context, tx pgx.Tx, msgID string, p Post, hop int, lim Limits, task *taskThread, parentAuthor, parentKey string) (held, guarded bool, heldIDs, guardIDs []string, err error) {
	var recips []recipient
	seen := map[string]bool{}
	add := func(r recipient) {
		k := r.memberID + "/" + r.keyID
		if seen[k] {
			return
		}
		// Never notify the sender of their own message, and an agent never
		// wakes itself.
		if r.keyID == "" && r.memberID == p.AuthorID && (p.KeyID == "" || r.agent) {
			return
		}
		if r.keyID != "" && r.keyID == p.KeyID {
			return
		}
		seen[k] = true
		recips = append(recips, r)
	}
	keyDeliveryAllowed := func() (bool, error) {
		if p.fromPerson() {
			return true, nil
		}
		if task != nil {
			if task.rounds > lim.reviewRounds() {
				return false, nil
			}
		} else if lim.pastLimit(hop) {
			return false, nil
		}
		var n int
		err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM inbox i JOIN messages m ON m.id = i.message_id
			WHERE i.room_id = $1 AND i.key_id IS NOT NULL AND m.via_label <> '' AND i.created_at > now() - interval '10 minutes')
			+ (SELECT count(*) FROM agent_runs x JOIN messages m ON m.id = x.message_id
			WHERE x.room_id = $1 AND m.via_label <> '' AND x.created_at > now() - interval '10 minutes')`, p.RoomID).Scan(&n)
		return n < lim.RoomBudget, err
	}
	// The person behind the author: themselves, or an agent's owner.
	authorOwner := p.AuthorID
	if err := tx.QueryRow(ctx, `SELECT COALESCE(owner_id, id)::text FROM members WHERE id = $1`, p.AuthorID).Scan(&authorOwner); err != nil {
		return false, false, nil, nil, err
	}
	// wake decides whether a hosted agent hears this message. An
	// assignment (not a continue) is a fact, not a hand-off to judge
	// (0157): neither System 1's guard nor the hop limit or the room's
	// budget holds it, as with the status wakes it starts (0153).
	wake := func(agentID, owner, policy, reason string) error {
		if agentID == p.AuthorID {
			return nil
		}
		if policy == "owner" && authorOwner != owner {
			return nil
		}
		if policy == "owner_only" && p.AuthorID != owner {
			// Only messages its owner posts (0107): no agent, the
			// owner's own included, and no one else.
			return nil
		}
		if slices.Contains(heldIDs, agentID) || slices.Contains(guardIDs, agentID) {
			// Already held by this message (an assignee also mentioned).
			return nil
		}
		if reason == "assignment" && agentID == p.Assign {
			add(recipient{memberID: agentID, reason: reason, agent: true})
			return nil
		}
		if p.Hold[agentID] {
			guarded = true
			guardIDs = append(guardIDs, agentID)
			return nil
		}
		ok, err := keyDeliveryAllowed()
		if err != nil {
			return err
		}
		if !ok {
			held = true
			heldIDs = append(heldIDs, agentID)
			return nil
		}
		add(recipient{memberID: agentID, reason: reason, agent: true})
		return nil
	}
	// agentIn looks up an active agent (with an active owner) in this room.
	agentIn := func(where string, arg any) (id, owner, policy string, ok bool, err error) {
		err = tx.QueryRow(ctx, `SELECT m.id, m.owner_id, `+wakePolicySQL("rm", "g")+` FROM members m
			JOIN agents g ON g.member_id = m.id JOIN members o ON o.id = m.owner_id
			JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
			WHERE `+where+` AND m.status = 'active' AND o.status = 'active'`, arg, p.RoomID).Scan(&id, &owner, &policy)
		if err == pgx.ErrNoRows {
			return "", "", "", false, nil
		}
		return id, owner, policy, err == nil, err
	}

	// An assignment wakes a hosted agent assignee as a mention would
	// (0045). It goes first, so a mention of the same agent in the body is
	// the same wake.
	if p.Assign != "" {
		if aid, owner, policy, ok, err := agentIn(`m.id = $1`, p.Assign); err != nil {
			return false, false, nil, nil, err
		} else if ok {
			reason := "assignment"
			if p.Continue {
				reason = "continue"
			}
			if err := wake(aid, owner, policy, reason); err != nil {
				return false, false, nil, nil, err
			}
		}
	}
	mentions := mention.Parse(p.Body)
	if p.Notice {
		mentions, parentAuthor = nil, ""
	}
	for _, mm := range mentions {
		if mm.Label == "" {
			if aid, owner, policy, ok, err := agentIn(`m.handle = $1`, mm.Handle); err != nil {
				return false, false, nil, nil, err
			} else if ok {
				reason := "mention"
				if p.Check {
					reason = "check"
				}
				if err := wake(aid, owner, policy, reason); err != nil {
					return false, false, nil, nil, err
				}
				continue
			}
			var mid string
			err := tx.QueryRow(ctx, `SELECT m.id FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
				WHERE m.handle = agora_current_handle($1) AND m.status = 'active'`, mm.Handle, p.RoomID).Scan(&mid)
			if err == pgx.ErrNoRows {
				continue
			}
			if err != nil {
				return false, false, nil, nil, err
			}
			add(recipient{memberID: mid, reason: "mention"})
			continue
		}
		var (
			kid, mid, policy string
			scopes           []string
			rooms            []string
		)
		err := tx.QueryRow(ctx, `SELECT k.id, k.member_id, k.mention_policy, k.scopes, k.room_ids::text[]
			FROM api_keys k JOIN members m ON m.id = k.member_id
			JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $3
			WHERE m.handle = agora_current_handle($1) AND k.label = $2 AND k.revoked_at IS NULL AND m.status = 'active'
			  AND (k.expires_at IS NULL OR k.expires_at > now())`, mm.Handle, mm.Label, p.RoomID).Scan(&kid, &mid, &policy, &scopes, &rooms)
		if err == pgx.ErrNoRows {
			continue
		}
		if err != nil {
			return false, false, nil, nil, err
		}
		if !contains(scopes, "rooms:read") || (rooms != nil && !contains(rooms, p.RoomID)) {
			continue
		}
		if policy == "owner" && mid != p.AuthorID {
			continue
		}
		ok, err := keyDeliveryAllowed()
		if err != nil {
			return false, false, nil, nil, err
		}
		if !ok {
			held = true
			continue
		}
		add(recipient{memberID: mid, keyID: kid, reason: "mention"})
	}
	// A server check in a thread (a run end's lead wake, 0060) wakes only
	// whom it mentions, not the thread's agents.
	if parentAuthor != "" && !p.Check {
		// Which hosted agent a reply wakes as a reply (0104):
		//   - an agent's (or a program's) reply in a thread an agent
		//     started wakes that agent, through the guard and the limits;
		//   - a person's reply that mentions anyone wakes exactly whom it
		//     mentions (above), no one else in the thread;
		//   - a person's unmentioned reply is System 1's to route (Routed);
		//     without System 1 it wakes the task's assignee in a task's
		//     thread, else the thread's starter. Never every agent there.
		//   - an agent's reply in a task's thread wakes only whom it
		//     mentions (0155): the task's status wakes whoever acts next.
		var replyTo []string
		agentInTask := !p.fromPerson() && task != nil
		switch {
		case agentInTask:
		case !p.fromPerson():
			replyTo = []string{parentAuthor}
		case len(mentions) > 0 || p.Routed:
		default:
			if task != nil && task.assignee != "" {
				replyTo = append(replyTo, task.assignee)
			}
			replyTo = append(replyTo, parentAuthor)
		}
		for _, id := range replyTo {
			aid, owner, policy, isAgent, err := agentIn(`m.id = $1`, id)
			if err != nil {
				return false, false, nil, nil, err
			}
			if isAgent {
				if err := wake(aid, owner, policy, "reply"); err != nil {
					return false, false, nil, nil, err
				}
				break
			}
		}
		var parentKind string
		if err := tx.QueryRow(ctx, `SELECT kind FROM members WHERE id = $1`, parentAuthor).Scan(&parentKind); err != nil {
			return false, false, nil, nil, err
		}
		if parentKind == "agent" || (agentInTask && parentKey != "") {
			// Agents hear replies through runs (above), never the inbox;
			// in a task's thread a key (an agent's session) hears an
			// agent's reply only when mentioned.
		} else if parentKey != "" {
			// Only if that key is still live, may receive notices, and its
			// mention policy lets this author reach it: a reply wakes an
			// agent just as a mention does.
			var reachable bool
			_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM api_keys WHERE id = $1 AND revoked_at IS NULL
				AND (expires_at IS NULL OR expires_at > now()) AND 'rooms:read' = ANY(scopes)
				AND (room_ids IS NULL OR $2::uuid = ANY(room_ids))
				AND (mention_policy = 'room' OR member_id = $3::uuid))`, parentKey, p.RoomID, p.AuthorID).Scan(&reachable)
			if reachable {
				if ok, err := keyDeliveryAllowed(); err != nil {
					return false, false, nil, nil, err
				} else if ok {
					add(recipient{memberID: parentAuthor, keyID: parentKey, reason: "reply"})
				} else {
					held = true
				}
			}
		} else {
			add(recipient{memberID: parentAuthor, reason: "reply"})
		}
	}
	// A top-level message that hands a task to agents runs them in the
	// task's thread, on a copy of the hand-off posted there (0043).
	var handoff *taskHandoff
	if p.ThreadID == "" && !p.Check && !p.NoHop && slices.ContainsFunc(recips, func(r recipient) bool { return r.agent && r.reason == "mention" }) {
		if handoff, err = s.handoffTask(ctx, tx, msgID, p, lim); err != nil {
			return false, false, nil, nil, err
		}
	}
	for _, r := range recips {
		if r.agent {
			room, msg, thread, task := p.RoomID, msgID, p.ThreadID, ""
			switch {
			case handoff != nil && r.reason == "mention":
				if ok, err := handoff.reaches(ctx, tx, r.memberID); err != nil {
					return false, false, nil, nil, err
				} else if ok {
					room, msg, thread, task = handoff.roomID, handoff.messageID, handoff.root, handoff.taskID
				}
			case p.Announce || r.reason == "assignment" || r.reason == "continue":
				// A run on a task's announcement, or an assignment, is in
				// the task's thread (0045).
				if thread == "" {
					thread = msgID
				}
				task = p.TaskID
			}
			if r.reason == "assignment" {
				// Its queue run, pending or running in the room, takes it up
				// (0192).
				if inQueue, err := assignmentInQueue(ctx, tx, r.memberID, room, task, p.AssignTeam); err != nil {
					return false, false, nil, nil, err
				} else if inQueue {
					continue
				}
			}
			if err := insertTaskRun(ctx, tx, r.memberID, room, msg, thread, r.reason, task); err != nil {
				return false, false, nil, nil, err
			}
			continue
		}
		if err := insertInbox(ctx, tx, r, p.RoomID, msgID, ""); err != nil {
			return false, false, nil, nil, err
		}
	}
	return held, guarded, heldIDs, guardIDs, nil
}

func insertInbox(ctx context.Context, tx pgx.Tx, r recipient, roomID, msgID, taskID string) error {
	var inboxID int64
	err := tx.QueryRow(ctx, `INSERT INTO inbox (member_id, key_id, room_id, message_id, task_id, reason, event_id)
		VALUES ($1, NULLIF($2,'')::uuid, $3, NULLIF($4,'')::uuid, NULLIF($5,'')::uuid, $6, 0) RETURNING id`,
		r.memberID, r.keyID, roomID, msgID, taskID, r.reason).Scan(&inboxID)
	if err != nil {
		return err
	}
	evID, err := emit(ctx, tx, roomID, r.memberID, "inbox.item", map[string]any{
		"inbox_id": inboxID, "key_id": r.keyID, "reason": r.reason, "message_id": msgID, "task_id": taskID,
	})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE inbox SET event_id = $2 WHERE id = $1`, inboxID, evID)
	return err
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// EditMessage changes the body of a member's own message.
func (s *Store) EditMessage(ctx context.Context, id, authorID, body string) (Message, error) {
	var out Message
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var roomID string
		err := tx.QueryRow(ctx, `UPDATE messages m SET body = $3, edited_at = now() FROM rooms r
			WHERE m.id = $1 AND m.author_id = $2 AND m.deleted_at IS NULL AND r.id = m.room_id AND r.status = 'active' AND r.retired_at IS NULL
			RETURNING m.room_id`, id, authorID, body).Scan(&roomID)
		if err != nil {
			return notFound(err)
		}
		out, err = scanMessage(tx.QueryRow(ctx, `SELECT `+msgCols+msgFrom+` WHERE m.id = $1`, id))
		if err != nil {
			return err
		}
		ms := []Message{out}
		if err := s.fill(ctx, tx, ms); err != nil {
			return err
		}
		out = ms[0]
		_, err = emit(ctx, tx, roomID, "", "message.updated", out)
		return err
	})
	return out, err
}

// DeleteMessage removes a member's own message, leaving a tombstone so threads
// keep their shape.
func (s *Store) DeleteMessage(ctx context.Context, id, authorID string) error {
	return s.DeleteMessageFor(ctx, id, authorID, "")
}

// DeleteMessageFor deletes a message as selfID, which may delete its own
// messages; with personID set, also that person's messages and those of
// the agents they own (0129: a person deletes their agents' messages, and
// an agent does it when its owner asks). Any other message is ErrNotFound.
func (s *Store) DeleteMessageFor(ctx context.Context, id, selfID, personID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		var roomID, slug string
		var thread *string
		err := tx.QueryRow(ctx, `UPDATE messages m SET body = '', deleted_at = now() FROM rooms r
			WHERE m.id = $1 AND m.deleted_at IS NULL AND r.id = m.room_id AND r.status = 'active' AND r.retired_at IS NULL
			  AND (m.author_id = $2 OR ($3 <> '' AND (m.author_id = $3::uuid
			    OR EXISTS (SELECT 1 FROM members a WHERE a.id = m.author_id AND a.kind = 'agent' AND a.owner_id = $3::uuid))))
			RETURNING m.room_id, r.slug, m.thread_id`, id, selfID, personID).Scan(&roomID, &slug, &thread)
		if err != nil {
			return notFound(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM message_assets WHERE message_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM inbox WHERE message_id = $1`, id); err != nil {
			return err
		}
		// Unsent notification items go; ones already pushed or emailed stay
		// as the record of what was sent.
		if _, err := tx.Exec(ctx, `DELETE FROM notification_items WHERE message_id = $1 AND pushed_at IS NULL AND emailed_at IS NULL`, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, roomID, "", "message.deleted", map[string]any{"room": slug, "id": id, "thread_id": thread})
		return err
	})
}

// ErrNotHeld: the message holds no agent wakes the caller may release.
var ErrNotHeld = errors.New("no held agents you can let continue")

// ContinueHeld lets the agents a message held go on: it starts their runs
// as if the message had just woken them, and restarts the message's agent
// chain (hop 0), so the next agent turns get the room's full allowance.
// The caller must be a person: the room's owner releases every held agent,
// anyone else only the ones they own. It returns the message and the
// handles of the agents it woke.
func (s *Store) ContinueHeld(ctx context.Context, msgID, callerID string) (Message, []string, error) {
	var out Message
	var woke []string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var roomID, threadID string
		var held []string
		if err := tx.QueryRow(ctx, `SELECT room_id, COALESCE(thread_id::text, ''), COALESCE(held_agents::text[], '{}') FROM messages
			WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, msgID).Scan(&roomID, &threadID, &held); err != nil {
			return notFound(err)
		}
		if err := writable(ctx, tx, roomID); err != nil {
			return err
		}
		var kind, role string
		if err := tx.QueryRow(ctx, `SELECT m.kind, COALESCE(rm.role, '') FROM members m
			LEFT JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2 WHERE m.id = $1`, callerID, roomID).Scan(&kind, &role); err != nil {
			return notFound(err)
		}
		if kind != "person" || role == "" {
			return ErrNotHeld
		}
		var release, keep []string
		for _, a := range held {
			var owner string
			if err := tx.QueryRow(ctx, `SELECT COALESCE(owner_id::text, '') FROM members WHERE id = $1`, a).Scan(&owner); err != nil && err != pgx.ErrNoRows {
				return err
			}
			if role == "owner" || owner == callerID {
				release = append(release, a)
			} else {
				keep = append(keep, a)
			}
		}
		if len(release) == 0 {
			return ErrNotHeld
		}
		// Wakes held on a task's announcement run in the task's thread, and
		// its assignee's is an assignment (0045); so is one held on an
		// assignment notice.
		runThread, taskID, assignee := threadID, "", ""
		var body string
		if err := tx.QueryRow(ctx, `SELECT body FROM messages WHERE id = $1`, msgID).Scan(&body); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `SELECT id::text, COALESCE(assignee_member_id::text, '') FROM tasks WHERE message_id = $1`, msgID).Scan(&taskID, &assignee)
		switch {
		case err == nil:
			if runThread == "" {
				runThread = msgID
			}
		case err != pgx.ErrNoRows:
			return err
		}
		for _, a := range release {
			// Only agents still active, with active owners, in the room.
			var handle string
			err := tx.QueryRow(ctx, `SELECT m.handle FROM members m JOIN members o ON o.id = m.owner_id
				JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
				WHERE m.id = $1 AND m.status = 'active' AND o.status = 'active'`, a, roomID).Scan(&handle)
			if err == pgx.ErrNoRows {
				continue
			}
			if err != nil {
				return err
			}
			reason := "mention"
			if (taskID != "" && a == assignee) || strings.HasPrefix(body, AssignedPrefix) {
				reason = "assignment"
			}
			if reason == "assignment" {
				if inQueue, err := assignmentInQueue(ctx, tx, a, roomID, taskID, ""); err != nil {
					return err
				} else if inQueue {
					woke = append(woke, handle)
					continue
				}
			}
			if err := insertTaskRun(ctx, tx, a, roomID, msgID, runThread, reason, taskID); err != nil {
				return err
			}
			woke = append(woke, handle)
		}
		// In a task's thread, the cap is the task's review rounds: start
		// them over.
		if threadID != "" {
			if _, err := tx.Exec(ctx, `UPDATE tasks SET review_rounds = 0 WHERE message_id = $1`, threadID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE messages SET hop = 0, held_agents = $2, needs_human = $3,
			held_reason = CASE WHEN $3 THEN held_reason ELSE '' END WHERE id = $1`, msgID, nilIfEmpty(keep), len(keep) > 0); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE inbox SET acked_at = now() WHERE message_id = $1 AND reason = 'held' AND acked_at IS NULL
			AND ($2 OR member_id = $3)`, msgID, len(keep) == 0, callerID); err != nil {
			return err
		}
		m, err := scanMessage(tx.QueryRow(ctx, `SELECT `+msgCols+msgFrom+` WHERE m.id = $1`, msgID))
		if err != nil {
			return err
		}
		ms := []Message{m}
		if err := s.fill(ctx, tx, ms); err != nil {
			return err
		}
		out = ms[0]
		_, err = emit(ctx, tx, roomID, "", "message.updated", out)
		return err
	})
	return out, woke, err
}

// ParseViaSession splits a message's ViaSession (0058),
// "<harness>:<presence session id>:<harness session id>", into its parts.
// A value of another shape is returned whole as the harness session id.
func ParseViaSession(v string) (harness, presence, session string) {
	parts := strings.SplitN(v, ":", 3)
	if len(parts) != 3 {
		return "", "", v
	}
	return parts[0], parts[1], parts[2]
}
