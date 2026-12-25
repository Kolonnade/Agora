package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Kolonnade/Agora/internal/voice"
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
	// Theme is the color palette of Agora's pages: "phosphor" (the
	// default), "amber", "cobalt", "orchid" or "graphite".
	Theme string `json:"theme"`
	// Appearance picks the theme's light or dark version: "system" (follow
	// the device, the default), "light" or "dark".
	Appearance string `json:"appearance"`
	// AgentsView is how the Agents page shows agents: "list" (the
	// default) or "grid", cards with large avatars (0039).
	AgentsView string `json:"agents_view"`
	// VoiceLanguage is the language the person speaks in voice messages
	// (0120): "auto" (Earshot detects it, the default) or a code from
	// voice.Languages. A choice made in a room's composer overrides it there.
	VoiceLanguage string `json:"voice_language"`
	// VoiceEnd is what happens when the person stops talking: "send",
	// "check" or "tap" (0271). VoiceWait is how many milliseconds more they
	// may take. VoiceReplies ("on" or "off") reads the answer to a spoken
	// message aloud by itself (0272).
	VoiceEnd     string `json:"voice_end"`
	VoiceWait    string `json:"voice_wait"`
	VoiceReplies string `json:"voice_replies"`
}

// DefaultPrefs apply until a person changes them.
var DefaultPrefs = Prefs{SendKey: "mod", SendKeyTouch: "button", Theme: "phosphor", Appearance: "system", AgentsView: "list", VoiceLanguage: "auto",
	VoiceEnd: "send", VoiceWait: "250", VoiceReplies: "off"}

// PrefValue is one value a setting may take.
type PrefValue struct {
	Value       string `json:"value"`
	Description string `json:"description"`
}

// PrefSetting describes one preference. PrefSettings is the one table the
// API, MCP tools, kolo and error messages read, so a preference added there
// is covered everywhere. Only low-risk display and input settings belong
// here: anything touching keys, scopes, sign-in or rooms never does, since
// a hosted agent with prefs:write may change these for its owner.
type PrefSetting struct {
	Key         string      `json:"key"`
	Description string      `json:"description"`
	Default     string      `json:"default"`
	Values      []PrefValue `json:"values"`
	field       func(*Prefs) *string
}

// PrefSettings lists every preference, in the order they are shown.
var PrefSettings = []PrefSetting{
	{
		Key: "send_key", Description: "The key that sends a message on a keyboard", Default: DefaultPrefs.SendKey,
		Values: []PrefValue{
			{"mod", "Cmd+Return (Ctrl+Return off a Mac) sends; Return adds a line"},
			{"enter", "Return sends; Shift+Return adds a line"},
			{"shift", "Shift+Return sends; Return adds a line"},
			{"alt", "Option+Return (Alt+Return off a Mac) sends; Return adds a line"},
		},
		field: func(p *Prefs) *string { return &p.SendKey },
	},
	{
		Key: "send_key_touch", Description: "The same on a touch screen (phones and tablets)", Default: DefaultPrefs.SendKeyTouch,
		Values: []PrefValue{
			{"button", "Return adds a line; the Send button sends"},
			{"enter", "Return sends"},
		},
		field: func(p *Prefs) *string { return &p.SendKeyTouch },
	},
	{
		Key: "theme", Description: "The color theme of Agora's pages", Default: DefaultPrefs.Theme,
		Values: []PrefValue{
			{"phosphor", "Phosphor: green CRT phosphor, Agora's own"},
			{"amber", "Amber: an amber monochrome terminal"},
			{"cobalt", "Cobalt: cool blue"},
			{"orchid", "Orchid: violet"},
			{"graphite", "Graphite: neutral grey with a red-orange accent"},
		},
		field: func(p *Prefs) *string { return &p.Theme },
	},
	{
		Key: "appearance", Description: "Whether the theme is light or dark", Default: DefaultPrefs.Appearance,
		Values: []PrefValue{
			{"system", "Follow the device's light or dark setting"},
			{"light", "Always light"},
			{"dark", "Always dark"},
		},
		field: func(p *Prefs) *string { return &p.Appearance },
	},
	{
		Key: "agents_view", Description: "How the Agents page shows agents", Default: DefaultPrefs.AgentsView,
		Values: []PrefValue{
			{"list", "A list with each agent's model, rooms and runner"},
			{"grid", "A grid of cards with large avatars"},
		},
		field: func(p *Prefs) *string { return &p.AgentsView },
	},
	{
		Key: "voice_language", Description: "The language you speak in voice messages", Default: DefaultPrefs.VoiceLanguage,
		Values: voiceLanguageValues(),
		field:  func(p *Prefs) *string { return &p.VoiceLanguage },
	},
	{
		Key: "voice_end", Description: "What happens when you stop talking in a voice message", Default: DefaultPrefs.VoiceEnd,
		Values: []PrefValue{
			{"send", "The message is sent"},
			{"check", "The words wait in the message box to be checked"},
			{"tap", "Nothing: you press the microphone again, and the recording is attached"},
		},
		field: func(p *Prefs) *string { return &p.VoiceEnd },
	},
	{
		Key: "voice_wait", Description: "How long you may pause before a voice message ends, in milliseconds after your words are written", Default: DefaultPrefs.VoiceWait,
		Values: []PrefValue{
			{"250", "A quarter of a second"},
			{"1000", "One second"},
			{"2000", "Two seconds"},
			{"3000", "Three seconds"},
		},
		field: func(p *Prefs) *string { return &p.VoiceWait },
	},
	{
		Key: "voice_replies", Description: "Whether an agent's answer to a voice message is read aloud by itself", Default: DefaultPrefs.VoiceReplies,
		Values: []PrefValue{
			{"off", "Only when you press Listen"},
			{"on", "Read it aloud when it arrives, in the room where you spoke"},
		},
		field: func(p *Prefs) *string { return &p.VoiceReplies },
	},
}

