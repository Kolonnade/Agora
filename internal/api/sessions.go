package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/sessionaction"
	"github.com/Kolonnade/Agora/internal/store"
)

// Interactive sessions (0035): presence of a person's Claude Code (or
// Codex, OpenCode) session through kolo mcp, its named actions, and
// action requests from the rooms linked to the repository it runs in.

// HeartbeatEvery is how often kolo mcp should send a heartbeat.
const HeartbeatEvery = 30 * time.Second

// MaxResultOutput bounds a result's output tail as stored and shown.
const MaxResultOutput = 4000

var (
	instanceRE = regexp.MustCompile(`^[a-f0-9]{16,64}$`)
	harnessRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	versionRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,39}$`)
)

// heartbeatIn is what kolo mcp reports. Its fields are the whole of what a
// session tells Agora about itself: no path, hostname or username field
// exists, and unknown fields are refused.
type heartbeatIn struct {
	Instance       string                 `json:"instance"`
	Harness        string                 `json:"harness"`
	HarnessVersion string                 `json:"harness_version"`
	StartedAt      time.Time              `json:"started_at"`
	Remote         string                 `json:"remote"`
	Busy           bool                   `json:"busy"`
	Actions        []sessionaction.Public `json:"actions"`
}

// sessionHeartbeat records a heartbeat and answers with the session, the
// rooms it shows in and the requests waiting for it.
func (a *API) sessionHeartbeat(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.IsKey() {
		bad(w, "a session reports with its API key (kolo mcp)")
		return
	}
	if p.IsAgent() {
		writeErr(w, http.StatusForbidden, "people_only", "sessions are people's own Claude Code, Codex or OpenCode sessions; hosted agents run through the runner")
		return
	}
	var in heartbeatIn
	if !decode(w, r, &in) {
		return
	}
	if !instanceRE.MatchString(in.Instance) {
		bad(w, "instance is a random id: 16 to 64 lower-case hex digits")
		return
	}
	if !harnessRE.MatchString(in.Harness) {
		bad(w, "harness is a short name such as claude-code, codex or opencode")
		return
	}
	if in.HarnessVersion != "" && !versionRE.MatchString(in.HarnessVersion) {
		bad(w, "harness_version is a version such as 2.1.0")
		return
	}
	if in.StartedAt.IsZero() || in.StartedAt.After(time.Now().Add(5*time.Minute)) {
		in.StartedAt = time.Now()
	}
	remote := ""
	if strings.TrimSpace(in.Remote) != "" {
		var err error
		if remote, err = gitstatus.NormalizeRemote(in.Remote); err != nil {
			bad(w, "remote: "+err.Error())
			return
		}
	}
	if in.Actions == nil {
		in.Actions = []sessionaction.Public{}
	}
	for i := range in.Actions {
		if in.Actions[i].Params == nil {
			in.Actions[i].Params = []sessionaction.Param{}
		}
	}
	if err := sessionaction.ValidatePublic(in.Actions); err != nil {
		bad(w, "actions: "+err.Error())
		return
	}
	a.expireRequests(r.Context())
	sess, err := a.st.SessionHeartbeat(r.Context(), store.SessionBeat{MemberID: p.MemberID, KeyID: p.KeyID, Instance: in.Instance,
		Harness: in.Harness, HarnessVersion: in.HarnessVersion, Remote: remote, StartedAt: in.StartedAt, Busy: in.Busy, Actions: in.Actions})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	rooms, err := a.st.SessionRooms(r.Context(), sess.ID, "")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	pending, err := a.st.SessionRequests(r.Context(), sess.ID, "pending")
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess, "rooms": rooms, "requests": pending,
		"heartbeat_seconds": int(HeartbeatEvery.Seconds()), "offline_after_seconds": int(store.SessionOffline.Seconds())})
}

// expireRequests times out requests that waited too long and says so in
// their threads.
func (a *API) expireRequests(ctx context.Context) {
	qs, err := a.st.ExpireSessionRequests(ctx)
	if err != nil {
		a.log.Warn("expire session requests", "err", err)
		return
	}
	for _, q := range qs {
		a.requestReply(ctx, q, nil)
	}
}

// session loads a session the caller may see: their own, or one shown in
// a room they are in. {id} is the session's id or @handle/label. Every
// refusal is the same 404.
func (a *API) session(w http.ResponseWriter, r *http.Request) (store.LiveSession, []store.SessionRoom, bool) {
	sess, rooms, err := a.visibleSession(r.Context(), principal(r), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			notFound(w)
		} else {
			a.fail(w, r, err)
		}
		return sess, nil, false
	}
	return sess, rooms, true
}

func (a *API) visibleSession(ctx context.Context, p *authz.Principal, ref string) (store.LiveSession, []store.SessionRoom, error) {
	var sess store.LiveSession
	var err error
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "@")
	if h, l, ok := strings.Cut(ref, "/"); ok {
		sess, err = a.st.SessionByMention(ctx, h, l)
	} else {
		sess, err = a.st.SessionByID(ctx, ref)
	}
	if err != nil {
		return sess, nil, err
	}
	rooms, err := a.st.SessionRooms(ctx, sess.ID, p.MemberID)
	if err != nil {
		return sess, nil, err
	}
	rooms = slices.DeleteFunc(rooms, func(rm store.SessionRoom) bool { return !p.AllowsRoom(rm.ID) })
	if sess.Owner.ID != p.Person() && len(rooms) == 0 {
		return sess, nil, store.ErrNotFound
	}
	return sess, rooms, nil
}

func (a *API) listSessions(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var (
		ls  []store.LiveSession
		err error
	)
	if ref := r.URL.Query().Get("room"); ref != "" {
		rm, e := a.st.RoomFor(r.Context(), ref, p.MemberID)
		if e != nil || !p.AllowsRoom(rm.ID) {
			notFound(w)
			return
		}
		ls, err = a.st.SessionsInRoom(r.Context(), rm.ID)
	} else {
		ls, err = a.st.SessionsVisibleTo(r.Context(), p.MemberID)
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if r.URL.Query().Get("online") == "1" {
		ls = slices.DeleteFunc(ls, func(l store.LiveSession) bool { return !l.Online })
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": ls})
}

func (a *API) roomSessions(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	ls, err := a.st.SessionsInRoom(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": ls})
}

func (a *API) getSession(w http.ResponseWriter, r *http.Request) {
	sess, rooms, ok := a.session(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess, "rooms": rooms})
}

// endSession removes a session: kolo mcp stopping, or its owner.
func (a *API) endSession(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if p.IsAgent() {
		notFound(w)
		return
	}
	if err := a.st.EndSession(r.Context(), r.PathValue("id"), p.MemberID); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// CallError is a refused action call: the status, code and reason the
// caller gets.
type CallError struct {
	Status       int
	Code, Reason string
}

func (e *CallError) Error() string { return e.Reason }

// CallSessionAction checks a call of a session's action and records it as
// a request, with its thread in the room: refused calls never reach the
// session. room may be empty when the session shows in exactly one room
// the caller is in. threadRoot, when set, is the message that made the
// call (a mention), and becomes the request's thread.
func (a *API) CallSessionAction(ctx context.Context, p *authz.Principal, sessionRef, roomRef, action string, args map[string]string, threadRoot *store.Message) (store.SessionRequest, error) {
	sess, rooms, err := a.visibleSession(ctx, p, sessionRef)
	if errors.Is(err, store.ErrNotFound) {
		return store.SessionRequest{}, &CallError{http.StatusNotFound, "not_found", "no such session, or it is not shown in a room you are in"}
	}
	if err != nil {
		return store.SessionRequest{}, err
	}
	if !sess.Online {
		return store.SessionRequest{}, &CallError{http.StatusConflict, "session_offline", sess.Mention + " is offline (last seen " + sess.LastSeen.UTC().Format(time.RFC3339) + ")"}
	}
	// The room the request's thread goes in.
	var rm store.Room
	switch {
	case threadRoot != nil:
		roomRef = threadRoot.RoomID
	case roomRef == "" && len(rooms) == 1:
		roomRef = rooms[0].ID
	case roomRef == "":
		return store.SessionRequest{}, &CallError{http.StatusBadRequest, "room_required", "say which room the request belongs to (room): " + sess.Mention + " shows in " + roomList(rooms)}
	}
	rm, err = a.st.RoomFor(ctx, roomRef, p.MemberID)
	if err != nil || !p.AllowsRoom(rm.ID) {
		return store.SessionRequest{}, &CallError{http.StatusNotFound, "not_found", "no such room"}
	}
	shown := slices.ContainsFunc(rooms, func(s store.SessionRoom) bool { return s.ID == rm.ID })
	if !shown && !(sess.Owner.ID == p.Person() && p.OwnerID == "") {
		return store.SessionRequest{}, &CallError{http.StatusForbidden, "not_in_room", sess.Mention + " is not shown in #" + rm.Slug + " (its repository is another, or its owner is not in the room)"}
	}
	if rm.Retired() {
		return store.SessionRequest{}, &CallError{http.StatusConflict, "room_retired", retiredMessage(rm)}
	}
	act, ok := sess.Action(action)
	if !ok {
		names := make([]string, len(sess.Actions))
		for i, x := range sess.Actions {
			names[i] = x.Name
		}
		msg := sess.Mention + " has no action " + fmt.Sprintf("%q", action)
		if len(names) > 0 {
			msg += "; it offers " + strings.Join(names, ", ")
		} else {
			msg += "; it offers none"
		}
		return store.SessionRequest{}, &CallError{http.StatusNotFound, "unknown_action", msg}
	}
	caller := sessionaction.Caller{ID: p.MemberID, Handle: p.Handle, OwnerID: p.OwnerID}
	if !sessionaction.Allowed(act.Callers, caller, sess.Owner.ID) {
		return store.SessionRequest{}, &CallError{http.StatusForbidden, "not_allowed", "@" + p.Handle + " may not call " + action + " on " + sess.Mention + ": it may be called by " + act.Callers.Describe()}
	}
	checked, err := sessionaction.CheckArgs(act.Params, args)
	if err != nil {
		return store.SessionRequest{}, &CallError{http.StatusBadRequest, "invalid_args", action + ": " + err.Error()}
	}
	q, err := a.st.CreateSessionRequest(ctx, store.NewSessionRequest{SessionID: sess.ID, RoomID: rm.ID, Action: act.Name, Kind: act.Kind,
		Args: checked, CallerID: p.MemberID, CallerLabel: p.KeyLabel, Confirm: act.Confirm})
	if err != nil {
		return q, err
	}
	thread := ""
	if threadRoot != nil {
		thread = threadRoot.ID
		if threadRoot.ThreadID != nil && *threadRoot.ThreadID != "" {
			thread = *threadRoot.ThreadID
		}
		// The call reaches the session as a request, not as a mention.
		if err := a.st.AckKeyMessage(ctx, sess.KeyID, threadRoot.ID); err != nil {
			a.log.Warn("ack action mention", "err", err)
		}
	} else {
		msg, err := a.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
			Body: requestNotice(q, sess), Notice: true}, a.cfg.Limits)
		if err != nil {
			return q, err
		}
		thread = msg.ID
	}
	q, err = a.st.SetRequestThread(ctx, q.ID, thread)
	if err != nil {
		return q, err
	}
	if threadRoot != nil && q.Status == "awaiting_approval" {
		a.requestReply(ctx, q, p)
	}
	return q, nil
}

func roomList(rs []store.SessionRoom) string {
	if len(rs) == 0 {
		return "no room you are in"
	}
	s := make([]string, len(rs))
	for i, r := range rs {
		s[i] = "#" + r.Slug
	}
	return strings.Join(s, ", ")
}

func argsText(args map[string]string) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = "`" + k + "=" + strings.ReplaceAll(args[k], "`", "'") + "`"
	}
	return strings.Join(parts, " ")
}

