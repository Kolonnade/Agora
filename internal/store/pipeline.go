package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The status-driven pipeline (0018). A team with pipeline on works its
// tasks issue → coder → build → reviewer → merge: each status change is
// routed by the server (internal/api/pipeline.go, routeTask) to the role
// that picks it up next, and the build and merge are jobs (task_jobs) for
// the kolo runner that serves the task's coder, whose worktree holds the
// work. This file stores the team's settings, the members' duties, the
// jobs, the pipeline's hand-offs, and the "a coder is free" check.

// Duties are a team member's jobs on the pipeline. The lead is the team's
// pm_id; the build/test runner is kolo, not a member.
var Duties = []string{"planner", "coder", "reviewer"}

// Job kinds and outcomes.
const (
	JobBuild = "build"
	JobMerge = "merge"

	JobPassed   = "passed"
	JobFailed   = "failed"
	JobConflict = "conflict"
	JobError    = "error"
)

// JobLease is how long a claimed job may run before another claim of its
// runner may take it again (the runner died mid-job).
const JobLease = 60 * time.Minute

// MaxJobAttempts: a job claimed this many times without finishing is
// given up as an error, so a job that crashes its runner can't loop.
const MaxJobAttempts = 3

// TeamPipeline is what routing needs to know about a task's team.
type TeamPipeline struct {
	On      bool
	OwnerID string
	LeadID  *string
}

// TeamPipelineOf reads a team's pipeline settings.
func (s *Store) TeamPipelineOf(ctx context.Context, teamID string) (TeamPipeline, error) {
	var p TeamPipeline
	err := s.Pool.QueryRow(ctx, `SELECT pipeline, owner_id, pm_id::text FROM teams WHERE id = $1`, teamID).Scan(&p.On, &p.OwnerID, &p.LeadID)
	return p, notFound(err)
}

// SetTeamPipeline turns the team's pipeline on or off.
func (s *Store) SetTeamPipeline(ctx context.Context, teamID string, on bool) error {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET pipeline = $2, free_state = '', updated_at = now() WHERE id = $1`, teamID, on)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrDutyNotAgent: a pipeline duty is for hosted agents.
var ErrDutyNotAgent = fmt.Errorf("store: only a hosted agent on the team can have a pipeline duty")

// SetMemberDuty sets a team member's duty ("" clears it). Only hosted
// agents on the team take duties.
func (s *Store) SetMemberDuty(ctx context.Context, teamID, memberID, duty string) error {
	if duty != "" && !slices.Contains(Duties, duty) {
		return fmt.Errorf("store: unknown duty %q", duty)
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE team_members tm SET duty = $3 FROM members m
		WHERE tm.team_id = $1 AND tm.member_id = $2 AND m.id = tm.member_id
		  AND ($3 = '' OR (m.kind = 'agent' AND EXISTS (SELECT 1 FROM agents g WHERE g.member_id = m.id)))`, teamID, memberID, duty)
	if err != nil {
		return notFound(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrDutyNotAgent
	}
	return nil
}

