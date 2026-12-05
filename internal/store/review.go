package store

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Reviewers (0152). A task's coder is its assignee from start to finish;
// its reviewer is a second member, picked by the coder when it sets the
// task needs_review, from the reviewers the lead allowed when it assigned
// the task (none named: anyone in the task's room but the coder). A
// status change can then be sent to the one member who acts on it (0153).

// ErrUnknownReviewer: a reviewer is not a member in the task's room (and,
// for the allowed reviewers, on its team).
var ErrUnknownReviewer = errors.New("store: reviewer is not in the task's room")

// ErrReviewerIsCoder: the reviewer named is the task's coder.
var ErrReviewerIsCoder = errors.New("store: the task's coder can't review it")

// ErrReviewerNotAllowed: the task names its reviewers and this is not one.
var ErrReviewerNotAllowed = errors.New("store: not one of the task's reviewers")

// ErrReviewerNeeded: the task is reviewed (it names reviewers) and
// needs_review came without a reviewer.
var ErrReviewerNeeded = errors.New("store: a reviewer is required")

// ResolveReviewers finds each handle ("@handle" or "handle") among the
// members of team teamID who are in room roomID, in order, without
// repeats; ErrUnknownReviewer names the first that is not.
func (s *Store) ResolveReviewers(ctx context.Context, refs []string, roomID, teamID string) ([]string, error) {
	ids := []string{}
	for _, ref := range refs {
		h := strings.TrimPrefix(strings.TrimSpace(ref), "@")
		if h == "" {
			continue
		}
		var id string
		err := s.Pool.QueryRow(ctx, `SELECT m.id FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
			JOIN team_members tm ON tm.member_id = m.id AND tm.team_id = $3
			WHERE m.handle = agora_current_handle($1) AND m.status = 'active'`, h, roomID, teamID).Scan(&id)
		if err == pgx.ErrNoRows {
			return nil, &ReviewerError{Err: ErrUnknownReviewer, Handle: h}
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// ReviewerError is a refused reviewer, with the handle that was refused.
type ReviewerError struct {
	Err    error
	Handle string
}

func (e *ReviewerError) Error() string { return e.Err.Error() + ": @" + e.Handle }
func (e *ReviewerError) Unwrap() error { return e.Err }

// TaskReviewer resolves ref as task t's reviewer: a member in its room,
// not its coder (assignee or claimant), and one of allowed (member ids)
// when that is not empty. It returns the member's id.
func (s *Store) TaskReviewer(ctx context.Context, t Task, ref string, allowed []string) (string, error) {
	h := strings.TrimPrefix(strings.TrimSpace(ref), "@")
	var id string
	var coder bool
	err := s.Pool.QueryRow(ctx, `SELECT m.id, EXISTS (SELECT 1 FROM tasks k WHERE k.id = $3 AND m.id IN (k.assignee_member_id, k.claimed_member_id))
		FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $2
		WHERE m.handle = agora_current_handle($1) AND m.status = 'active'`, h, t.RoomID, t.ID).Scan(&id, &coder)
	switch {
	case err == pgx.ErrNoRows:
		return "", &ReviewerError{Err: ErrUnknownReviewer, Handle: h}
	case err != nil:
		return "", err
	case coder:
		return "", &ReviewerError{Err: ErrReviewerIsCoder, Handle: h}
	case len(allowed) > 0 && !slices.Contains(allowed, id):
		return "", &ReviewerError{Err: ErrReviewerNotAllowed, Handle: h}
	}
	return id, nil
}

// TaskReviewIDs are task taskID's allowed reviewers and its reviewer, by
// member id ("" for none).
func (s *Store) TaskReviewIDs(ctx context.Context, taskID string) (allowed []string, reviewer string, err error) {
	err = s.Pool.QueryRow(ctx, `SELECT reviewers::text[], COALESCE(reviewer_member_id::text, '') FROM tasks WHERE id = $1`, taskID).
		Scan(&allowed, &reviewer)
	return allowed, reviewer, notFound(err)
}