// requestNotice is the root of a request's thread.
func requestNotice(q store.SessionRequest, sess store.LiveSession) string {
	b := "**Action request:** `" + q.Action + "` on " + strings.TrimPrefix(sess.Mention, "@") + "'s " + harnessName(sess.Harness) + " session"
	if len(q.Args) > 0 {
		b += " with " + argsText(q.Args)
	}
	if q.Confirm {
		b += ".\n\nThis action needs its owner's approval before it runs: approve or deny it on the session's chip in the room header."
	} else {
		b += "."
	}
	return b
}

func harnessName(h string) string {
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

// requestReply posts a request's progress or result in its thread, as the
// session's owner through the session's key, or as by when it is set (the
// person who approved, or the caller). A failed reply does not undo
// anything.
func (a *API) requestReply(ctx context.Context, q store.SessionRequest, by *authz.Principal) {
	if q.ThreadID == "" {
		return
	}
	var b string
	switch q.Status {
	case "awaiting_approval":
		b = "Waiting for @" + strings.TrimPrefix(strings.Split(q.Session, "/")[0], "@") + " to approve `" + q.Action + "` (confirm action)."
	case "pending":
		b = "Approved by @" + q.ApprovedBy + ": `" + q.Action + "` goes to the session."
	case "ok", "failed", "timed_out", "refused":
		b = "**`" + q.Action + "`: " + strings.ReplaceAll(q.Status, "_", " ") + "**"
		if q.ExitCode != nil {
			b += fmt.Sprintf(" (exit %d)", *q.ExitCode)
		}
		if q.Reason != "" {
			b += ": " + q.Reason
		}
		if out := strings.TrimSpace(q.Output); out != "" {
			fence := "```"
			for strings.Contains(out, fence) {
				fence += "`"
			}
			b += "\n\n" + fence + "\n" + out + "\n" + fence
		}
	default:
		return
	}
	post := store.Post{RoomID: q.RoomID, AuthorID: q.OwnerID, KeyID: q.KeyID, KeyLabel: q.KeyLabel, Body: b, ThreadID: q.ThreadID, Notice: true}
	if by != nil {
		post.AuthorID, post.KeyID, post.KeyLabel = by.MemberID, by.KeyID, by.KeyLabel
	}
	if _, err := a.st.PostMessage(ctx, post, a.cfg.Limits); err != nil {
		a.log.Warn("session request reply", "request", q.ID, "err", err)
	}
}

type callIn struct {
	Room string            `json:"room"`
	Args map[string]string `json:"args"`
}

func (a *API) writeCallError(w http.ResponseWriter, r *http.Request, err error) {
	var ce *CallError
	if errors.As(err, &ce) {
		writeErr(w, ce.Status, ce.Code, ce.Reason)
		return
	}
	a.fail(w, r, err)
}

// callAction is POST /api/v1/sessions/{id}/actions/{name}.
func (a *API) callAction(w http.ResponseWriter, r *http.Request) {
	var in callIn
	if !decodeOptional(w, r, &in) {
		return
	}
	a.expireRequests(r.Context())
	q, err := a.CallSessionAction(r.Context(), principal(r), r.PathValue("id"), in.Room, r.PathValue("name"), in.Args, nil)
	if err != nil {
		a.writeCallError(w, r, err)
		return
	}
	if principal(r).IsKey() {
		a.audit(r, "session.action", q.RoomID, q.ID)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"request": q})
}

