package store

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// A person chooses their name and handle on the Welcome step and can change
// both later (issue 0046, docs/design.md#handles-and-names). Ids are what
// stay stable: messages, inbox items, keys and agents point at the member
// id, and a handle is only how people write a mention.

// HandleHold is how long an old handle stays reserved for the person who
// changed away from it: mentions and lookups of it resolve to them, and
// nobody else can take it.
const HandleHold = 30 * 24 * time.Hour

// HandleChangeEvery is how often a person may change their own handle.
const HandleChangeEvery = 24 * time.Hour

// MaxNameLen is the longest display name, in characters.
const MaxNameLen = 64

// HandleRules says what a person's handle may be, for error messages and
// form hints.
const HandleRules = "2–24 characters: lowercase letters, digits, - and _, starting with a letter"

var personHandleRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,23}$`)

// ReservedHandles are refused as handles for people and agents: they would
// be confusing in a mention (@everyone) or read as a route or a role.
var ReservedHandles = []string{
	"activity", "admin", "agents", "agora", "all", "api", "auth", "bot", "channel", "connect", "docs",
	"downloads", "everyone", "help", "here", "id", "install", "invite", "invites", "join", "kolo",
	"login", "logout", "me", "members", "new", "notifications", "null", "owner", "portiko", "profile",
	"room", "rooms", "root", "runners", "search", "settings", "signin", "signup", "static", "support",
	"system", "tasks", "teams", "u", "r", "unsubscribe", "welcome",
}

// HandleReserved reports whether h is one of ReservedHandles.
func HandleReserved(h string) bool { return slices.Contains(ReservedHandles, h) }

// NormalizeHandle lowercases a handle as typed and drops a leading @.
func NormalizeHandle(s string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSpace(s), "@"))
}

// ProfileError is a name or handle the server refused, with a code for API
// clients and a message for people.
type ProfileError struct {
	Code    string // invalid_name, invalid_handle, reserved_handle, handle_taken, handle_rate_limited
	Message string
	// RetryAt is when the next handle change is allowed (handle_rate_limited).
	RetryAt time.Time
}

func (e *ProfileError) Error() string { return e.Message }

// CheckHandle checks a person's handle against the rules and the reserved
// words. It does not look at who holds it.
func CheckHandle(h string) *ProfileError {
	if !personHandleRE.MatchString(h) {
		return &ProfileError{Code: "invalid_handle", Message: "a handle is " + HandleRules}
	}
	if HandleReserved(h) {
		return &ProfileError{Code: "reserved_handle", Message: "@" + h + " is reserved; choose another handle"}
	}
	return nil
}

// CheckName trims a display name and checks it: 1–64 characters, with no
// control or bidirectional-override characters (which could make a name
// read as something else).
func CheckName(s string) (string, *ProfileError) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", &ProfileError{Code: "invalid_name", Message: "a name is required"}
	}
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxNameLen {
		return "", &ProfileError{Code: "invalid_name", Message: fmt.Sprintf("a name is at most %d characters", MaxNameLen)}
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return "", &ProfileError{Code: "invalid_name", Message: "a name can't contain control or text-direction characters"}
		}
	}
	return s, nil
}

// lockHandles serializes everyone claiming or giving up these handles until
// the transaction ends, so a handle being changed away from can't be taken
// in the gap before its reservation is visible.
func lockHandles(ctx context.Context, tx pgx.Tx, hs ...string) error {
	hs = slices.Clone(hs)
	sort.Strings(hs)
	for i, h := range hs {
		if i > 0 && h == hs[i-1] {
			continue
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('agora-handle:' || $1))`, h); err != nil {
			return err
		}
	}
	return nil
}

// handleHeldByOther reports whether h is someone else's: the current handle
// of another member, or another member's old handle in its 30 days.
func handleHeldByOther(ctx context.Context, q querier, memberID, h string) (bool, error) {
	var held bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM members WHERE handle = $1 AND id::text <> $2)
		OR EXISTS (SELECT 1 FROM member_handle_history WHERE old_handle = $1 AND member_id::text <> $2
			AND changed_at > now() - interval '30 days')`, h, memberID).Scan(&held)
	return held, err
}

// agentHandleFree refuses, as ErrConflict, an agent handle that a person
// gave up in the last 30 days. A handle someone holds now is caught by the
// unique index.
func agentHandleFree(ctx context.Context, tx pgx.Tx, agentID, h string) error {
	if err := lockHandles(ctx, tx, h); err != nil {
		return err
	}
	var held bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM member_handle_history WHERE old_handle = $1 AND member_id::text <> $2
		AND changed_at > now() - interval '30 days')`, h, agentID).Scan(&held)
	if err != nil {
		return err
	}
	if held {
		return ErrConflict
	}
	return nil
}

func takenError(h string) *ProfileError {
	return &ProfileError{Code: "handle_taken", Message: "@" + h + " is taken; choose another handle"}
}

// HandleCheck is the answer to "can I have this handle?".
type HandleCheck struct {
	Handle    string `json:"handle"`
	Available bool   `json:"available"`
	Code      string `json:"code,omitempty"`
	Message   string `json:"message"`
}

