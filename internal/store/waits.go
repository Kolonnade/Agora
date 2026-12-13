package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Waiting on another task (0156). A task's waits_on are tasks of its team
// it can't go on without. While any of them holds it back (waitingSQL: not
// done or cancelled, unless it is the same coder's work under review,
// 0176) the task rests (the resting rule leaves it, 0154), and when the
// last is done its owner is woken (wakeWaiting).

// waitMetSQL: dependency wt no longer holds task t back. It is done or
// cancelled; or it is the same coder's own work, finished and with its
// reviewer (needs_review, in_review) or approved (0176): the coder goes on
// to t on top of the unreviewed commit, on the same branch line, instead
// of waiting for the review. changes_requested holds t again: the coder
// fixes the earlier task first. And an approved t is merged only after
// what it builds on is done, so for it only done or cancelled will do.
const waitMetSQL = `(wt.status IN ('done', 'cancelled') OR (t.status <> 'approved' AND wt.status IN ('needs_review', 'in_review', 'approved')
	AND COALESCE(wt.assignee_member_id, wt.claimed_member_id) = COALESCE(t.assignee_member_id, t.claimed_member_id)))`

// waitingSQL: task t waits on a task that still holds it back (0156,
// 0176). A task that isn't waiting is ready.
const waitingSQL = `EXISTS (SELECT 1 FROM tasks wt WHERE wt.id = ANY(t.waits_on) AND NOT ` + waitMetSQL + `)`

// ErrWaitCycle: the task would wait on itself, directly or through others.
var ErrWaitCycle = errors.New("store: a task can't wait on itself, directly or through other tasks")

// UnknownTaskRef is a reference that names no task of the team, or more
// than one.
type UnknownTaskRef struct{ Ref string }

func (e *UnknownTaskRef) Error() string { return "store: no single task of the team is " + e.Ref }

var (
	issueRefRE = regexp.MustCompile(`^#?0*([0-9]{1,6})$`)
	idRefRE    = regexp.MustCompile(`^[0-9a-f][0-9a-f-]{3,35}$`)
	// waitRefRE finds task references in a "waiting: …" step: #0002,
	// task 1a2b3c4d.
	waitRefRE = regexp.MustCompile(`#[0-9]{1,6}\b|\b[0-9a-f]{8}(?:-[0-9a-f-]{27})?\b`)
)

// WaitRefs are the task references in a next step's detail ("on #0002").
func WaitRefs(detail string) []string {
	return waitRefRE.FindAllString(strings.ToLower(detail), 10)
}

// ResolveTaskRefs finds, among team teamID's tasks, the one each ref
// names: an issue number (#0002, 0002 or 2: the task of that issue, or
// whose title names it) or the start of a task id (4+ hex characters).
func (s *Store) ResolveTaskRefs(ctx context.Context, teamID string, refs []string) ([]string, error) {
	ts, err := s.tasksWhere(ctx, s.Pool, `t.team_id = $1`, teamID)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, ref := range refs {
		r := strings.ToLower(strings.TrimSpace(ref))
		if r == "" {
			continue
		}
		var hits []string
		if m := issueRefRE.FindStringSubmatch(r); m != nil {
			n, _ := strconv.Atoi(m[1])
			for _, t := range ts {
				if t.Issue != nil {
					if x, err := strconv.Atoi(*t.Issue); err == nil && x == n {
						hits = append(hits, t.ID)
						continue
					}
				}
				if slices.Contains(TaskIssueNumbers(t.Title), n) {
					hits = append(hits, t.ID)
				}
			}
			if len(hits) > 1 {
				// A task that combines several issues (0163) is named
				// alongside the cancelled per-issue task it replaced: the
				// live one is meant.
				live := hits[:0:0]
				for _, t := range ts {
					if slices.Contains(hits, t.ID) && t.Status != "cancelled" {
						live = append(live, t.ID)
					}
				}
				if len(live) > 0 {
					hits = live
				}
			}
		}
		if len(hits) == 0 && idRefRE.MatchString(r) {
			for _, t := range ts {
				if strings.HasPrefix(t.ID, r) {
					hits = append(hits, t.ID)
				}
			}
		}
		if len(hits) != 1 {
			return nil, &UnknownTaskRef{Ref: ref}
		}
		if !slices.Contains(out, hits[0]) {
			out = append(out, hits[0])
		}
	}
	return out, nil
}

// CheckWaits refuses waits that make task taskID wait on itself, directly
// or through the tasks it would wait on.
func (s *Store) CheckWaits(ctx context.Context, taskID string, deps []string) error {
	if slices.Contains(deps, taskID) {
		return ErrWaitCycle
	}
	var cycle bool
	err := s.Pool.QueryRow(ctx, `WITH RECURSIVE dep(id) AS (
			SELECT unnest($2::uuid[])
			UNION SELECT w FROM dep JOIN tasks t ON t.id = dep.id, unnest(t.waits_on) w
		) SELECT EXISTS (SELECT 1 FROM dep WHERE id = $1::uuid)`, taskID, deps).Scan(&cycle)
	if err != nil {
		return fmt.Errorf("check waits: %w", err)
	}
	if cycle {
		return ErrWaitCycle
	}
	return nil
}