// sessionRequests lists a session's requests: the session's own key gets
// those waiting for it (?status=pending), its owner every recent one.
func (a *API) sessionRequests(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	sess, _, ok := a.session(w, r)
	if !ok {
		return
	}
	if sess.Owner.ID != p.MemberID {
		notFound(w)
		return
	}
	a.expireRequests(r.Context())
	var st []string
	if s := r.URL.Query().Get("status"); s != "" {
		st = strings.Split(s, ",")
	}
	qs, err := a.st.SessionRequests(r.Context(), sess.ID, st...)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if p.KeyID != sess.KeyID {
		qs = slices.DeleteFunc(qs, func(q store.SessionRequest) bool { return !p.AllowsRoom(q.RoomID) })
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": qs})
}

// request loads a request the caller may see: its caller, the session's
// owner, or a member of its room.
func (a *API) request(w http.ResponseWriter, r *http.Request) (store.SessionRequest, bool) {
	p := principal(r)
	q, err := a.st.SessionRequestByID(r.Context(), r.PathValue("id"))
	if err != nil {
		notFound(w)
		return q, false
	}
	// A key limited to some rooms sees the requests of those only (0252),
	// but a session's own key all of its session's.
	if (q.OwnerID == p.MemberID || q.Caller.ID == p.MemberID) && (p.AllowsRoom(q.RoomID) || p.KeyID == q.KeyID) {
		return q, true
	}
	if _, ok := a.roomByID(w, r, q.RoomID); !ok {
		return q, false
	}
	return q, true
}

func (a *API) getSessionRequest(w http.ResponseWriter, r *http.Request) {
	a.expireRequests(r.Context())
	q, ok := a.request(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"request": q})
}

