package store

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// People's short descriptions (0103): one line a person writes about
// themselves, read by everyone who shares a room with them and by System
// 1 to suggest whom to mention. It is the person's own text: agents are
// told it is information, not instructions.

// MaxDescriptionLen is the longest description, in characters.
const MaxDescriptionLen = 140

var (
	descLinkRE    = regexp.MustCompile(`(?i)\b(https?://|www\.)\S+|\b[a-z0-9-]+\.(com|org|io|dev)(/\S*)?\b`)
	descMentionRE = regexp.MustCompile(`(^|[^\w@])@[A-Za-z0-9_-]`)
)

// CheckDescription cleans a description and checks it: control and
// text-direction characters are dropped, runs of space (newlines too)
// become one space, and the rest is trimmed; at most MaxDescriptionLen
// characters, with no links or @mentions. Empty clears it.
func CheckDescription(s string) (string, *ProfileError) {
	if !utf8.ValidString(s) {
		return "", &ProfileError{Code: "invalid_description", Message: "a description must be text"}
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxDescriptionLen {
		return "", &ProfileError{Code: "invalid_description", Message: fmt.Sprintf("a description is at most %d characters", MaxDescriptionLen)}
	}
	if descLinkRE.MatchString(s) {
		return "", &ProfileError{Code: "invalid_description", Message: "a description can't contain links"}
	}
	if descMentionRE.MatchString(s) {
		return "", &ProfileError{Code: "invalid_description", Message: "a description can't contain @mentions"}
	}
	return s, nil
}

// Description returns a person's description ("" for none, or for an
// agent).
func (s *Store) Description(ctx context.Context, memberID string) (string, error) {
	var d string
	err := s.Pool.QueryRow(ctx, `SELECT description FROM members WHERE id = $1`, memberID).Scan(&d)
	return d, notFound(err)
}

// SetDescription sets a person's description (CheckDescription), and
// reports whether it changed. Refusals are *ProfileError; an agent is
// ErrNotFound.
func (s *Store) SetDescription(ctx context.Context, memberID, raw string) (bool, error) {
	d, pe := CheckDescription(raw)
	if pe != nil {
		return false, pe
	}
	changed := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var cur, kind string
		if err := tx.QueryRow(ctx, `SELECT description, kind FROM members WHERE id = $1 FOR UPDATE`, memberID).Scan(&cur, &kind); err != nil {
			return notFound(err)
		}
		if kind != "person" {
			return ErrNotFound
		}
		if cur == d {
			return nil
		}
		changed = true
		m, err := scanMember(tx.QueryRow(ctx, `UPDATE members SET description = $2, updated_at = now() WHERE id = $1 RETURNING `+memberCols, memberID, d))
		if err != nil {
			return err
		}
		return emitMemberUpdated(ctx, tx, m)
	})
	return changed, err
}

// RoomPerson is one of a room's people with their description, as a run
// and System 1 read them.
type RoomPerson struct {
	ID          string `json:"id"`
	Handle      string `json:"handle"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// RoomPeople lists a room's active people with their descriptions,
// described people first, then by name. except is left out ("" for
// nobody).
func (s *Store) RoomPeople(ctx context.Context, roomID, except string) ([]RoomPerson, error) {
	rows, err := s.Pool.Query(ctx, `SELECT m.id::text, m.handle, COALESCE(NULLIF(m.name, ''), m.handle), m.description
		FROM members m JOIN room_members rm ON rm.member_id = m.id AND rm.room_id = $1
		WHERE m.kind = 'person' AND m.status = 'active' AND m.id::text <> $2
		ORDER BY m.description = '', lower(m.name)`, roomID, except)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (RoomPerson, error) {
		var p RoomPerson
		err := r.Scan(&p.ID, &p.Handle, &p.Name, &p.Description)
		return p, err
	})
}

// SuggestForRuns records, on the runs msg started for agentIDs, the people
// System 1 suggests mentioning (0103), so each run's agent is told.
func (s *Store) SuggestForRuns(ctx context.Context, messageID string, agentIDs, memberIDs []string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE agent_runs SET suggest_ids = $3::uuid[] WHERE message_id = $1 AND agent_id = ANY($2::uuid[])`,
		messageID, agentIDs, memberIDs)
	return err
}

// RunSuggestions are the people suggested for a run's agent to mention.
func (s *Store) RunSuggestions(ctx context.Context, runID string) ([]string, error) {
	var ids []string
	err := s.Pool.QueryRow(ctx, `SELECT COALESCE(array_agg(x::text), '{}') FROM agent_runs, unnest(suggest_ids) x WHERE id = $1`, runID).Scan(&ids)
	return ids, err
}

// SuggestMention offers the author of msg, and only them, people to
// mention (0103): an event to their browser, shown under the message
// until they act on it. Nothing is stored and nobody is notified.
func (s *Store) SuggestMention(ctx context.Context, msg Message, people []RoomPerson) error {
	thread := ""
	if msg.ThreadID != nil {
		thread = *msg.ThreadID
	}
	_, err := emit(ctx, s.Pool, msg.RoomID, msg.Author.ID, "mention.suggested",
		map[string]any{"message_id": msg.ID, "thread_id": thread, "people": people})
	return err
}