// voiceLanguageValues are auto and one value per voice.Languages.
func voiceLanguageValues() []PrefValue {
	vs := []PrefValue{{"auto", "Detect the language"}}
	for _, l := range voice.Languages {
		d := l.English
		if l.Native != l.English {
			d = l.Native + " (" + l.English + ")"
		}
		vs = append(vs, PrefValue{l.Code, d})
	}
	return vs
}

// PrefSettingByKey finds a setting.
func PrefSettingByKey(key string) (PrefSetting, bool) {
	for _, s := range PrefSettings {
		if s.Key == key {
			return s, true
		}
	}
	return PrefSetting{}, false
}

// Valid reports whether v is one of the setting's values.
func (s PrefSetting) Valid(v string) bool {
	return slices.ContainsFunc(s.Values, func(x PrefValue) bool { return x.Value == v })
}

// Choices is the setting's values joined by |, e.g. "mod|enter|shift|alt".
func (s PrefSetting) Choices() string {
	vs := make([]string, len(s.Values))
	for i, v := range s.Values {
		vs[i] = v.Value
	}
	return strings.Join(vs, "|")
}

// Describe names a value: "enter (Return sends; Shift+Return adds a line)".
func (s PrefSetting) Describe(v string) string {
	for _, x := range s.Values {
		if x.Value == v {
			return v + " (" + x.Description + ")"
		}
	}
	return v
}

// PrefsHelp lists every setting and its values, for error messages:
// "send_key mod|enter|shift|alt, send_key_touch button|enter".
func PrefsHelp() string {
	parts := make([]string, len(PrefSettings))
	for i, s := range PrefSettings {
		parts[i] = s.Key + " " + s.Choices()
	}
	return strings.Join(parts, ", ")
}

// Get returns the value of a setting.
func (p Prefs) Get(key string) string {
	s, ok := PrefSettingByKey(key)
	if !ok {
		return ""
	}
	return *s.field(&p)
}

// Set changes a setting after checking the value.
func (p *Prefs) Set(key, v string) error {
	s, ok := PrefSettingByKey(key)
	if !ok {
		return fmt.Errorf("unknown setting %q; settings: %s", key, PrefsHelp())
	}
	if !s.Valid(v) {
		return fmt.Errorf("%s must be one of %s (got %q); settings: %s", key, s.Choices(), v, PrefsHelp())
	}
	*s.field(p) = v
	return nil
}

// ValidSendKey reports whether k is a send_key value; touch is for
// send_key_touch.
func ValidSendKey(k string, touch bool) bool {
	key := "send_key"
	if touch {
		key = "send_key_touch"
	}
	s, _ := PrefSettingByKey(key)
	return s.Valid(k)
}

// Prefs returns a member's preferences, or the defaults.
func (s *Store) Prefs(ctx context.Context, memberID string) (Prefs, error) {
	p := DefaultPrefs
	err := s.Pool.QueryRow(ctx, `SELECT send_key, send_key_touch, theme, appearance, agents_view, voice_language, voice_end, voice_wait, voice_replies FROM member_prefs WHERE member_id = $1`, memberID).
		Scan(&p.SendKey, &p.SendKeyTouch, &p.Theme, &p.Appearance, &p.AgentsView, &p.VoiceLanguage, &p.VoiceEnd, &p.VoiceWait, &p.VoiceReplies)
	if err == pgx.ErrNoRows {
		return DefaultPrefs, nil
	}
	return p, err
}

