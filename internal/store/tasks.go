package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskStatuses are the states a task moves through.
var TaskStatuses = []string{"open", "claimed", "blocked", "needs_review", "needs_build", "in_review", "changes_requested", "approved", "done", "cancelled"}

// WorkingStatuses are the statuses in which the task's claimant (its
// coder, in a pipeline) is the one working it: claimed, and
// changes_requested (sent back by a build, a review or a merge, 0018).
var WorkingStatuses = []string{"claimed", "changes_requested"}

// Task is a unit of work. It belongs to a team, whose members see and work
// it, and is announced as a message in a room (RoomID, Room), whose thread
// holds its discussion.
type Task struct {
	ID        string     `json:"id"`
	TeamID    string     `json:"team_id"`
	Team      string     `json:"team"`
	RoomID    string     `json:"room_id"`
	Room      string     `json:"room"`
	MessageID string     `json:"message_id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Status    string     `json:"status"`
	Assignee  *string    `json:"assignee"` // "handle" or "handle/label"
	ClaimedBy *string    `json:"claimed_by"`
	CreatedBy string     `json:"created_by"`
	DueAt     *time.Time `json:"due_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	// ClaimedAt is when the task was claimed (nil unless claimed or later).
	ClaimedAt *time.Time `json:"claimed_at"`
	// WorkingSince: the task is claimed by a hosted agent that has a run
	// queued or running now, since then. Nil when nobody is working it now.
	WorkingSince *time.Time `json:"working_since"`
	// Progress is the last report_progress of a run working the task now
	// (0064), nil when none has reported.
	Progress *RunProgress `json:"progress,omitempty"`
	// StatusNote is the latest short note from whoever works the task
	// (done, next, blocked on what), with who wrote it and when.
	StatusNote   string     `json:"status_note"`
	StatusNoteAt *time.Time `json:"status_note_at"`
	StatusNoteBy *string    `json:"status_note_by"`
	// Issue is the repository issue (issues/NNNN.md) the task resolves,
	// one task per issue per team (0018), or nil.
	Issue *string `json:"issue"`
	// ReviewRounds counts the times the task went back for changes;
	// BuildFailures the failed builds among them; MergeCommit is the
	// commit the pipeline merged (0018).
	ReviewRounds  int    `json:"review_rounds"`
	BuildFailures int    `json:"build_failures"`
	MergeCommit   string `json:"merge_commit"`
	// ReviewBuild is the passed build under review (a job id), and ReviewCommit
	// the commit it was made from: the only
	// one that a merge takes.
	ReviewBuild  string `json:"review_build,omitempty"`
	ReviewCommit string `json:"review_commit,omitempty"`
	// PipelineRunner is the task's home runner (0055): the computer that
	// holds its worktree, where its build, merge and coder runs go. Nil
	// until a runner first runs its coder.
	PipelineRunner *TaskRunner `json:"pipeline_runner"`
	// Requires are capabilities the agent working the task needs on its
	// computer, such as "tart" (0141).
	Requires []string `json:"requires,omitempty"`
	// Reviewer reviews the task now: its coder picked them when it set
	// needs_review (0152). Reviewers are whom the lead allowed (empty:
	// anyone in the task's room but its coder). The assignee stays the
	// coder throughout.
	Reviewer  *string  `json:"reviewer"`
	Reviewers []string `json:"reviewers"`
	// WaitsOn are the ids of the tasks this one waits on (0156).
	WaitsOn []string `json:"waits_on"`
}

// TaskRunner is a task's home runner as the task shows it.
type TaskRunner struct {
	ID     string `json:"id"` // the runner's key id
	Name   string `json:"name"`
	Online bool   `json:"online"`
	// Moving: a move to this runner is pending (it has not made the
	// worktree yet).
	Moving bool `json:"moving,omitempty"`
}