// TeamDuties maps the handles of a team's members to their duties.
func (s *Store) TeamDuties(ctx context.Context, teamID string) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.handle, tm.duty FROM team_members tm JOIN members m ON m.id = tm.member_id
		WHERE tm.team_id = $1 AND tm.duty <> ''`, teamID)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for rows.Next() {
		var h, d string
		if err := rows.Scan(&h, &d); err != nil {
			rows.Close()
			return nil, err
		}
		out[h] = d
	}
	return out, rows.Err()
}

// MemberDuty is a team member's duty ("" for none or not on the team).
func (s *Store) MemberDuty(ctx context.Context, teamID, memberID string) (string, error) {
	var d string
	err := s.Pool.QueryRow(ctx, `SELECT duty FROM team_members WHERE team_id = $1 AND member_id = $2`, teamID, memberID).Scan(&d)
	if err == pgx.ErrNoRows {
		return "", nil
	}
	return d, err
}

// PipelineAgent is an agent the pipeline hands a task to.
type PipelineAgent struct {
	ID, Handle, OwnerID string
}

// TaskClaimant is the hosted agent that claimed a task (its coder), or
// ok false when it is not claimed by one.
func (s *Store) TaskClaimant(ctx context.Context, taskID string) (PipelineAgent, bool, error) {
	var a PipelineAgent
	err := s.Pool.QueryRow(ctx, `SELECT m.id, m.handle, m.owner_id FROM tasks t JOIN members m ON m.id = t.claimed_member_id
		JOIN agents g ON g.member_id = m.id WHERE t.id = $1 AND m.kind = 'agent' AND m.status = 'active'`, taskID).
		Scan(&a.ID, &a.Handle, &a.OwnerID)
	if err == pgx.ErrNoRows {
		return a, false, nil
	}
	return a, err == nil, err
}

// PickReviewer chooses the reviewer for a task: an active agent with the
// reviewer duty on the team, in the task's room, not its coder; the one
// with the fewest tasks in review first.
func (s *Store) PickReviewer(ctx context.Context, teamID, roomID, coderID string) (PipelineAgent, bool, error) {
	var a PipelineAgent
	err := s.Pool.QueryRow(ctx, `SELECT m.id, m.handle, m.owner_id FROM team_members tm
		JOIN members m ON m.id = tm.member_id AND m.status = 'active' AND m.kind = 'agent'
		JOIN agents g ON g.member_id = m.id
		JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
		WHERE tm.team_id = $1 AND tm.duty = 'reviewer' AND m.id::text <> $3
		ORDER BY (SELECT count(*) FROM tasks k WHERE k.team_id = $1 AND k.status = 'in_review' AND k.assignee_member_id = m.id), m.handle
		LIMIT 1`, teamID, roomID, coderID).Scan(&a.ID, &a.Handle, &a.OwnerID)
	if err == pgx.ErrNoRows {
		return a, false, nil
	}
	return a, err == nil, err
}

// TeamRepo is the repository a task's work is in: its room's, else the
// first (by name) of the team's active rooms that has one.
func (s *Store) TeamRepo(ctx context.Context, teamID, roomID string) (*RoomRepo, error) {
	var c repoCols
	err := s.Pool.QueryRow(ctx, `SELECT repo_remote, repo_branch, repo_name FROM rooms
		WHERE team_id = $1 AND status = 'active' AND repo_remote IS NOT NULL AND repo_remote <> ''
		ORDER BY (id = $2::uuid) DESC, lower(name) LIMIT 1`, teamID, roomID).Scan(&c.remote, &c.branch, &c.name)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c.repo(), nil
}

// TaskJob is a build or merge job for a kolo runner.
type TaskJob struct {
	ID      string `json:"id"`
	TaskID  string `json:"task_id"`
	TeamID  string `json:"team_id"`
	Kind    string `json:"kind"`
	AgentID string `json:"agent_id"`
	Agent   string `json:"agent"`
	OwnerID string `json:"owner_id"`
	Status  string `json:"status"`
	Attempt int    `json:"attempt"`
	Output  string `json:"output"`
	Diff    string `json:"diff"`
	// Commit is what a build was made from. A merge has the commit it is for,
	// then the one that it made.
	Commit string `json:"commit"`
	// Main is the main branch's commit that a build was compared with, and
	// Remote and Branch the repository and that branch. A merge has them from
	// the build that was reviewed.
	Main   string `json:"main"`
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	// Runner is the name of the runner that claimed it ("" before).
	Runner     string     `json:"runner"`
	CreatedAt  time.Time  `json:"created_at"`
	ClaimedAt  *time.Time `json:"claimed_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

var jobSelect = `SELECT j.id, j.task_id, j.team_id, j.kind, j.agent_id, m.handle, j.owner_id, j.status, j.attempt, j.output, j.diff,
	j.commit_sha, j.main_sha, j.repo_remote, j.repo_branch, COALESCE(` + runnerNameSQL("ru") + `, ''), j.created_at, j.claimed_at, j.finished_at
	FROM task_jobs j JOIN members m ON m.id = j.agent_id LEFT JOIN runners ru ON ru.key_id = j.runner_id`

func scanJobs(rows pgx.Rows) ([]TaskJob, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TaskJob, error) {
		var j TaskJob
		err := r.Scan(&j.ID, &j.TaskID, &j.TeamID, &j.Kind, &j.AgentID, &j.Agent, &j.OwnerID, &j.Status, &j.Attempt, &j.Output, &j.Diff,
			&j.Commit, &j.Main, &j.Remote, &j.Branch, &j.Runner, &j.CreatedAt, &j.ClaimedAt, &j.FinishedAt)
		return j, err
	})
}