// CheckHandleFor says whether memberID could take the handle raw now: the
// rules, the reserved words, and whether someone else holds it.
func (s *Store) CheckHandleFor(ctx context.Context, memberID, raw string) (HandleCheck, error) {
	h := NormalizeHandle(raw)
	out := HandleCheck{Handle: h}
	var cur string
	if err := s.Pool.QueryRow(ctx, `SELECT handle FROM members WHERE id = $1`, memberID).Scan(&cur); err != nil {
		return out, notFound(err)
	}
	if h == cur {
		out.Available, out.Message = true, "@"+h+" is your handle now."
		return out, nil
	}
	if pe := CheckHandle(h); pe != nil {
		out.Code, out.Message = pe.Code, upperFirst(pe.Message)+"."
		return out, nil
	}
	held, err := handleHeldByOther(ctx, s.Pool, memberID, h)
	if err != nil {
		return out, err
	}
	if held {
		pe := takenError(h)
		out.Code, out.Message = pe.Code, upperFirst(pe.Message)+"."
		return out, nil
	}
	out.Available, out.Message = true, "@"+h+" is available."
	return out, nil
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// emitMemberUpdated tells every room m is in that m changed (name, handle
// or avatar), so open pages can show it.
func emitMemberUpdated(ctx context.Context, tx pgx.Tx, m Member) error {
	rows, err := tx.Query(ctx, `SELECT room_id FROM room_members WHERE member_id = $1`, m.ID)
	if err != nil {
		return err
	}
	rooms, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	m.Email, m.Subject = "", ""
	for _, r := range rooms {
		if _, err := emit(ctx, tx, r, "", "member.updated", map[string]any{"member": m}); err != nil {
			return err
		}
	}
	return nil
}

// CompleteOnboarding saves the name and handle a new person chose on the
// Welcome step and marks them onboarded. The handle they were given at
// sign-in was only a suggestion, so changing it here records no history
// and counts toward no limit. A person already onboarded is ErrConflict.
func (s *Store) CompleteOnboarding(ctx context.Context, memberID, name, handle string) (Member, error) {
	name, pe := CheckName(name)
	if pe != nil {
		return Member{}, pe
	}
	handle = NormalizeHandle(handle)
	var m Member
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var cur, kind string
		var done bool
		err := tx.QueryRow(ctx, `SELECT handle, kind, onboarded_at IS NOT NULL FROM members WHERE id = $1 FOR UPDATE`, memberID).Scan(&cur, &kind, &done)
		if err != nil {
			return notFound(err)
		}
		if kind != "person" {
			return ErrNotFound
		}
		if done {
			return ErrConflict
		}
		if handle != cur {
			if pe := CheckHandle(handle); pe != nil {
				return pe
			}
			if err := lockHandles(ctx, tx, handle); err != nil {
				return err
			}
			held, err := handleHeldByOther(ctx, tx, memberID, handle)
			if err != nil {
				return err
			}
			if held {
				return takenError(handle)
			}
		}
		m, err = scanMember(tx.QueryRow(ctx, `UPDATE members SET name = $2, handle = $3, onboarded_at = now(), updated_at = now()
			WHERE id = $1 RETURNING `+memberCols, memberID, name, handle))
		if isUnique(err) {
			return takenError(handle)
		}
		if err != nil {
			return err
		}
		return emitMemberUpdated(ctx, tx, m)
	})
	return m, err
}