const taskSelect = `SELECT t.id, t.team_id, tm.slug, t.room_id, r.slug, t.message_id, t.title, t.body, t.status,
	CASE WHEN ak.id IS NOT NULL THEN am.handle || '/' || ak.label WHEN am.id IS NOT NULL THEN am.handle END,
	CASE WHEN ck.id IS NOT NULL THEN cm.handle || '/' || ck.label WHEN cm.id IS NOT NULL THEN cm.handle END,
	cb.handle, t.due_at, t.created_at, t.updated_at, t.claimed_at, wr.since, t.status_note, t.status_note_at, nb.handle,
	t.issue, t.review_rounds, t.build_failures, t.merge_commit, COALESCE(t.review_job_id::text, ''), COALESCE((SELECT j.commit_sha FROM task_jobs j WHERE j.id = t.review_job_id), ''),
	pr.key_id::text, CASE WHEN pr.name <> '' THEN pr.name ELSE pr.hostname END, pr.seen_at,
	(prk.id IS NOT NULL AND prk.revoked_at IS NULL AND (prk.expires_at IS NULL OR prk.expires_at > now())), t.pipeline_move IS NOT NULL,
	pg.progress_at, COALESCE(pg.progress_doing, ''), pg.progress_eta_at, pg.progress_percent, t.requires,
	rv.handle, ARRAY(SELECT x.handle FROM members x WHERE x.id = ANY(t.reviewers) ORDER BY x.handle), t.waits_on::text[]
	FROM tasks t JOIN teams tm ON tm.id = t.team_id JOIN rooms r ON r.id = t.room_id JOIN members cb ON cb.id = t.created_by
	LEFT JOIN runners pr ON pr.key_id = t.pipeline_runner_id LEFT JOIN api_keys prk ON prk.id = pr.key_id
	LEFT JOIN members am ON am.id = t.assignee_member_id LEFT JOIN api_keys ak ON ak.id = t.assignee_key_id
	LEFT JOIN members cm ON cm.id = t.claimed_member_id LEFT JOIN api_keys ck ON ck.id = t.claimed_key_id
	LEFT JOIN members nb ON nb.id = t.status_note_by
	LEFT JOIN members rv ON rv.id = t.reviewer_member_id
	LEFT JOIN LATERAL (SELECT min(COALESCE(x.started_at, x.created_at)) AS since FROM agent_runs x
		WHERE t.status IN ('claimed', 'changes_requested') AND x.agent_id = t.claimed_member_id AND x.status IN ('queued', 'running')) wr ON true
	LEFT JOIN LATERAL (SELECT x.progress_at, x.progress_doing, x.progress_eta_at, x.progress_percent FROM agent_runs x
		WHERE x.progress_task_id = t.id AND x.status = 'running' AND x.progress_at IS NOT NULL ORDER BY x.progress_at DESC LIMIT 1) pg ON true`

func (s *Store) tasksWhere(ctx context.Context, q querier, where string, args ...any) ([]Task, error) {
	rows, err := q.Query(ctx, taskSelect+` WHERE `+where+` ORDER BY t.created_at DESC`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Task, error) {
		var t Task
		var hid, hname *string
		var hseen *time.Time
		var hlive, moving bool
		var pAt, pETA *time.Time
		var pDoing string
		var pPct *int
		err := r.Scan(&t.ID, &t.TeamID, &t.Team, &t.RoomID, &t.Room, &t.MessageID, &t.Title, &t.Body, &t.Status, &t.Assignee, &t.ClaimedBy, &t.CreatedBy, &t.DueAt, &t.CreatedAt, &t.UpdatedAt,
			&t.ClaimedAt, &t.WorkingSince, &t.StatusNote, &t.StatusNoteAt, &t.StatusNoteBy,
			&t.Issue, &t.ReviewRounds, &t.BuildFailures, &t.MergeCommit, &t.ReviewBuild, &t.ReviewCommit, &hid, &hname, &hseen, &hlive, &moving,
			&pAt, &pDoing, &pETA, &pPct, &t.Requires, &t.Reviewer, &t.Reviewers, &t.WaitsOn)
		t.Progress = progressOf(pAt, pDoing, pETA, pPct)
		if hid != nil {
			t.PipelineRunner = &TaskRunner{ID: *hid, Online: hlive && hseen != nil && time.Since(*hseen) < RunnerFresh, Moving: moving}
			if hname != nil {
				t.PipelineRunner.Name = *hname
			}
		}
		return t, err
	})
}

// Task returns one task in an active room.
func (s *Store) Task(ctx context.Context, id string) (Task, error) {
	ts, err := s.tasksWhere(ctx, s.Pool, `t.id::text = $1 AND r.status = 'active'`, id)
	if err != nil {
		return Task{}, notFound(err)
	}
	if len(ts) == 0 {
		return Task{}, ErrNotFound
	}
	return ts[0], nil
}

// TaskFilter narrows ListTasks.
type TaskFilter struct {
	TeamIDs  []string
	Status   string
	Assignee string // handle or handle/label
	// Query keeps only the tasks whose title or id match it (TaskQuery).
	Query string
	// Ready keeps only the tasks nothing holds back (0175, 0176): every
	// task they wait on is done or cancelled, or is the same coder's work
	// under review (waitingSQL).
	Ready bool
}

