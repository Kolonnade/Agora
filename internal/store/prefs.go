package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Prefs are a person's preferences.
type Prefs struct {
	// SendKey is the key that sends a message on a keyboard: "mod"
	// (Cmd or Ctrl+Return, the default), "enter" (Return; Shift+Return for
	// a new line), "shift" (Shift+Return) or "alt" (Option or Alt+Return).
	SendKey string `json:"send_key"`
	// SendKeyTouch is the same on a touch screen: "button" (Return adds a
	// line and the Send button sends, the default) or "enter".
	SendKeyTouch string `json:"send_key_touch"`
}

// DefaultPrefs apply until a person changes them.
var DefaultPrefs = Prefs{SendKey: "mod", SendKeyTouch: "button"}

// ValidSendKey reports whether k is a send_key value; touch is for
// send_key_touch.
func ValidSendKey(k string, touch bool) bool {
	if touch {
		return k == "button" || k == "enter"
	}
	return k == "mod" || k == "enter" || k == "shift" || k == "alt"
}

// Prefs returns a member's preferences, or the defaults.
func (s *Store) Prefs(ctx context.Context, memberID string) (Prefs, error) {
	p := DefaultPrefs
	err := s.Pool.QueryRow(ctx, `SELECT send_key, send_key_touch FROM member_prefs WHERE member_id = $1`, memberID).Scan(&p.SendKey, &p.SendKeyTouch)
	if err == pgx.ErrNoRows {
		return DefaultPrefs, nil
	}
	return p, err
}

// SetPrefs stores a member's preferences.
func (s *Store) SetPrefs(ctx context.Context, memberID string, p Prefs) (Prefs, error) {
	_, err := s.Pool.Exec(ctx, `INSERT INTO member_prefs (member_id, send_key, send_key_touch) VALUES ($1, $2, $3)
		ON CONFLICT (member_id) DO UPDATE SET send_key = EXCLUDED.send_key, send_key_touch = EXCLUDED.send_key_touch, updated_at = now()`,
		memberID, p.SendKey, p.SendKeyTouch)
	return p, err
}
