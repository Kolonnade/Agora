package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// Pipeline jobs nobody can run (0050). A build or merge job is handed only
// to the runner of the task's coder's owner, and only when that runner
// takes them (kolo runner --pipeline). The runner says which
// claim kinds it takes in its heartbeat (runners.kinds), so the server can
// tell, when it queues a job, whether anyone will run it; and a job check
// wakes the team's lead when a job has waited too long anyway.

// KindTaskJob is the claim kind of the pipeline's build and merge jobs.
const KindTaskJob = "task_job"

// KindTaskReview says that a runner merges only what was reviewed, and reports
// what a build was compared with. Jobs go only to a runner that has it: a kolo
// from before 1.2.3 merges whatever the branch has by then.
const KindTaskReview = "task_review"

// JobLabel is the via label of the check that wakes the lead when a
// pipeline job has waited too long (0050).
const JobLabel = "job check"

// JobWaitLimit is how long a job may wait for its runner before the job
// check wakes the team's lead.
const JobWaitLimit = 10 * time.Minute

// PipelineRunners says whether ownerID has a runner online (reported
// within RunnerFresh, on a live key), and whether one of those takes
// pipeline jobs.
func (s *Store) PipelineRunners(ctx context.Context, ownerID string) (online, pipeline bool, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT count(*) > 0, coalesce(bool_or($2 = ANY(u.kinds)), false) FROM runners u
		JOIN api_keys k ON k.id = u.key_id AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now())
		WHERE u.member_id = $1 AND u.seen_at > now() - make_interval(secs => $3)`, ownerID, KindTaskReview, RunnerFresh.Seconds()).
		Scan(&online, &pipeline)
	return online, pipeline, err
}

// FlagForPerson puts a message in a person's inbox as one that needs them
// (reason held), for the task it is about: the pipeline can't go on until
// they act, for example by starting their runner.
func (s *Store) FlagForPerson(ctx context.Context, memberID, roomID, messageID, taskID string) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		return insertInbox(ctx, tx, recipient{memberID: memberID, reason: "held"}, roomID, messageID, taskID)
	})
}

// WaitingJob is a pipeline job that has waited past the limit: queued
// longer than JobWaitLimit, or running past JobLease (its runner stopped
// reporting it).
type WaitingJob struct {
	TaskJob
	Task  Task
	Owner string // the runner owner's handle
	// Online and Pipeline say whether the owner has a runner online, and
	// one that takes pipeline jobs.
	Online, Pipeline bool
	// Home is the task's home runner (0055), when the owner has others:
	// the job waits for that one.
	Home *HomeRunner
}

// JobTeam is a pipeline team with jobs waiting past the limit: its lead is
// woken about them, once per state.
type JobTeam struct {
	ID, Slug, Name, OwnerID string
	Lead                    RouteAgent
	Jobs                    []WaitingJob
	// State sums up Jobs; Before is what the lead was last woken about.
	// Rooms, RunnerOnline and RunsLeft as for lull checks.
	State, Before          string
	Rooms                  []LullRoom
	RunnerOnline, RunsLeft bool
}

// waitingJobSQL is an SQL condition on task_jobs j joined to tasks k: the
// job waits past the limit (queued for wait seconds, or running past its
// lease; both are SQL parameters) while its task is still at the job's step.
func waitingJobSQL(wait, lease string) string {
	return `((j.status = 'queued' AND j.created_at < now() - make_interval(secs => ` + wait + `))
	OR (j.status = 'running' AND j.claimed_at < now() - make_interval(secs => ` + lease + `)))
	AND k.status = CASE j.kind WHEN 'merge' THEN 'approved' ELSE 'needs_build' END`
}

// JobTeams lists the teams with pipeline on and a lead that have jobs
// waiting longer than wait (JobWaitLimit if 0), when that set of jobs is
// not the one the lead was last woken about.
func (s *Store) JobTeams(ctx context.Context, wait time.Duration) ([]JobTeam, error) {
	if wait <= 0 {
		wait = JobWaitLimit
	}
	rows, err := s.Pool.Query(ctx, `SELECT t.id, t.slug, t.name, t.owner_id, p.id, p.handle, p.name, g.role, t.job_state
		FROM teams t
		JOIN members p ON p.id = t.pm_id AND p.status = 'active'
		JOIN agents g ON g.member_id = p.id
		JOIN team_members tp ON tp.team_id = t.id AND tp.member_id = p.id
		WHERE t.pipeline AND EXISTS (SELECT 1 FROM task_jobs j JOIN tasks k ON k.id = j.task_id
			JOIN rooms r ON r.id = k.room_id AND r.status = 'active' AND r.retired_at IS NULL
			WHERE j.team_id = t.id AND `+waitingJobSQL("$1", "$2")+`)
		ORDER BY t.id`, wait.Seconds(), JobLease.Seconds())
	if err != nil {
		return nil, err
	}
	teams, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (JobTeam, error) {
		var t JobTeam
		err := r.Scan(&t.ID, &t.Slug, &t.Name, &t.OwnerID, &t.Lead.ID, &t.Lead.Handle, &t.Lead.Name, &t.Lead.Role, &t.Before)
		return t, err
	})
	if err != nil {
		return nil, err
	}
	var out []JobTeam
	for _, t := range teams {
		rows, err := s.Pool.Query(ctx, jobSelect+` JOIN tasks k ON k.id = j.task_id
			JOIN rooms r ON r.id = k.room_id AND r.status = 'active' AND r.retired_at IS NULL
			WHERE j.team_id = $1 AND `+waitingJobSQL("$2", "$3")+` ORDER BY j.created_at`, t.ID, wait.Seconds(), JobLease.Seconds())
		if err != nil {
			return nil, err
		}
		js, err := scanJobs(rows)
		if err != nil {
			return nil, err
		}
		h := sha256.New()
		owners := map[string][2]bool{}
		for _, j := range js {
			ts, err := s.tasksWhere(ctx, s.Pool, `t.id = $1`, j.TaskID)
			if err != nil {
				return nil, err
			}
			if len(ts) == 0 {
				continue
			}
			w := WaitingJob{TaskJob: j, Task: ts[0]}
			if err := s.Pool.QueryRow(ctx, `SELECT handle FROM members WHERE id = $1`, j.OwnerID).Scan(&w.Owner); err != nil {
				return nil, notFound(err)
			}
			st, ok := owners[j.OwnerID]
			if !ok {
				if st[0], st[1], err = s.PipelineRunners(ctx, j.OwnerID); err != nil {
					return nil, err
				}
				owners[j.OwnerID] = st
			}
			w.Online, w.Pipeline = st[0], st[1]
			if h, err := s.TaskHome(ctx, j.TaskID); err != nil {
				return nil, err
			} else if h != nil && h.MemberID == j.OwnerID {
				if more, err := s.HasOtherRunners(ctx, j.OwnerID, h.KeyID); err != nil {
					return nil, err
				} else if more {
					w.Home = h
				}
			}
			t.Jobs = append(t.Jobs, w)
			h.Write([]byte(j.ID + ":" + j.Status + ":" + strconv.Itoa(j.Attempt) + "\n"))
		}
		if len(t.Jobs) == 0 {
			continue
		}
		t.State = hex.EncodeToString(h.Sum(nil))[:24]
		if t.State == t.Before {
			continue
		}
		if t.Rooms, err = s.checkRooms(ctx, t.ID, t.Lead.ID, t.OwnerID, []string{"needs_build", "approved"}); err != nil {
			return nil, err
		}
		if t.RunnerOnline, t.RunsLeft, err = s.leadReady(ctx, t.Lead.ID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// ClaimJobCheck records that the lead is being woken about state; false
// when another server recorded another state since Before was read.
func (s *Store) ClaimJobCheck(ctx context.Context, teamID, before, state string) (bool, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE teams SET job_state = $3 WHERE id = $1 AND job_state = $2`, teamID, before, state)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// UnclaimJobCheck puts the state back when the check could not be posted.
func (s *Store) UnclaimJobCheck(ctx context.Context, teamID, before, state string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE teams SET job_state = $2 WHERE id = $1 AND job_state = $3`, teamID, before, state)
	return err
}