// ListTasks lists the tasks of the given teams.
func (s *Store) ListTasks(ctx context.Context, f TaskFilter) ([]Task, error) {
	where := []string{`t.team_id = ANY($1::uuid[])`, `r.status = 'active'`}
	args := []any{f.TeamIDs}
	if f.Status != "" {
		args = append(args, f.Status)
		where = append(where, fmt.Sprintf(`t.status = $%d`, len(args)))
	}
	if f.Assignee != "" {
		args = append(args, strings.TrimPrefix(f.Assignee, "@"))
		where = append(where, fmt.Sprintf(`(CASE WHEN ak.id IS NOT NULL THEN am.handle || '/' || ak.label ELSE am.handle END) = $%d`, len(args)))
	}
	if f.Ready {
		where = append(where, `NOT `+waitingSQL)
	}
	ts, err := s.tasksWhere(ctx, s.Pool, strings.Join(where, " AND "), args...)
	if err != nil || f.Query == "" {
		return ts, err
	}
	q := ParseTaskQuery(f.Query)
	keep := ts[:0]
	for _, t := range ts {
		if q.Match(t.ID, t.Title) {
			keep = append(keep, t)
		}
	}
	return keep, nil
}

// NewTask is a task to create, with the message that announces it. Post's
// room is where it is announced; TeamID is the team it belongs to.
type NewTask struct {
	Post
	TeamID   string
	Title    string
	Body     string
	Assignee string // "", "handle" or "handle/label"
	DueAt    *time.Time
	// Issue is the repository issue number the task resolves ("" none).
	Issue string
	// Requires are capabilities the task needs (0141).
	Requires []string
	// Reviewers are the member ids allowed to review it (0152).
	Reviewers []string
	// Guard, if set, checks the announcement before it is stored and may
	// hold its agent wakes, the assignee's among them (System 1's guard).
	Guard func(context.Context, Post) Post
	// NoAssignWake records a hosted agent assignee without waking it: the
	// team's instruction paused new work (0048).
	NoAssignWake bool
}

// ErrIssueTaken is returned when the team already has a task for the issue.
var ErrIssueTaken = fmt.Errorf("store: the team already has a task for this issue")

// ErrUnknownAssignee is returned when the assignee is not both on the
// task's team and in the room it is announced in.
var ErrUnknownAssignee = fmt.Errorf("store: assignee is not on this team and in this room")

// assignee is a task's assignee, resolved.
type assignee struct {
	member, key, handle string
	// agent: a hosted agent (no label), woken with a run (0045); anyone
	// else gets an assignment inbox item.
	agent bool
	// deliver: a key's mention policy and scopes let it hear an
	// assignment, as they would a mention. The task is assigned either way.
	deliver bool
}

// resolveAssignee finds ref ("handle" or "handle/label") on team teamID and
// in room roomID, or ErrUnknownAssignee.
func resolveAssignee(ctx context.Context, q querier, ref, roomID, teamID, authorID string) (assignee, error) {
	h, l, _ := strings.Cut(strings.TrimPrefix(ref, "@"), "/")
	a := assignee{deliver: true}
	var err error
	if l == "" {
		var kind string
		err = q.QueryRow(ctx, `SELECT m.id, m.handle, m.kind, EXISTS (SELECT 1 FROM agents g WHERE g.member_id = m.id)
			FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
			JOIN team_members tm ON tm.member_id = m.id AND tm.team_id = $3
			WHERE m.handle = agora_current_handle($1) AND m.status = 'active'`, h, roomID, teamID).Scan(&a.member, &a.handle, &kind, &a.agent)
		a.agent = a.agent && kind == "agent"
	} else {
		var policy string
		var scopes []string
		err = q.QueryRow(ctx, `SELECT m.id, m.handle, k.id, k.mention_policy, k.scopes FROM api_keys k JOIN members m ON m.id = k.member_id
			JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $3
			JOIN team_members tm ON tm.member_id = m.id AND tm.team_id = $4
			WHERE m.handle = agora_current_handle($1) AND k.label = $2 AND k.revoked_at IS NULL AND m.status = 'active'
			  AND (k.expires_at IS NULL OR k.expires_at > now())`, h, l, roomID, teamID).Scan(&a.member, &a.handle, &a.key, &policy, &scopes)
		a.deliver = !(policy == "owner" && a.member != authorID) && contains(scopes, "rooms:read")
	}
	if err == pgx.ErrNoRows {
		return a, ErrUnknownAssignee
	}
	return a, err
}