// claimSessionRequest: the session takes a pending request.
func (a *API) claimSessionRequest(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.IsKey() {
		notFound(w)
		return
	}
	q, err := a.st.ClaimSessionRequest(r.Context(), r.PathValue("id"), p.KeyID)
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "not_pending", "the request is not waiting for the session (it awaits approval, was taken, or finished)")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"request": q})
}

type resultIn struct {
	Status   string `json:"status"`
	Reason   string `json:"reason"`
	Output   string `json:"output"`
	ExitCode *int   `json:"exit_code"`
}

// finishSessionRequest: the session reports how a request ended. The
// result is posted in the request's thread.
func (a *API) finishSessionRequest(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.IsKey() {
		notFound(w)
		return
	}
	var in resultIn
	if !decode(w, r, &in) {
		return
	}
	switch in.Status {
	case "ok", "failed", "refused", "timed_out":
	default:
		bad(w, "status is ok, failed, refused or timed_out")
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(in.Reason) > 500 || strings.ContainsAny(in.Reason, "\r\n") {
		bad(w, "reason is one line of at most 500 characters")
		return
	}
	in.Output = tail(in.Output, MaxResultOutput)
	q, err := a.st.FinishSessionRequest(r.Context(), r.PathValue("id"), p.KeyID, store.RequestResult{Status: in.Status, Reason: in.Reason, Output: in.Output, ExitCode: in.ExitCode})
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "finished", "the request already finished, or still awaits approval")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.requestReply(r.Context(), q, nil)
	writeJSON(w, http.StatusOK, map[string]any{"request": q})
}