// EnqueueTaskJob queues a job for the runner of agent (the task's coder),
// cancelling the task's jobs that are still queued or running: only the
// latest step counts. A merge is for the build under review.
func (s *Store) EnqueueTaskJob(ctx context.Context, t Task, kind string, agent PipelineAgent) (TaskJob, error) {
	var id string
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE task_jobs SET status = 'cancelled', finished_at = now()
			WHERE task_id = $1 AND status IN ('queued', 'running')`, t.ID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO task_jobs (task_id, team_id, kind, agent_id, owner_id, commit_sha, main_sha, repo_remote, repo_branch)
			SELECT t.id, $2, $3::text, $4, $5, COALESCE(j.commit_sha, ''), COALESCE(j.main_sha, ''), COALESCE(j.repo_remote, ''), COALESCE(j.repo_branch, '')
			FROM tasks t LEFT JOIN task_jobs j ON j.id = t.review_job_id AND $3::text = 'merge' WHERE t.id = $1 RETURNING id`,
			t.ID, t.TeamID, kind, agent.ID, agent.OwnerID).Scan(&id)
	})
	if err != nil {
		return TaskJob{}, err
	}
	return s.TaskJob(ctx, id)
}

// SetJobRepo records the repository and the branch that a claimed build is for.
func (s *Store) SetJobRepo(ctx context.Context, id, remote, branch string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE task_jobs SET repo_remote = $2, repo_branch = $3 WHERE id::text = $1`, id, remote, branch)
	return err
}

// CancelTaskJobs cancels a task's queued and running jobs.
func (s *Store) CancelTaskJobs(ctx context.Context, taskID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE task_jobs SET status = 'cancelled', finished_at = now()
		WHERE task_id = $1 AND status IN ('queued', 'running')`, taskID)
	return err
}

// TaskJob returns one job.
func (s *Store) TaskJob(ctx context.Context, id string) (TaskJob, error) {
	rows, err := s.Pool.Query(ctx, jobSelect+` WHERE j.id::text = $1`, id)
	if err != nil {
		return TaskJob{}, notFound(err)
	}
	js, err := scanJobs(rows)
	if err != nil {
		return TaskJob{}, notFound(err)
	}
	if len(js) == 0 {
		return TaskJob{}, ErrNotFound
	}
	return js[0], nil
}

// TaskJobs lists a task's jobs, oldest first.
func (s *Store) TaskJobs(ctx context.Context, taskID string) ([]TaskJob, error) {
	rows, err := s.Pool.Query(ctx, jobSelect+` WHERE j.task_id = $1 ORDER BY j.created_at`, taskID)
	if err != nil {
		return nil, err
	}
	return scanJobs(rows)
}

// ClaimTaskJob hands runner keyID of ownerID its oldest job: queued, or
// running past JobLease (the runner that had it died). A job of a task
// whose worktree is on another of the owner's runners (its home runner,
// 0055) is left for that one. A merge is handed out only while no other
// merge of the same team is running, so merges into the team's main branch
// happen one at a time. A job past MaxJobAttempts is marked error instead
// and returned with that status, for the caller to route. While the team's
// pipeline is off its jobs wait, and a job whose task has left its step is
// never handed out.
func (s *Store) ClaimTaskJob(ctx context.Context, ownerID, keyID string) (*TaskJob, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `UPDATE task_jobs SET status = 'running', claimed_at = now(), attempt = attempt + 1, runner_id = NULLIF($3, '')::uuid
		WHERE id = (SELECT j.id FROM task_jobs j JOIN tasks t ON t.id = j.task_id JOIN rooms r ON r.id = t.room_id AND r.status = 'active'
			JOIN teams tm ON tm.id = j.team_id AND tm.pipeline
			WHERE j.owner_id = $1
			  AND t.status = CASE j.kind WHEN 'merge' THEN 'approved' ELSE 'needs_build' END
			  AND (t.pipeline_runner_id IS NULL OR t.pipeline_runner_id = NULLIF($3, '')::uuid
				OR NOT EXISTS (SELECT 1 FROM runners hr WHERE hr.key_id = t.pipeline_runner_id AND hr.member_id = j.owner_id))
			  AND (j.status = 'queued' OR (j.status = 'running' AND j.claimed_at < now() - make_interval(secs => $2)))
			  AND (j.kind <> 'merge' OR NOT EXISTS (SELECT 1 FROM task_jobs x WHERE x.team_id = j.team_id AND x.kind = 'merge'
				AND x.id <> j.id AND x.status = 'running' AND x.claimed_at >= now() - make_interval(secs => $2)))
			ORDER BY j.created_at LIMIT 1 FOR UPDATE OF j SKIP LOCKED)
		RETURNING id`, ownerID, JobLease.Seconds(), keyID).Scan(&id)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j, err := s.TaskJob(ctx, id)
	if err != nil {
		return nil, err
	}
	if j.Attempt > MaxJobAttempts {
		if _, err := s.Pool.Exec(ctx, `UPDATE task_jobs SET status = 'error', finished_at = now(),
			output = 'given up after ' || $2 || ' attempts: the runner stopped before finishing it each time' WHERE id = $1`, id, MaxJobAttempts); err != nil {
			return nil, err
		}
		j.Status = JobError
		j.Output = fmt.Sprintf("given up after %d attempts: the runner stopped before finishing it each time", MaxJobAttempts)
	}
	return &j, nil
}