// assignInbox gives a person or key assignee an assignment inbox item for
// the task's announcement msgID (not the author themselves).
func (s *Store) assignInbox(ctx context.Context, tx pgx.Tx, a assignee, p Post, msgID, taskID string) error {
	if a.agent || !a.deliver || a.member == "" || (a.key == "" && a.member == p.AuthorID) || (a.key != "" && a.key == p.KeyID) {
		return nil
	}
	if err := insertInbox(ctx, tx, recipient{memberID: a.member, keyID: a.key, reason: "assignment"}, p.RoomID, msgID, taskID); err != nil {
		return err
	}
	if a.key != "" {
		return nil
	}
	if err := s.notifyAway(ctx, tx, msgID, p.RoomID, p.AuthorID, map[string]string{a.member: "assignment"}); err != nil {
		return err
	}
	// The feed entry holding the announcement says so (0030).
	return s.feedAssigned(ctx, tx, a.member, p.RoomID, msgID)
}

// CreateTask posts the task's message and creates the task in one
// transaction. A hosted agent assignee is woken with a run in the task's
// thread (Post.Assign, 0045); a person or key assignee gets an assignment
// inbox item.
func (s *Store) CreateTask(ctx context.Context, n NewTask, lim Limits) (Task, Message, error) {
	var a assignee
	if n.Assignee != "" {
		var err error
		if a, err = resolveAssignee(ctx, s.Pool, n.Assignee, n.RoomID, n.TeamID, n.AuthorID); err != nil {
			return Task{}, Message{}, err
		}
	}
	body := "**Task:** " + n.Title
	if n.Body != "" {
		body += "\n\n" + n.Body
	}
	n.Post.Body = body
	// Announcing a task is bookkeeping, not a turn in an agent chain.
	n.Post.NoHop = true
	n.Post.Announce = true
	if a.agent && !n.NoAssignWake {
		n.Post.Assign = a.member
		n.Post.AssignTeam = n.TeamID
	}
	if n.Guard != nil {
		n.Post = n.Guard(ctx, n.Post)
	}
	var t Task
	var msg Message
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var err error
		if msg, err = s.postTx(ctx, tx, n.Post, lim); err != nil {
			return err
		}
		var id string
		err = tx.QueryRow(ctx, `INSERT INTO tasks (team_id, room_id, message_id, title, body, assignee_member_id, assignee_key_id, created_by, due_at, issue, requires, reviewers, assigned_by, text_by)
			VALUES ($9, $1, $2, $3, $4, NULLIF($5,'')::uuid, NULLIF($6,'')::uuid, $7, $8, NULLIF($10, ''), COALESCE($11::text[], '{}'), COALESCE($12::uuid[], '{}'), CASE WHEN $5 <> '' OR $6 <> '' THEN $7::uuid END, $7) RETURNING id`,
			n.RoomID, msg.ID, n.Title, n.Body, a.member, a.key, n.AuthorID, n.DueAt, n.TeamID, n.Issue, n.Requires, n.Reviewers).Scan(&id)
		if isUnique(err) {
			return ErrIssueTaken
		}
		if err != nil {
			return err
		}
		// The runs the announcement queued (the assignee's, and any agent
		// it mentions) belong to the task, now that it is stored.
		if _, err := tx.Exec(ctx, `UPDATE agent_runs SET task_id = $1 WHERE message_id = $2 AND task_id IS NULL`, id, msg.ID); err != nil {
			return err
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, id)
		if err != nil {
			return err
		}
		t = ts[0]
		if err := s.assignInbox(ctx, tx, a, n.Post, msg.ID, id); err != nil {
			return err
		}
		_, err = emit(ctx, tx, n.RoomID, "", "task.created", t)
		return err
	})
	if err != nil {
		return Task{}, Message{}, err
	}
	msg.Task = &t
	return t, msg, nil
}

// AssignedPrefix starts the notice that a change of assignee to a hosted
// agent posts in the task's thread, which wakes the agent (0045).
const AssignedPrefix = "**Assigned** this task to "

// TaskAssign is a change of a task's assignee.
type TaskAssign struct {
	// Assignee is "handle" or "handle/label" ("" clears it).
	Assignee string
	// By is who makes the change (AuthorID, KeyID, KeyLabel).
	By Post
	// Wake: By may post in the task's room, so a hosted agent assignee is
	// woken by a notice from By in the task's thread. Without it the agent
	// is assigned but not woken.
	Wake bool
	// Guard, if set, checks the notice before it is stored (System 1).
	Guard func(context.Context, Post) Post
}