// tail keeps the last n characters of s, on a line boundary when it can.
func tail(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)
	t := string(rs[len(rs)-n:])
	if i := strings.IndexByte(t, '\n'); i >= 0 && i < 200 {
		t = t[i+1:]
	}
	return "…\n" + t
}

// DecideSessionRequest approves or denies a confirm action's request. Only
// the session's owner, signed in with a browser, may: neither an API key
// (the session itself holds one) nor an agent can approve.
func (a *API) DecideSessionRequest(ctx context.Context, p *authz.Principal, id string, approve bool) (store.SessionRequest, error) {
	if p.IsKey() || p.IsAgent() {
		return store.SessionRequest{}, &CallError{http.StatusForbidden, "session_required", "only the session's owner, signed in to Agora in a browser, can approve or deny"}
	}
	q, err := a.st.DecideSessionRequest(ctx, id, p.MemberID, approve)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return q, &CallError{http.StatusNotFound, "not_found", "not found"}
	case errors.Is(err, store.ErrNotSessionOwner):
		return q, &CallError{http.StatusForbidden, "forbidden", "only the session's owner can approve or deny its requests"}
	case errors.Is(err, store.ErrConflict):
		return q, &CallError{http.StatusConflict, "not_awaiting_approval", "the request is not waiting for approval"}
	case err != nil:
		return q, err
	}
	a.requestReply(ctx, q, p)
	return q, nil
}

func (a *API) decide(w http.ResponseWriter, r *http.Request, approve bool) {
	q, err := a.DecideSessionRequest(r.Context(), principal(r), r.PathValue("id"), approve)
	if err != nil {
		a.writeCallError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"request": q})
}

func (a *API) approveSessionRequest(w http.ResponseWriter, r *http.Request) { a.decide(w, r, true) }
func (a *API) denySessionRequest(w http.ResponseWriter, r *http.Request)    { a.decide(w, r, false) }

// mentionAction turns "@handle/label action k=v" at the start of a
// message into an action request when @handle/label is a live session
// shown in the room that offers that action. A message of that shape
// naming no such action stays an ordinary mention. It returns the request
// or the refusal for the poster.
func (a *API) mentionAction(ctx context.Context, p *authz.Principal, msg store.Message) (*store.SessionRequest, string) {
	call, ok, perr := sessionaction.ParseMention(msg.Body)
	if !ok {
		return nil, ""
	}
	sess, err := a.st.SessionByMention(ctx, call.Handle, call.Label)
	if err != nil || !sess.Online {
		return nil, ""
	}
	if _, offered := sess.Action(call.Action); !offered {
		return nil, ""
	}
	refuse := func(reason string) (*store.SessionRequest, string) {
		thread := msg.ID
		if msg.ThreadID != nil && *msg.ThreadID != "" {
			thread = *msg.ThreadID
		}
		if err := a.st.AckKeyMessage(ctx, sess.KeyID, msg.ID); err != nil {
			a.log.Warn("ack refused action mention", "err", err)
		}
		if _, err := a.st.PostMessage(ctx, store.Post{RoomID: msg.RoomID, AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel,
			Body: "**Action refused:** " + reason, ThreadID: thread, Notice: true}, a.cfg.Limits); err != nil {
			a.log.Warn("action refusal notice", "err", err)
		}
		return nil, reason
	}
	if perr != nil {
		return refuse(call.Action + ": " + perr.Error())
	}
	m := msg
	q, err := a.CallSessionAction(ctx, p, sess.ID, "", call.Action, call.Args, &m)
	if err != nil {
		var ce *CallError
		if errors.As(err, &ce) {
			return refuse(ce.Reason)
		}
		a.log.Warn("action mention", "err", err)
		return nil, ""
	}
	return &q, ""
}