// SetPrefs stores a member's preferences and tells their open pages, which
// update their composers and colors without a reload.
func (s *Store) SetPrefs(ctx context.Context, memberID string, p Prefs) (Prefs, error) {
	err := s.tx(ctx, func(tx pgx.Tx) error {
		if p.AgentsView == "" {
			p.AgentsView = DefaultPrefs.AgentsView
		}
		if p.VoiceLanguage == "" {
			p.VoiceLanguage = DefaultPrefs.VoiceLanguage
		}
		if p.VoiceEnd == "" {
			p.VoiceEnd = DefaultPrefs.VoiceEnd
		}
		if p.VoiceWait == "" {
			p.VoiceWait = DefaultPrefs.VoiceWait
		}
		if p.VoiceReplies == "" {
			p.VoiceReplies = DefaultPrefs.VoiceReplies
		}
		_, err := tx.Exec(ctx, `INSERT INTO member_prefs (member_id, send_key, send_key_touch, theme, appearance, agents_view, voice_language, voice_end, voice_wait, voice_replies) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (member_id) DO UPDATE SET send_key = EXCLUDED.send_key, send_key_touch = EXCLUDED.send_key_touch,
				theme = EXCLUDED.theme, appearance = EXCLUDED.appearance, agents_view = EXCLUDED.agents_view,
				voice_language = EXCLUDED.voice_language, voice_end = EXCLUDED.voice_end,
				voice_wait = EXCLUDED.voice_wait, voice_replies = EXCLUDED.voice_replies, updated_at = now()`,
			memberID, p.SendKey, p.SendKeyTouch, p.Theme, p.Appearance, p.AgentsView, p.VoiceLanguage, p.VoiceEnd, p.VoiceWait, p.VoiceReplies)
		if err != nil {
			return err
		}
		_, err = emit(ctx, tx, "", memberID, "prefs.updated", map[string]any{"prefs": p})
		return err
	})
	return p, err
}

// OwnerRequest is the run behind an agent's run token, when its owner asked
// for it in person.
type OwnerRequest struct {
	RunID     string
	RoomID    string
	MessageID string // the owner's message that woke the agent
	ThreadID  string // the thread to answer in: the trigger's, or the trigger itself
}

// OwnerRequestedRun returns the running run whose token is keyID, if the
// agent's owner (ownerID) started it with a message they wrote themselves:
// not through an API key (their own scripts and agents relay other people's
// words), not a server-posted lull check, and not a deleted message. Any
// other run, or a key that is not a live run token, is ErrNotFound. This is
// the server's own check: it does not trust what the runner or the agent
// says about who asked.
func (s *Store) OwnerRequestedRun(ctx context.Context, keyID, ownerID string) (OwnerRequest, error) {
	var o OwnerRequest
	var thread *string
	err := s.Pool.QueryRow(ctx, `SELECT x.id, x.room_id, t.id, t.thread_id::text
		FROM agent_runs x
		JOIN members ag ON ag.id = x.agent_id
		JOIN messages t ON t.id = x.message_id
		WHERE x.token_key_id = $1 AND x.status = 'running' AND x.reason IN ('mention', 'reply', 'routed')
		  AND ag.owner_id = $2 AND t.author_id = $2 AND t.room_id = x.room_id
		  AND t.via_key_id IS NULL AND t.via_label = '' AND t.deleted_at IS NULL`, keyID, ownerID).
		Scan(&o.RunID, &o.RoomID, &o.MessageID, &thread)
	if err != nil {
		return o, notFound(err)
	}
	o.ThreadID = o.MessageID
	if thread != nil {
		o.ThreadID = *thread
	}
	return o, nil
}

// PrefChange is one setting an agent changed.
type PrefChange struct {
	Key  string `json:"key"`
	From string `json:"from"`
	To   string `json:"to"`
}

// PrefsNotice tells the owner, in the thread they asked in, which settings
// their agent changed, from what to what, and how to undo it. It is posted
// as the agent (a notice: it wakes nobody) and lands in the owner's inbox.
func (s *Store) PrefsNotice(ctx context.Context, base Post, ownerID, ownerHandle string, o OwnerRequest, changes []PrefChange, lim Limits) (Message, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "**Changed @%s's settings** at their request:", ownerHandle)
	var undo []string
	for _, c := range changes {
		st, _ := PrefSettingByKey(c.Key)
		fmt.Fprintf(&b, "\n- %s (%s): from %s to %s", c.Key, strings.ToLower(st.Description), st.Describe(c.From), st.Describe(c.To))
		undo = append(undo, c.Key+"="+c.From)
	}
	fmt.Fprintf(&b, "\n\nTo undo, ask me to set %s, or change it in Settings → Profile.", strings.Join(undo, " "))
	return s.OwnerNotice(ctx, base, ownerID, o, b.String(), lim)
}

// OwnerNotice posts body as the agent (a notice: it wakes nobody) in the
// thread its owner asked in, and puts it in the owner's inbox.
func (s *Store) OwnerNotice(ctx context.Context, base Post, ownerID string, o OwnerRequest, body string, lim Limits) (Message, error) {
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