// AssignTask changes a task's assignee. Assigning a hosted agent posts a
// notice in the task's thread ("**Assigned** this task to @agent.") that
// queues one run for it with the task, reason "assignment", through the
// same limits as a mention (0045); a person or key gets an assignment inbox
// item, as at creation. Setting the assignee it already has changes
// nothing (changed is false), so a re-save queues no second run.
func (s *Store) AssignTask(ctx context.Context, id string, in TaskAssign, lim Limits) (Task, bool, error) {
	cur, err := s.Task(ctx, id)
	if err != nil {
		return cur, false, err
	}
	var a assignee
	if in.Assignee != "" {
		if a, err = resolveAssignee(ctx, s.Pool, in.Assignee, cur.RoomID, cur.TeamID, in.By.AuthorID); err != nil {
			return cur, false, err
		}
	}
	var notice *Post
	if a.agent && in.Wake {
		p := in.By
		p.RoomID, p.ThreadID, p.AssetIDs = cur.RoomID, s.TaskThreadRoot(ctx, cur.MessageID), nil
		p.Body, p.Notice, p.Assign, p.TaskID = AssignedPrefix+"@"+a.handle+".", true, a.member, cur.ID
		if in.Guard != nil {
			p = in.Guard(ctx, p)
		}
		notice = &p
	}
	var t Task
	changed := false
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var curMember, curKey string
		var refused bool
		if err := tx.QueryRow(ctx, `SELECT COALESCE(assignee_member_id::text, ''), COALESCE(assignee_key_id::text, ''), rest_wakes < 0 FROM tasks WHERE id = $1 FOR UPDATE`,
			cur.ID).Scan(&curMember, &curKey, &refused); err != nil {
			return notFound(err)
		}
		// Assigning it again, after a wake its policy refused, asks again (0220).
		if curMember != a.member || curKey != a.key || (refused && a.agent) {
			changed = true
			if _, err := tx.Exec(ctx, `UPDATE tasks SET assignee_member_id = NULLIF($2,'')::uuid, assignee_key_id = NULLIF($3,'')::uuid, rest_wakes = 0, updated_at = now(),
					assigned_by = CASE WHEN $2 <> '' OR $3 <> '' THEN $4::uuid END, text_by = CASE WHEN $2 <> '' OR $3 <> '' THEN $4::uuid ELSE text_by END WHERE id = $1`,
				cur.ID, a.member, a.key, in.By.AuthorID); err != nil {
				return err
			}
			if notice != nil {
				if _, err := s.postTx(ctx, tx, *notice, lim); err != nil {
					return err
				}
			}
			p := in.By
			p.RoomID = cur.RoomID
			if err := s.assignInbox(ctx, tx, a, p, cur.MessageID, cur.ID); err != nil {
				return err
			}
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, cur.ID)
		if err != nil {
			return err
		}
		t = ts[0]
		if !changed {
			return nil
		}
		_, err = emit(ctx, tx, cur.RoomID, "", "task.updated", t)
		return err
	})
	return t, changed, err
}

