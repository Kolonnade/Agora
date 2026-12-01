package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/sessionaction"
	"github.com/Kolonnade/Agora/internal/store"
)

// Interactive sessions in a room (0035): "Claude Code session available ·
// @offwhite/mini" in the room header, with its actions, and the owner's
// approvals of confirm actions.

type sessionChip struct {
	ID, Mention, Harness, Remote string
	Online, Busy                 bool
	Seen, SeenISO                string
	Actions                      []sessionActionRow
	RunAction                    string
	Mine                         bool
}

type sessionActionRow struct {
	Name, Description, Kind, Params, Callers string
	Confirm                                  bool
	HasParams                                bool
}

type approvalRow struct {
	ID, Action, Session, Caller, Args string
	Approve, Deny, ThreadURL          string
}

func harnessLabel(h string) string {
	switch h {
	case "claude-code":
		return "Claude Code"
	case "codex":
		return "Codex"
	case "opencode":
		return "OpenCode"
	}
	return h
}

func paramsText(ps []sessionaction.Param) string {
	parts := make([]string, 0, len(ps))
	for _, p := range ps {
		s := p.Name + "="
		switch p.Type {
		case "enum":
			s += strings.Join(p.Enum, "|")
		case "bool":
			s += "true|false"
		default:
			s += "…"
		}
		if !p.Required {
			s = "[" + s + "]"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func chipOf(l store.LiveSession, slug, viewerID string, now time.Time) sessionChip {
	c := sessionChip{ID: l.ID, Mention: l.Mention, Remote: l.Remote, Harness: harnessLabel(l.Harness), Online: l.Online, Busy: l.Busy,
		Seen: strings.ToLower(ago(l.LastSeen, now)), SeenISO: l.LastSeen.UTC().Format(time.RFC3339),
		RunAction: roomURL(slug) + "/sessions/" + url.PathEscape(l.ID) + "/run", Mine: l.Owner.ID == viewerID}
	for _, a := range l.Actions {
		c.Actions = append(c.Actions, sessionActionRow{Name: a.Name, Description: a.Description, Kind: a.Kind, Params: paramsText(a.Params),
			Callers: a.Callers.Describe(), Confirm: a.Confirm, HasParams: len(a.Params) > 0})
	}
	return c
}

// loadSessions fills the room's session chips (online sessions in the
// header when they offer actions, every one in the member list) and the viewer's approvals.
func (u *UI) loadSessions(ctx context.Context, rc *roomContext, v *viewer) error {
	if rc.Room.Repo == nil {
		return nil
	}
	ls, err := u.st.SessionsInRoom(ctx, rc.Room.ID)
	if err != nil {
		return err
	}
	now := time.Now()
	for _, l := range ls {
		c := chipOf(l, rc.Room.Slug, v.M.ID, now)
		rc.View.AllSessions = append(rc.View.AllSessions, c)
		// The header shows only sessions with actions to run; a session
		// that offers none is just presence, listed with the members
		// (0132).
		if l.Online && len(c.Actions) > 0 {
			rc.View.Sessions = append(rc.View.Sessions, c)
		}
	}
	qs, err := u.st.RoomSessionRequests(ctx, rc.Room.ID)
	if err != nil {
		return err
	}
	for _, q := range qs {
		if q.Status != "awaiting_approval" || q.OwnerID != v.M.ID {
			continue
		}
		base := roomURL(rc.Room.Slug) + "/session-requests/" + url.PathEscape(q.ID)
		args := make([]string, 0, len(q.Args))
		for k, val := range q.Args {
			args = append(args, k+"="+val)
		}
		rc.View.Approvals = append(rc.View.Approvals, approvalRow{ID: q.ID, Action: q.Action, Session: q.Session, Caller: "@" + q.Caller.Handle,
			Args: strings.Join(args, " "), Approve: base + "/approve", Deny: base + "/deny", ThreadURL: roomURL(rc.Room.Slug) + "/t/" + url.PathEscape(q.ThreadID)})
	}
	return nil
}

// parseArgs reads "k=v k2=\"a b\"" from the action form.
func parseArgs(s string) (map[string]string, error) {
	c, ok, err := sessionaction.ParseMention("@x/y a " + strings.TrimSpace(strings.ReplaceAll(s, "\n", " ")))
	if strings.TrimSpace(s) == "" {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errBadArgs
	}
	return c.Args, nil
}

type argsError string

func (e argsError) Error() string { return string(e) }

const errBadArgs = argsError("write the arguments as name=value, separated by spaces (quote a value with spaces: name=\"a b\")")

// runSessionAction is the action menu's form on a session chip.
func (u *UI) runSessionAction(w http.ResponseWriter, r *http.Request, v *viewer) {
	room := r.PathValue("room")
	action := strings.TrimSpace(r.PostFormValue("action"))
	args, err := parseArgs(r.PostFormValue("args"))
	if err != nil {
		u.renderError(w, r, http.StatusBadRequest, errPage{Status: "[FAIL] 400 invalid arguments", Title: err.Error(), Lede: "Go back and try again."})
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/sessions/"+url.PathEscape(r.PathValue("id"))+"/actions/"+url.PathEscape(action),
		map[string]any{"room": room, "args": args})
	if !res.OK() {
		if res.Status == http.StatusNotFound && !strings.Contains(res.Message(), "action") {
			u.apiFailure(w, r, res)
			return
		}
		u.renderError(w, r, res.Status, errPage{Status: "[FAIL] " + http.StatusText(res.Status), Title: res.Message(), Lede: "Go back and try again."})
		return
	}
	var out struct {
		Request store.SessionRequest `json:"request"`
	}
	if res.Decode(&out) == nil && out.Request.ThreadID != "" {
		http.Redirect(w, r, roomURL(room)+"/t/"+url.PathEscape(out.Request.ThreadID), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, roomURL(room), http.StatusSeeOther)
}

func (u *UI) decideSessionRequest(w http.ResponseWriter, r *http.Request, v *viewer) {
	verb := "approve"
	if strings.HasSuffix(r.URL.Path, "/deny") {
		verb = "deny"
	}
	res := u.apiCall(r, "POST", "/api/v1/session-requests/"+url.PathEscape(r.PathValue("id"))+"/"+verb, map[string]any{})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	var out struct {
		Request store.SessionRequest `json:"request"`
	}
	if res.Decode(&out) == nil && out.Request.ThreadID != "" {
		http.Redirect(w, r, roomURL(r.PathValue("room"))+"/t/"+url.PathEscape(out.Request.ThreadID), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room")), http.StatusSeeOther)
}

// sessionLabel is how a message posted from an interactive session (0058)
// names it next to its author: "via Claude Code · 1a2b3c4d" (the harness
// and the first eight characters of its session id), a title with the
// whole id, and a link to the session's chip in the room header while it
// is live there.
func sessionLabel(via string, rc *roomContext) (label, title, link string) {
	harness, presence, id := store.ParseViaSession(via)
	name := harnessLabel(harness)
	if name == "" {
		name = "session"
	}
	short := id
	if r := []rune(short); len(r) > 8 {
		short = string(r[:8])
	}
	label = "via " + name
	if short != "" {
		label += " · " + short
	}
	title = name + " session " + id
	if presence != "" && rc != nil && rc.View != nil {
		for _, s := range rc.View.Sessions {
			if s.ID == presence && s.Online {
				link = "#session-" + presence
				break
			}
		}
	}
	return label, title, link
}