// MarkOnboarded marks a person onboarded without changing anything else.
func (s *Store) MarkOnboarded(ctx context.Context, memberID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE members SET onboarded_at = COALESCE(onboarded_at, now()) WHERE id = $1`, memberID)
	return err
}

// ProfileChange is a change to a person's name and handle; nil fields stay.
type ProfileChange struct {
	MemberID string
	Name     *string
	Handle   *string
	// ByID is who asked: the person, or an admin.
	ByID string
	// Admin is an admin's rename (after a dispute, say): it skips the
	// once-a-day limit and is recorded as theirs.
	Admin bool
}

// FieldChange is one field that changed.
type FieldChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// ChangeProfile changes a person's name and handle. A new handle must
// follow the rules, not be held by anyone else (now, or in the 30 days
// after they changed away from it), and, unless an admin makes the change,
// come at least a day after the person's last change. The old handle is
// recorded in member_handle_history, which keeps it theirs for 30 days.
// Refusals are *ProfileError.
func (s *Store) ChangeProfile(ctx context.Context, c ProfileChange) (Member, []FieldChange, error) {
	var name, handle string
	if c.Name != nil {
		n, pe := CheckName(*c.Name)
		if pe != nil {
			return Member{}, nil, pe
		}
		name = n
	}
	if c.Handle != nil {
		handle = NormalizeHandle(*c.Handle)
	}
	var m Member
	var changes []FieldChange
	err := s.tx(ctx, func(tx pgx.Tx) error {
		var curName, curHandle, kind string
		err := tx.QueryRow(ctx, `SELECT name, handle, kind FROM members WHERE id = $1 FOR UPDATE`, c.MemberID).Scan(&curName, &curHandle, &kind)
		if err != nil {
			return notFound(err)
		}
		if kind != "person" {
			return ErrNotFound
		}
		newName, newHandle := curName, curHandle
		if c.Name != nil && name != curName {
			newName = name
			changes = append(changes, FieldChange{Field: "name", From: curName, To: name})
		}
		if c.Handle != nil && handle != curHandle {
			if pe := CheckHandle(handle); pe != nil {
				return pe
			}
			if err := lockHandles(ctx, tx, curHandle, handle); err != nil {
				return err
			}
			held, err := handleHeldByOther(ctx, tx, c.MemberID, handle)
			if err != nil {
				return err
			}
			if held {
				return takenError(handle)
			}
			if !c.Admin {
				var last *time.Time
				if err := tx.QueryRow(ctx, `SELECT max(changed_at) FROM member_handle_history WHERE member_id = $1`, c.MemberID).Scan(&last); err != nil {
					return err
				}
				if last != nil && time.Since(*last) < HandleChangeEvery {
					at := last.Add(HandleChangeEvery)
					return &ProfileError{Code: "handle_rate_limited", RetryAt: at,
						Message: "a handle can be changed once a day; you can change yours again after " + at.UTC().Format("2006-01-02 15:04 UTC")}
				}
			}
			if _, err := tx.Exec(ctx, `INSERT INTO member_handle_history (member_id, old_handle, new_handle, changed_by, by_admin)
				VALUES ($1, $2, $3, NULLIF($4, '')::uuid, $5)`, c.MemberID, curHandle, handle, c.ByID, c.Admin); err != nil {
				return err
			}
			newHandle = handle
			changes = append(changes, FieldChange{Field: "handle", From: curHandle, To: handle})
		}
		if len(changes) == 0 {
			m, err = scanMember(tx.QueryRow(ctx, `SELECT `+memberCols+` FROM members WHERE id = $1`, c.MemberID))
			return err
		}
		m, err = scanMember(tx.QueryRow(ctx, `UPDATE members SET name = $2, handle = $3, updated_at = now()
			WHERE id = $1 RETURNING `+memberCols, c.MemberID, newName, newHandle))
		if isUnique(err) {
			return takenError(handle)
		}
		if err != nil {
			return err
		}
		return emitMemberUpdated(ctx, tx, m)
	})
	if err != nil {
		return Member{}, nil, err
	}
	return m, changes, nil
}

// NameNotice tells the owner, in the thread they asked in, that their agent
// changed their name, and how to undo it; it is also put in their inbox
// (0016's rules for an agent changing its owner's settings).
func (s *Store) NameNotice(ctx context.Context, base Post, ownerID, ownerHandle string, o OwnerRequest, c FieldChange, lim Limits) (Message, error) {
	from := c.From
	if from == "" {
		from = "(none)"
	}
	body := fmt.Sprintf("**Changed @%s's name** at their request: from %q to %q.\n\nTo undo, ask me to set the name back, or change it in Settings → Profile.", ownerHandle, from, c.To)
	base.RoomID, base.Body, base.Notice, base.ThreadID, base.AssetIDs = o.RoomID, body, true, o.ThreadID, nil
	m, err := s.PostMessage(ctx, base, lim)
	if err != nil {
		return m, err
	}
	err = s.tx(ctx, func(tx pgx.Tx) error {
		return insertInbox(ctx, tx, recipient{memberID: ownerID, reason: "reply"}, o.RoomID, m.ID, "")
	})
	return m, err
}

// HandleChange is one row of a person's handle history.
type HandleChange struct {
	OldHandle string    `json:"old_handle"`
	NewHandle string    `json:"new_handle"`
	ByAdmin   bool      `json:"by_admin"`
	ChangedAt time.Time `json:"changed_at"`
	// HeldUntil is when the old handle stops being reserved for them.
	HeldUntil time.Time `json:"held_until"`
}

// RecentHandleChanges lists a person's handle changes of the last 30 days,
// newest first: the old handles still reserved for them.
func (s *Store) RecentHandleChanges(ctx context.Context, memberID string) ([]HandleChange, error) {
	rows, err := s.Pool.Query(ctx, `SELECT old_handle, new_handle, by_admin, changed_at FROM member_handle_history
		WHERE member_id = $1 AND changed_at > now() - interval '30 days' ORDER BY changed_at DESC`, memberID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (HandleChange, error) {
		var h HandleChange
		err := r.Scan(&h.OldHandle, &h.NewHandle, &h.ByAdmin, &h.ChangedAt)
		h.HeldUntil = h.ChangedAt.Add(HandleHold)
		return h, err
	})
}

// CurrentHandle maps a handle as written to the handle to look up: the
// current handle of the person who gave it up in the last 30 days, or h.
func (s *Store) CurrentHandle(ctx context.Context, h string) (string, error) {
	var out string
	err := s.Pool.QueryRow(ctx, `SELECT agora_current_handle($1)`, NormalizeHandle(h)).Scan(&out)
	return out, err
}