// ClaimTask atomically claims an open task. A task already claimed is ErrConflict.
func (s *Store) ClaimTask(ctx context.Context, id, memberID, keyID string) (Task, error) {
	var t Task
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var roomID string
		// The status changes, so the resting rule's count starts over (0154).
		err := tx.QueryRow(ctx, `UPDATE tasks SET status = 'claimed', claimed_member_id = $2, claimed_key_id = NULLIF($3,'')::uuid, claimed_at = now(), updated_at = now(),
				rest_wakes = 0, status_by = $2
			WHERE id = $1 AND status = 'open' RETURNING room_id`, id, memberID, keyID).Scan(&roomID)
		if err == pgx.ErrNoRows {
			var exists bool
			_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1)`, id).Scan(&exists)
			if exists {
				return ErrConflict
			}
			return ErrNotFound
		}
		if err != nil {
			return notFound(err)
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, id)
		if err != nil {
			return err
		}
		t = ts[0]
		_, err = emit(ctx, tx, roomID, "", "task.updated", t)
		return err
	})
	return t, err
}

// TaskUpdate is a change to a task: nil fields are kept.
type TaskUpdate struct {
	Status, Title, Body *string
	// StatusNote replaces the task's status note ("" clears it), written
	// by NoteBy.
	StatusNote *string
	NoteBy     string
	// By is the member who makes the change ("" for the server's own
	// rules): whether it wakes the agent it is for depends on them (0220).
	By string
	// Why is the reason given with the change in a note, used when a task
	// goes blocked without a status note (0139).
	Why string
	// Issue links the task to a repository issue ("" unlinks it).
	Issue *string
	// MergeCommit records the commit the pipeline merged (0018).
	MergeCommit *string
	// ReviewJob is the passed build to review from now on. Without it, a task
	// that goes back to work, or whose team has no pipeline, loses the one it had.
	ReviewJob *string
	// Seen, if set, is the task as the caller checked it. If its team, status or
	// build under review is another one by now, the update fails with
	// ErrTaskChanged.
	Seen *Task
	// Requires replaces what the task needs (0141); nil keeps it.
	Requires *[]string
	// Reviewer sets who reviews the task (a member id, "" clears it);
	// Reviewers replaces the allowed reviewers (member ids, 0152).
	Reviewer  *string
	Reviewers *[]string
	// WaitsOn replaces the tasks it waits on (task ids, 0156).
	WaitsOn *[]string
}

// changed reports whether a task that the caller checked as t (nil: it didn't)
// has another team, status or build under review by now.
func (t *Task) changed(team, status, build string) bool {
	return t != nil && (t.TeamID != team || t.Status != status || t.ReviewBuild != build)
}

// ErrTaskChanged: the task isn't any more as the caller saw it.
var ErrTaskChanged = fmt.Errorf("store: the task changed meanwhile")

// MaxStatusNote is the longest status note, in characters.
const MaxStatusNote = 500

// UpdateTask changes a task's status, title, body or status note. Moving a
// task back to open clears its claim.
func (s *Store) UpdateTask(ctx context.Context, id string, u TaskUpdate) (Task, error) {
	var t Task
	var wasStatus string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var roomID string
		var team, build string
		if err := tx.QueryRow(ctx, `SELECT status, team_id, COALESCE(review_job_id::text, '') FROM tasks WHERE id = $1 FOR UPDATE`, id).Scan(&wasStatus, &team, &build); err != nil {
			return notFound(err)
		}
		if u.Seen.changed(team, wasStatus, build) {
			return ErrTaskChanged
		}
		// Sending a task back for changes (needs_review → open) is a review
		// round; hand-offs in its thread are capped by those.
		// So is any return to the coder in a pipeline (0018): a failed
		// build (also counted in build_failures), a review asking for
		// changes, a merge conflict.
		err := tx.QueryRow(ctx, `UPDATE tasks SET status = COALESCE($2, status), title = COALESCE($3, title), body = COALESCE($4, body),
				review_rounds = review_rounds + CASE WHEN ($2 = 'open' AND status = 'needs_review')
					OR ($2 = 'changes_requested' AND status <> 'changes_requested') THEN 1 ELSE 0 END,
				build_failures = build_failures + CASE WHEN $2 = 'changes_requested' AND status = 'needs_build' THEN 1 ELSE 0 END,
				issue = CASE WHEN $7::text IS NULL THEN issue ELSE NULLIF($7, '') END,
				merge_commit = COALESCE($8, merge_commit),
				review_job_id = CASE WHEN $14::text IS NOT NULL THEN $14::uuid
					WHEN COALESCE($2, status) IN ('in_review', 'needs_review', 'approved', 'blocked')
						AND (SELECT pipeline FROM teams WHERE id = team_id) THEN review_job_id END,
				requires = COALESCE($9::text[], requires),
				reviewer_member_id = CASE WHEN $10::text IS NULL THEN reviewer_member_id ELSE NULLIF($10, '')::uuid END,
				reviewers = COALESCE($11::uuid[], reviewers),
				waits_on = COALESCE($12::uuid[], waits_on),
				blocked_waiting = CASE
					WHEN COALESCE($2, status) <> 'blocked' THEN false
					WHEN $2 = 'blocked' AND status <> 'blocked' THEN
						EXISTS (SELECT 1 FROM tasks bw WHERE bw.id = ANY(COALESCE($12::uuid[], tasks.waits_on)) AND bw.status NOT IN ('done', 'cancelled'))
					ELSE blocked_waiting END,
				rest_wakes = CASE WHEN $2::text IS NOT NULL AND $2 <> status THEN 0
					WHEN $10::text IS NOT NULL AND (rest_wakes < 0 OR NULLIF($10, '')::uuid IS DISTINCT FROM reviewer_member_id) THEN 0 ELSE rest_wakes END,
				reviewer_by = CASE WHEN $10::text IS NULL THEN reviewer_by ELSE NULLIF($13, '')::uuid END,
				status_by = CASE WHEN $2::text IS NOT NULL AND $2 <> status THEN NULLIF($13, '')::uuid ELSE status_by END,
				text_by = CASE WHEN $3::text IS NULL AND $4::text IS NULL THEN text_by ELSE NULLIF($13, '')::uuid END,
				claimed_member_id = CASE WHEN $2 = 'open' THEN NULL ELSE claimed_member_id END,
				claimed_key_id = CASE WHEN $2 = 'open' THEN NULL ELSE claimed_key_id END,
				claimed_at = CASE WHEN $2 = 'open' THEN NULL WHEN $2 = 'claimed' THEN COALESCE(claimed_at, now()) ELSE claimed_at END,
				status_note = COALESCE($5, status_note),
				status_note_at = CASE WHEN $5::text IS NULL THEN status_note_at WHEN $5 = '' THEN NULL ELSE now() END,
				status_note_by = CASE WHEN $5::text IS NULL THEN status_note_by WHEN $5 = '' THEN NULL ELSE NULLIF($6, '')::uuid END,
				run_end_agent_id = CASE WHEN $2::text IS NOT NULL AND $2 <> status THEN NULL ELSE run_end_agent_id END,
				run_end_at = CASE WHEN $2::text IS NOT NULL AND $2 <> status THEN NULL ELSE run_end_at END,
				updated_at = now()
			WHERE id = $1 RETURNING room_id`, id, u.Status, u.Title, u.Body, u.StatusNote, u.NoteBy, u.Issue, u.MergeCommit, requiresArg(u.Requires),
			u.Reviewer, requiresArg(u.Reviewers), requiresArg(u.WaitsOn), u.By, u.ReviewJob).Scan(&roomID)
		if isUnique(err) {
			return ErrIssueTaken
		}
		if err != nil {
			return notFound(err)
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, id)
		if err != nil {
			return err
		}
		t = ts[0]
		_, err = emit(ctx, tx, roomID, "", "task.updated", t)
		return err
	})
	if err != nil {
		return t, err
	}
	// A task going blocked tells its people at once (0139); leaving
	// blocked unflags what was said.
	switch {
	case t.Status == "blocked" && wasStatus != "blocked":
		if aerr := s.blockedAttention(ctx, t, u.NoteBy, u.Why); aerr != nil {
			s.log().Error("blocked attention", "task", t.ID, "err", aerr)
		}
	case t.Status != "blocked" && wasStatus == "blocked":
		if aerr := s.clearAttention(ctx, t); aerr != nil {
			s.log().Error("clear attention", "task", t.ID, "err", aerr)
		}
	}
	return t, nil
}

// RoomTaskCount is how many tasks were announced in a room. They go with
// the room when it is deleted, whichever team they belong to.
func (s *Store) RoomTaskCount(ctx context.Context, roomID string) (int64, error) {
	var n int64
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE room_id = $1`, roomID).Scan(&n)
	return n, err
}