// ErrJobDone: the job is not running any more (finished, cancelled, or
// handed to another claim).
var ErrJobDone = fmt.Errorf("store: the job is not running")

// FinishTaskJob records a job's outcome, reported by ownerID's runner. main is
// the commit that a build was compared with.
func (s *Store) FinishTaskJob(ctx context.Context, id, ownerID, status, output, diff, commit, main string) (TaskJob, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE task_jobs SET status = $3, output = $4, diff = $5, commit_sha = COALESCE(NULLIF($6, ''), commit_sha),
			main_sha = COALESCE(NULLIF($7, ''), main_sha), finished_at = now()
		WHERE id::text = $1 AND owner_id = $2 AND status = 'running'`, id, ownerID, status, output, diff, commit, main)
	if err != nil {
		return TaskJob{}, notFound(err)
	}
	if tag.RowsAffected() == 0 {
		j, err := s.TaskJob(ctx, id)
		if err != nil || j.OwnerID != ownerID {
			return TaskJob{}, ErrNotFound
		}
		return j, ErrJobDone
	}
	if status != JobError {
		// The runner had the worktree: a task from before home runners
		// (0055) gets it as its home runner.
		if _, err := s.Pool.Exec(ctx, `UPDATE tasks t SET pipeline_runner_id = j.runner_id FROM task_jobs j
			WHERE j.id::text = $1 AND t.id = j.task_id AND t.pipeline_runner_id IS NULL AND j.runner_id IS NOT NULL`, id); err != nil {
			return TaskJob{}, err
		}
	}
	return s.TaskJob(ctx, id)
}

// Handoff is one step of the pipeline in a task's thread.
type Handoff struct {
	Task Task
	// To is the agent the task now waits on: it becomes the assignee and
	// is woken with an assignment run in the task's thread. Empty: the
	// notice wakes nobody and the assignee is kept.
	To *PipelineAgent
	// Body is the notice, written by the pipeline (mentions in it wake
	// nobody: it is a notice).
	Body string
	// OwnerID is the team's owner, on whose behalf it is posted.
	OwnerID string
	// Guard, if set, checks the notice before it is stored (System 1).
	Guard func(context.Context, Post) Post
}

// PipelineHandoff posts a pipeline step in the task's thread, on the team
// owner's behalf (labelled via pipeline), and hands the task to To: it is
// assigned and woken with reason assignment, through the limits of a
// check (the guard, the task's review rounds, the room budget, the agent's
// daily runs), so a loop of builds and reviews is held for a person once
// the task has gone back for changes more than the review-round limit. The
// owner must be in the task's room; otherwise the task is only assigned.
func (s *Store) PipelineHandoff(ctx context.Context, h Handoff, lim Limits) (*Message, error) {
	inRoom, err := s.IsRoomMember(ctx, h.Task.RoomID, h.OwnerID)
	if err != nil {
		return nil, err
	}
	writable := s.RoomWritable(ctx, h.Task.RoomID) == nil
	var msg *Message
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if h.To != nil {
			if _, err := tx.Exec(ctx, `UPDATE tasks SET assignee_member_id = $2, assignee_key_id = NULL, assigned_by = NULL, updated_at = now() WHERE id = $1`,
				h.Task.ID, h.To.ID); err != nil {
				return err
			}
		}
		if inRoom && writable {
			p := Post{RoomID: h.Task.RoomID, AuthorID: h.OwnerID, KeyLabel: PipelineLabel, Check: true, Notice: true,
				ThreadID: s.TaskThreadRoot(ctx, h.Task.MessageID), Body: h.Body, TaskID: h.Task.ID}
			if h.To != nil {
				p.Assign = h.To.ID
			}
			if h.Guard != nil {
				p = h.Guard(ctx, p)
			}
			m, err := s.postTx(ctx, tx, p, lim)
			if err != nil {
				return err
			}
			msg = &m
		}
		ts, err := s.tasksWhere(ctx, tx, `t.id = $1`, h.Task.ID)
		if err != nil || len(ts) == 0 {
			return err
		}
		_, err = emit(ctx, tx, h.Task.RoomID, "", "task.updated", ts[0])
		return err
	})
	return msg, err
}

// FreeTeam is a pipeline team with free coders and open tasks nobody is
// assigned: the lead is woken to hand them out (0018).
type FreeTeam struct {
	ID, Slug, Name, OwnerID string
	Lead                    RouteAgent
	// Free are the free coders' handles; Open the open, unassigned tasks
	// (oldest first).
	Free []string
	Open []Task
	// State sums up Free and Open; Before is what the lead was last woken
	// about. Rooms, RunnerOnline and RunsLeft as for lull checks.
	State, Before          string
	Rooms                  []LullRoom
	RunnerOnline, RunsLeft bool
	// Instruction is the team's instruction in force (0048), set by the
	// check before it writes its message.
	Instruction *TeamInstruction
}

// FreeTeams lists the teams with pipeline on and a lead where at least one
// coder is free (an active hosted agent with the coder duty, no run queued
// or running, no task it claimed still being worked, and no open task
// assigned to it) while open tasks wait unassigned, and that state is not
// the one the lead was last woken about.
func (s *Store) FreeTeams(ctx context.Context) ([]FreeTeam, error) {
	rows, err := s.Pool.Query(ctx, `SELECT t.id, t.slug, t.name, t.owner_id, p.id, p.handle, p.name, g.role, t.free_state,
		ARRAY(SELECT c.handle FROM team_members tc JOIN members c ON c.id = tc.member_id AND c.status = 'active' AND c.kind = 'agent'
			JOIN agents cg ON cg.member_id = c.id
			WHERE tc.team_id = t.id AND tc.duty = 'coder'
			  AND NOT EXISTS (SELECT 1 FROM agent_runs x WHERE x.agent_id = c.id AND x.status IN ('queued', 'running'))
			  AND NOT EXISTS (SELECT 1 FROM tasks k WHERE k.claimed_member_id = c.id AND k.status = ANY($1))
			  AND NOT EXISTS (SELECT 1 FROM tasks k WHERE k.assignee_member_id = c.id AND k.status = 'open')
			ORDER BY c.handle)
		FROM teams t
		JOIN members p ON p.id = t.pm_id AND p.status = 'active'
		JOIN agents g ON g.member_id = p.id
		JOIN team_members tp ON tp.team_id = t.id AND tp.member_id = p.id
		WHERE t.pipeline
		  AND EXISTS (SELECT 1 FROM tasks k JOIN rooms r ON r.id = k.room_id AND r.status = 'active' AND r.retired_at IS NULL
			WHERE k.team_id = t.id AND k.status = 'open' AND k.assignee_member_id IS NULL AND k.assignee_key_id IS NULL)
		ORDER BY t.id`, WorkingStatuses)
	if err != nil {
		return nil, err
	}
	teams, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FreeTeam, error) {
		var t FreeTeam
		err := r.Scan(&t.ID, &t.Slug, &t.Name, &t.OwnerID, &t.Lead.ID, &t.Lead.Handle, &t.Lead.Name, &t.Lead.Role, &t.Before, &t.Free)
		return t, err
	})
	if err != nil {
		return nil, err
	}
	var out []FreeTeam
	for _, t := range teams {
		if len(t.Free) == 0 {
			continue
		}
		ts, err := s.tasksWhere(ctx, s.Pool, `t.team_id = $1 AND t.status = 'open' AND t.assignee_member_id IS NULL AND t.assignee_key_id IS NULL
			AND r.status = 'active' AND r.retired_at IS NULL`, t.ID)
		if err != nil {
			return nil, err
		}
		for i := len(ts) - 1; i >= 0; i-- {
			t.Open = append(t.Open, ts[i])
		}
		h := sha256.New()
		h.Write([]byte(strings.Join(t.Free, ",") + "\n"))
		for _, k := range t.Open {
			h.Write([]byte(k.ID + "\n"))
		}
		t.State = hex.EncodeToString(h.Sum(nil))[:24]
		if t.State == t.Before {
			continue
		}
		if t.Rooms, err = s.checkRooms(ctx, t.ID, t.Lead.ID, t.OwnerID, []string{"open"}); err != nil {
			return nil, err
		}
		if t.RunnerOnline, t.RunsLeft, err = s.leadReady(ctx, t.Lead.ID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// ClaimFreeCheck records that the lead is being woken about state; false
// when another server recorded another state since Before was read.
func (s *Store) ClaimFreeCheck(ctx context.Context, teamID, before, state string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET free_state = $3 WHERE id = $1 AND free_state = $2`, teamID, before, state)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// UnclaimFreeCheck puts the state back when the check could not be posted.
func (s *Store) UnclaimFreeCheck(ctx context.Context, teamID, before, state string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE teams SET free_state = $2 WHERE id = $1 AND free_state = $3`, teamID, before, state)
	return err
}