// DeleteTask deletes a task. Its announcement message and thread stay, as
// ordinary messages. A task.deleted event (the task as it was) tells open
// pages and task mirrors (kolo task sync) to drop it.
func (s *Store) DeleteTask(ctx context.Context, id string) (Task, error) {
	var t Task
	err := s.tx(ctx, func(tx pgx.Tx) error {
		ts, err := s.tasksWhere(ctx, tx, `t.id::text = $1`, id)
		if err != nil {
			return notFound(err)
		}
		if len(ts) == 0 {
			return ErrNotFound
		}
		t = ts[0]
		if _, err := tx.Exec(ctx, `DELETE FROM tasks WHERE id = $1`, t.ID); err != nil {
			return err
		}
		_, err = emit(ctx, tx, t.RoomID, "", "task.deleted", t)
		return err
	})
	return t, err
}

// TaskMove moves a task to another team (0021).
type TaskMove struct {
	TaskID   string
	ToTeamID string
	// RoomID is the room the task is announced in after the move, linked
	// to the destination team. When it is not the task's room, the task
	// is announced again there by Announce's author, and that message
	// becomes the task's.
	RoomID   string
	Announce Post
	// FromTeam names the source team in the new announcement.
	FromTeam string
	// Seen, if set, is the task as the caller checked it: if its team, status
	// or build under review is another one by now, it isn't moved.
	Seen *Task
}

// TaskMoved is the result of a move.
type TaskMoved struct {
	Task Task // as it is now
	From Task // as it was
	// Reannounced: the task got a new announcement (Task.MessageID) in
	// another room; From.MessageID is the old one.
	Reannounced bool
	// The assignee or claim that was cleared because they are not on the
	// destination team (or, for the assignee, not in its room).
	ClearedAssignee, ClearedClaim *string
}

// ErrMovedMeanwhile is returned when the task changed team or room while it
// was being moved, or isn't as TaskMove.Seen has it.
var ErrMovedMeanwhile = fmt.Errorf("store: the task was moved by someone else meanwhile")

// MoveTask moves a task to another team. An assignee who is not on the
// destination team and in the room it is announced in is cleared, and so is
// a claim by someone not on the destination team (a claimed task goes back
// to open). Review rounds are kept. task.updated goes to the old and the
// new room, so open Tasks tabs and task mirrors follow it.
func (s *Store) MoveTask(ctx context.Context, m TaskMove, lim Limits) (TaskMoved, error) {
	var out TaskMoved
	cur, err := s.tasksWhere(ctx, s.Pool, `t.id::text = $1`, m.TaskID)
	if err != nil {
		return out, notFound(err)
	}
	if len(cur) == 0 {
		return out, ErrNotFound
	}
	if m.Seen.changed(cur[0].TeamID, cur[0].Status, cur[0].ReviewBuild) {
		return out, ErrMovedMeanwhile
	}
	out.From = cur[0]
	msgID := out.From.MessageID
	if m.RoomID != out.From.RoomID {
		// Announce it again, pointing back at where it was discussed.
		thread := s.TaskThreadRoot(ctx, out.From.MessageID)
		body := "**Task:** " + out.From.Title
		if out.From.Body != "" {
			body += "\n\n" + out.From.Body
		}
		if m.ToTeamID == out.From.TeamID {
			// Moved between the team's own rooms (a work room, 0023).
			body += "\n\n_Moved here from #" + out.From.Room + "; its earlier discussion is in [#" + out.From.Room + "](/r/" + out.From.Room + "/t/" + thread + ")._"
		} else {
			body += "\n\n_Moved here from team **" + m.FromTeam + "**; its earlier discussion is in [#" + out.From.Room + "](/r/" + out.From.Room + "/t/" + thread + ")._"
		}
		p := m.Announce
		p.RoomID, p.Body, p.ThreadID, p.AssetIDs, p.NoHop = m.RoomID, body, "", nil, true
		p.Announce, p.TaskID = true, out.From.ID
		msg, err := s.PostMessage(ctx, p, lim)
		if err != nil {
			return out, err
		}
		msgID = msg.ID
		out.Reannounced = true
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		var team, room, status, build string
		var keepAssignee, keepClaim bool
		err := tx.QueryRow(ctx, `SELECT team_id, room_id, status, COALESCE(review_job_id::text, ''),
				assignee_member_id IS NULL OR (EXISTS (SELECT 1 FROM team_members x WHERE x.team_id = $2 AND x.member_id = t.assignee_member_id)
					AND EXISTS (SELECT 1 FROM room_members x WHERE x.room_id = $3 AND x.member_id = t.assignee_member_id)),
				claimed_member_id IS NULL OR EXISTS (SELECT 1 FROM team_members x WHERE x.team_id = $2 AND x.member_id = t.claimed_member_id)
			FROM tasks t WHERE id = $1 FOR UPDATE`, out.From.ID, m.ToTeamID, m.RoomID).Scan(&team, &room, &status, &build, &keepAssignee, &keepClaim)
		if err != nil {
			return notFound(err)
		}
		if team != out.From.TeamID || room != out.From.RoomID || m.Seen.changed(team, status, build) {
			return ErrMovedMeanwhile
		}
		if _, err := tx.Exec(ctx, `UPDATE tasks SET team_id = $2, room_id = $3, message_id = $4,
				assignee_member_id = CASE WHEN $5 THEN assignee_member_id END,
				assignee_key_id = CASE WHEN $5 THEN assignee_key_id END,
				claimed_member_id = CASE WHEN $6 THEN claimed_member_id END,
				claimed_key_id = CASE WHEN $6 THEN claimed_key_id END,
				claimed_at = CASE WHEN $6 THEN claimed_at END,
				status = CASE WHEN NOT $6 AND status = 'claimed' THEN 'open' ELSE status END,
				review_job_id = CASE WHEN team_id = $2 THEN review_job_id END,
				updated_at = now()
			WHERE id = $1`, out.From.ID, m.ToTeamID, m.RoomID, msgID, keepAssignee, keepClaim); err != nil {
			return err
		}
		if !keepAssignee {
			out.ClearedAssignee = out.From.Assignee
		}
		if !keepClaim {
			out.ClearedClaim = out.From.ClaimedBy
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, out.From.ID)
		if err != nil {
			return err
		}
		out.Task = ts[0]
		if _, err := emit(ctx, tx, m.RoomID, "", "task.updated", out.Task); err != nil {
			return err
		}
		if out.From.RoomID != m.RoomID {
			_, err = emit(ctx, tx, out.From.RoomID, "", "task.updated", out.Task)
		}
		return err
	})
	return out, err
}

// TaskThreadRoot is the message whose thread holds a task's discussion:
// its announcement, or the thread the announcement was posted in.
func (s *Store) TaskThreadRoot(ctx context.Context, messageID string) string {
	var parent *string
	if err := s.Pool.QueryRow(ctx, `SELECT thread_id::text FROM messages WHERE id = $1`, messageID).Scan(&parent); err == nil && parent != nil {
		return *parent
	}
	return messageID
}

// requiresArg is a Requires update as a query argument (nil keeps it).
func requiresArg(r *[]string) any {
	if r == nil {
		return nil
	}
	if *r == nil {
		return []string{}
	}
	return *r
}
