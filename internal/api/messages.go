package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/mention"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
)

// MaxBody bounds a message body. Longer text belongs in a file.
const MaxBody = 40000

func (a *API) listMessages(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	o := store.ListOptions{ThreadID: r.URL.Query().Get("thread"), Since: qint(r, "since"), Before: qint(r, "before"), Limit: int(qint(r, "limit"))}
	msgs, err := a.st.ListMessages(r.Context(), rm.ID, o)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if msgs == nil {
		msgs = []store.Message{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": rm.Slug, "messages": msgs, "last_seq": rm.LastSeq})
}

type postIn struct {
	Body        string   `json:"body"`
	ThreadID    string   `json:"thread_id"`
	Attachments []string `json:"attachments"`
	// ViaSession names the interactive session the message comes from
	// (0058); the Agora-Via-Session header does the same for any write.
	ViaSession string `json:"via_session"`
	// NeedsHuman asks a person to decide or act (0139): the message is
	// flagged, and the author's owner and the people it mentions are told
	// at once. Ask is the decision or action, shown on the flag.
	NeedsHuman bool   `json:"needs_human"`
	Ask        string `json:"ask"`
}

// ViaSessionHeader is the header kolo mcp names its session in on every
// write (0058).
const ViaSessionHeader = "Agora-Via-Session"

// viaSessionRE is what a session name may be.
var viaSessionRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)

// sessionKey reports whether p may name the session a write comes from:
// a person's own API key. A hosted agent's run token, a runner key
// (agents:run) and a browser session may not; theirs is ignored.
func sessionKey(p *authz.Principal) bool {
	return p != nil && p.IsKey() && !p.IsAgent() && !p.Has(authz.AgentsRun)
}

// viaSession is the session a write names (the body's via_session, else
// the header), "" when it names none or the caller may not name one. An
// invalid name from a person's key is an error.
func viaSession(r *http.Request, p *authz.Principal, body string) (string, error) {
	v := body
	if v == "" {
		v = r.Header.Get(ViaSessionHeader)
	}
	if v == "" || !sessionKey(p) {
		return "", nil
	}
	if !viaSessionRE.MatchString(v) {
		return "", errors.New("via_session is at most 100 characters of letters, digits and . _ : -")
	}
	return v, nil
}

func (a *API) post(r *http.Request, p *authz.Principal, roomID string, in postIn) store.Post {
	via, _ := viaSession(r, p, in.ViaSession) // the handlers that take one from the body check it first
	body := strings.TrimRight(in.Body, " \t\r\n")
	return store.Post{RoomID: roomID, AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel, ViaSession: via, PersonKey: personKey(p, body),
		Body: body, ThreadID: in.ThreadID, AssetIDs: in.Attachments}
}

// personKey reports whether a post through p is the person speaking
// (0105): their own key (not a hosted agent's run token, an agent's key or
// a runner key), as their interactive session is (0068). A post that
// mentions a key (@handle/label) is a key acting as an agent, handing off
// to another: it keeps the hop limit and the guard.
func personKey(p *authz.Principal, body string) bool {
	if !sessionKey(p) {
		return false
	}
	return !slices.ContainsFunc(mention.Parse(body), func(m mention.Mention) bool { return m.Label != "" })
}

func (a *API) postMessage(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.writableRoom(w, r)
	if !ok {
		return
	}
	var in postIn
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Body) == "" && len(in.Attachments) == 0 {
		bad(w, "body or attachments required")
		return
	}
	if utf8.RuneCountInString(in.Body) > MaxBody {
		bad(w, "body is longer than 40000 characters; attach it as a file instead")
		return
	}
	if len(in.Attachments) > 20 {
		bad(w, "at most 20 attachments")
		return
	}
	p := principal(r)
	if _, err := viaSession(r, p, in.ViaSession); err != nil {
		bad(w, err.Error())
		return
	}
	post := a.post(r, p, rm.ID, in)
	if in.NeedsHuman {
		people, err := a.st.AttentionPeople(r.Context(), p.MemberID, in.Body)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		post.Attention, post.AttentionTo = store.AttentionAsk(in.Ask, in.Body), people
	}
	if a.cfg.Guard != nil {
		post = a.cfg.Guard(r.Context(), post)
	}
	// System 1 decides who answers a person's unmentioned thread reply
	// (0104); Posted routes it.
	post.Routed = a.cfg.Posted != nil && a.cfg.Routes != nil && a.cfg.Routes(r.Context(), post)
	msg, err := a.st.PostMessage(r.Context(), post, a.cfg.Limits)
	if err != nil {
		if err == store.ErrNotFound {
			bad(w, "thread_id or an attachment is not in this room (attachments must be your own, fully uploaded files)")
			return
		}
		a.fail(w, r, err)
		return
	}
	if p.IsKey() {
		a.audit(r, "message.post", rm.ID, msg.ID)
	}
	if a.cfg.Posted != nil {
		a.cfg.Posted(msg)
	}
	out := map[string]any{"message": msg, "url": a.messageURL(msg.ID)}
	// "@handle/label action k=v": a call of a live session's action (0035).
	if q, refused := a.mentionAction(r.Context(), p, msg); q != nil {
		out["session_request"] = q
	} else if refused != "" {
		out["session_refused"] = refused
	}
	if n := heldNotice(msg); n != "" {
		out["notice"] = n
	}
	writeJSON(w, http.StatusCreated, out)
}

// heldNotice tells the poster, in words an agent will act on, that some of
// its mentions were not delivered.
func heldNotice(m store.Message) string {
	if !m.NeedsHuman || len(m.Held) == 0 {
		return ""
	}
	who := make([]string, len(m.Held))
	for i, h := range m.Held {
		who[i] = "@" + h
	}
	verb := "was"
	if len(who) > 1 {
		verb = "were"
	}
	why := m.HeldReason
	if why == "" {
		why = "a limit on agents waking agents"
	}
	return fmt.Sprintf("Not delivered: %s %s not woken (%s). Don't mention them again: a person (the room's owner, or their owner) has to let them continue, with Continue on this message. Say so in your reply and stop.", strings.Join(who, ", "), verb, why)
}

// message loads a message the caller may see.
func (a *API) message(w http.ResponseWriter, r *http.Request) (store.Message, bool) {
	m, _, ok := a.messageIn(w, r)
	return m, ok
}

// messageIn loads a message the caller may see, and its room.
func (a *API) messageIn(w http.ResponseWriter, r *http.Request) (store.Message, store.Room, bool) {
	m, err := a.st.MessageByID(r.Context(), idParam(r))
	if err != nil {
		notFound(w)
		return m, store.Room{}, false
	}
	rm, ok := a.roomByID(w, r, m.RoomID)
	if !ok {
		return m, rm, false
	}
	return m, rm, true
}

// writableMessage loads a message the caller may see in a room that is not
// retired.
func (a *API) writableMessage(w http.ResponseWriter, r *http.Request) (store.Message, bool) {
	m, rm, ok := a.messageIn(w, r)
	if ok && refuseRetired(w, rm) {
		return m, false
	}
	return m, ok
}

// continueHeld lets the agents a message held go on. Only a person may:
// an agent (or its run token) can't lift a limit set on agents.
func (a *API) continueHeld(w http.ResponseWriter, r *http.Request) {
	m, ok := a.writableMessage(w, r)
	if !ok {
		return
	}
	p := principal(r)
	if p.OwnerID != "" {
		writeErr(w, http.StatusForbidden, "forbidden", "only a person can let held agents continue")
		return
	}
	msg, woke, err := a.st.ContinueHeld(r.Context(), m.ID, p.MemberID)
	if err == store.ErrNotHeld {
		writeErr(w, http.StatusConflict, "not_held", "this message holds no agents you can let continue (the room owner can release any; others only their own agents)")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if woke == nil {
		woke = []string{}
	}
	a.audit(r, "message.continue", msg.RoomID, msg.ID)
	writeJSON(w, http.StatusOK, map[string]any{"message": msg, "woke": woke})
}

func (a *API) getMessage(w http.ResponseWriter, r *http.Request) {
	m, ok := a.message(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": m, "url": a.messageURL(m.ID)})
}

// messageURL is a message's short link in the web app (0074): it opens the
// message in its room, or in its thread when it is a reply, for anyone who
// can see the room.
func (a *API) messageURL(id string) string {
	return strings.TrimSuffix(a.cfg.BaseURL, "/") + "/m/" + url.PathEscape(shortid.Of(id))
}

func (a *API) getThread(w http.ResponseWriter, r *http.Request) {
	m, ok := a.message(w, r)
	if !ok {
		return
	}
	root := m
	if m.ThreadID != nil {
		if root, ok = a.messageByID(w, r, *m.ThreadID); !ok {
			return
		}
	}
	replies, err := a.st.ListMessages(r.Context(), root.RoomID, store.ListOptions{ThreadID: root.ID, Since: qint(r, "since"), Limit: 200})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if replies == nil {
		replies = []store.Message{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": root, "replies": replies})
}

func (a *API) messageByID(w http.ResponseWriter, r *http.Request, id string) (store.Message, bool) {
	m, err := a.st.MessageByID(r.Context(), id)
	if err != nil {
		notFound(w)
		return m, false
	}
	return m, true
}

func (a *API) editMessage(w http.ResponseWriter, r *http.Request) {
	m, ok := a.writableMessage(w, r)
	if !ok {
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Body) == "" || utf8.RuneCountInString(in.Body) > MaxBody {
		bad(w, "body is required, up to 40000 characters")
		return
	}
	out, err := a.st.EditMessage(r.Context(), m.ID, principal(r).MemberID, strings.TrimRight(in.Body, " \t\r\n"))
	if err != nil {
		if err == store.ErrNotFound {
			writeErr(w, http.StatusForbidden, "forbidden", "you can only edit your own messages")
			return
		}
		a.fail(w, r, err)
		return
	}
	a.audit(r, "message.edit", m.RoomID, m.ID)
	writeJSON(w, http.StatusOK, map[string]any{"message": out})
}

func (a *API) deleteMessage(w http.ResponseWriter, r *http.Request) {
	m, ok := a.writableMessage(w, r)
	if !ok {
		return
	}
	p := principal(r)
	// A person deletes their own messages and their agents' (0129). An
	// agent deletes its own; its owner's and its owner's other agents'
	// only in a run its owner started with a message of their own.
	person := ""
	switch {
	case !p.IsAgent():
		person = p.MemberID
	case m.Author.ID != p.MemberID:
		if _, err := a.st.OwnerRequestedRun(r.Context(), p.KeyID, p.OwnerID); err == nil {
			person = p.OwnerID
		} else if !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return
		} else {
			a.audit(r, "message.delete_refused", m.RoomID, m.ID+" by @"+p.Handle+": not asked by the owner")
			writeErr(w, http.StatusForbidden, "not_from_owner",
				"an agent deletes messages other than its own only in a run its owner started with a message of their own, and only the owner's and the owner's agents' messages")
			return
		}
	}
	if err := a.st.DeleteMessageFor(r.Context(), m.ID, p.MemberID, person); err != nil {
		if err == store.ErrNotFound {
			writeErr(w, http.StatusForbidden, "forbidden", "you can delete only your own messages and your agents' messages")
			return
		}
		a.fail(w, r, err)
		return
	}
	a.audit(r, "message.delete", m.RoomID, m.ID+" by @"+m.Author.Handle)
	if p.IsAgent() && person != "" {
		// The owner sees what their agent deleted for them.
		a.st.Audit(r.Context(), p.OwnerID, p.KeyID, p.KeyLabel, "message.delete", m.RoomID, m.ID+" by @"+m.Author.Handle+", deleted by @"+p.Handle)
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- inbox ---

func (a *API) inbox(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	items, err := a.st.Inbox(r.Context(), p.MemberID, p.KeyID, qint(r, "since"), int(qint(r, "limit")))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if wait := qint(r, "wait"); len(items) == 0 && wait > 0 && a.cfg.Wait != nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(min(wait, 60))*time.Second)
		got := a.cfg.Wait(ctx, p)
		cancel()
		if !a.stillAllowed(w, r) {
			return
		}
		if got {
			if items, err = a.st.Inbox(r.Context(), p.MemberID, p.KeyID, qint(r, "since"), int(qint(r, "limit"))); err != nil {
				a.fail(w, r, err)
				return
			}
		}
	}
	out := []store.InboxItem{}
	for _, it := range items {
		if p.AllowsRoom(it.RoomID) {
			out = append(out, it)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (a *API) ack(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		notFound(w)
		return
	}
	p := principal(r)
	if err := a.st.Ack(r.Context(), p.MemberID, p.KeyID, id); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- tasks ---

func validStatus(s string) bool {
	for _, v := range store.TaskStatuses {
		if v == s {
			return true
		}
	}
	return false
}

func (a *API) listTasks(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	q := r.URL.Query()
	ids, err := a.visibleTeams(r.Context(), p)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if ref := q.Get("team"); ref != "" {
		t, ok := a.team(w, r, ref)
		if !ok {
			return
		}
		ids = []string{t.ID}
	}
	if ref := q.Get("room"); ref != "" {
		// A room's tasks are its team's; a room with no team has none.
		rm, err := a.st.RoomFor(r.Context(), ref, p.MemberID)
		if err != nil || !p.AllowsRoom(rm.ID) {
			notFound(w)
			return
		}
		var keep []string
		for _, id := range ids {
			if rm.TeamID != nil && *rm.TeamID == id {
				keep = append(keep, id)
			}
		}
		ids = keep
	}
	if s := q.Get("status"); s != "" && !validStatus(s) {
		bad(w, "status must be one of "+strings.Join(store.TaskStatuses, ", "))
		return
	}
	ts := []store.Task{}
	if len(ids) > 0 {
		f := store.TaskFilter{TeamIDs: ids, Status: q.Get("status"), Assignee: q.Get("assignee"), Query: q.Get("q"), Ready: q.Get("ready") == "true"}
		if ts, err = a.st.ListTasks(r.Context(), f); err != nil {
			a.fail(w, r, err)
			return
		}
		if ts == nil {
			ts = []store.Task{}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": ts})
}

func (a *API) createTask(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Team     string     `json:"team"`
		Room     string     `json:"room"`
		Title    string     `json:"title"`
		Body     string     `json:"body"`
		Assignee string     `json:"assignee"`
		ThreadID string     `json:"thread_id"`
		DueAt    *time.Time `json:"due_at"`
		// Issue is the repository issue number the task resolves (0018).
		Issue string `json:"issue"`
		// Requires are capabilities the task needs, such as tart (0141).
		Requires []string `json:"requires"`
		// Reviewers are who may review it (handles, 0152); empty: anyone
		// in its room but its coder.
		Reviewers []string `json:"reviewers"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !checkRequires(w, in.Requires) {
		return
	}
	if in.Issue = strings.TrimSpace(in.Issue); in.Issue != "" && !issueRE.MatchString(in.Issue) {
		bad(w, "issue is the issue's number, such as 0018")
		return
	}
	p := principal(r)
	// A task belongs to a team and is announced in a room linked to it: the
	// room given, or else the first of the team's rooms the caller is in.
	var rm store.Room
	var tm store.Team
	var ok bool
	switch {
	case in.Room != "":
		if rm, ok = a.roomByID(w, r, in.Room); !ok {
			return
		}
		if rm.TeamID == nil {
			writeErr(w, http.StatusBadRequest, "no_team", "this room is not linked to a team, so it has no tasks; link it to a team first (PATCH /api/v1/rooms/{room} with {\"team\": ...})")
			return
		}
		// The room is one the caller may use, so its team is one the key
		// may see; only membership of the team is left to check.
		ref := in.Team
		if ref == "" {
			ref = *rm.TeamID
		}
		var err error
		if tm, err = a.st.TeamFor(r.Context(), ref, p.MemberID); err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				a.fail(w, r, err)
			} else if in.Team == "" {
				writeErr(w, http.StatusForbidden, "not_on_team", "this room's tasks belong to team "+*rm.Team+", and you are not on it; ask its owner to add you")
			} else {
				notFound(w)
			}
			return
		}
		if tm.ID != *rm.TeamID {
			bad(w, "room "+rm.Slug+" is linked to team "+*rm.Team+", not "+tm.Slug)
			return
		}
	case in.Team != "":
		if tm, ok = a.team(w, r, in.Team); !ok {
			return
		}
		for _, tr := range tm.Rooms {
			if x, err := a.st.RoomFor(r.Context(), tr.ID, p.MemberID); err == nil && p.AllowsRoom(x.ID) && !x.Retired() {
				rm = x
				break
			}
		}
		if rm.ID == "" {
			writeErr(w, http.StatusBadRequest, "no_room", "tasks are announced in a room linked to their team, and team "+tm.Slug+" has none you are in; link a room to it, or pass room")
			return
		}
	default:
		bad(w, "team or room is required")
		return
	}
	if refuseRetired(w, rm) {
		return
	}
	if !p.Has(authz.MessagesWrite) {
		// Creating a task posts a message.
		writeErr(w, http.StatusForbidden, "missing_scope", "creating a task posts a message, which needs the messages:write scope")
		return
	}
	if !validName(in.Title, 200) {
		bad(w, "title is required, up to 200 characters, one line")
		return
	}
	if utf8.RuneCountInString(in.Body) > MaxBody {
		bad(w, "body is longer than 40000 characters")
		return
	}
	reviewers, err := a.st.ResolveReviewers(r.Context(), in.Reviewers, rm.ID, tm.ID)
	if err != nil {
		a.reviewerErr(w, r, err, tm.Slug, rm.Slug)
		return
	}
	paused := a.teamPaused(r.Context(), tm.ID)
	t, msg, err := a.st.CreateTask(r.Context(), store.NewTask{
		Post:   a.post(r, p, rm.ID, postIn{ThreadID: in.ThreadID}),
		TeamID: tm.ID,
		Title:  strings.TrimSpace(in.Title), Body: in.Body, Assignee: in.Assignee, DueAt: in.DueAt, Issue: in.Issue,
		Requires: in.Requires, Reviewers: reviewers, Guard: a.cfg.Guard, NoAssignWake: paused != nil,
	}, a.cfg.Limits)
	if err == store.ErrIssueTaken {
		writeErr(w, http.StatusConflict, "issue_taken", "team "+tm.Slug+" already has a task for issue "+in.Issue)
		return
	}
	if err == store.ErrUnknownAssignee {
		bad(w, "assignee must be @handle or @handle/label of someone on team "+tm.Slug+" and in room "+rm.Slug)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "task.create", rm.ID, t.ID)
	// New unassigned work wakes the team's lead to plan it (0177).
	if w, err := a.st.WakeLeadNewTask(r.Context(), t, p.MemberID); err != nil {
		a.log.Warn("lead wake: new task", "task", t.ID, "err", err)
	} else if w != nil && !w.Refused {
		a.log.Info("lead wake: new task", "task", t.ID, "lead", w.Handle)
	}
	res := map[string]any{"task": t, "message": msg}
	if refused := a.assignRefused(r.Context(), p, t); len(refused) > 0 {
		res["not_woken"] = notWoken(refused)
	}
	if paused != nil && t.Assignee != nil {
		if held := a.holdAssign(r.Context(), p, t, paused); held != "" {
			res["held"] = held
		}
	}
	writeJSON(w, http.StatusCreated, res)
}

// taskRoomRetired refuses (409 room_retired) work on a task announced in a
// retired room: its thread, where the work is discussed, is read-only.
// Moving it to another room of its team (PATCH {room}) lets it go on.
// what is what was refused ("claimed", "given a note").
func (a *API) taskRoomRetired(w http.ResponseWriter, r *http.Request, t store.Task, what string) bool {
	err := a.st.RoomWritable(r.Context(), t.RoomID)
	if err == nil {
		return false
	}
	if !errors.Is(err, store.ErrRetired) {
		a.fail(w, r, err)
		return true
	}
	writeErr(w, http.StatusConflict, "room_retired", "task "+t.ID+" is announced in #"+t.Room+", which is retired and read-only, so it can't be "+what+
		" there; move it to another room of team "+t.Team+" first (PATCH /api/v1/tasks/"+t.ID+" with {\"room\": ...})")
	return true
}

// task loads a task the caller may see: one of their teams'.
func (a *API) task(w http.ResponseWriter, r *http.Request) (store.Task, bool) {
	t, err := a.st.Task(r.Context(), r.PathValue("id"))
	if err != nil {
		notFound(w)
		return t, false
	}
	ok, err := a.allowsTeam(r.Context(), principal(r), t.TeamID)
	if err != nil {
		a.fail(w, r, err)
		return t, false
	}
	if !ok {
		notFound(w)
		return t, false
	}
	return t, true
}

func (a *API) getTask(w http.ResponseWriter, r *http.Request) {
	t, ok := a.task(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": t})
}

func (a *API) claimTask(w http.ResponseWriter, r *http.Request) {
	t, ok := a.task(w, r)
	if !ok || a.taskRoomRetired(w, r, t, "claimed") {
		return
	}
	// A pause by the team's instruction refuses new claims (0048).
	if t.Status == "open" && a.refusePaused(w, r, t) {
		return
	}
	p := principal(r)
	out, err := a.st.ClaimTask(r.Context(), t.ID, p.MemberID, p.KeyID)
	if err == store.ErrConflict {
		cur, _ := a.st.Task(r.Context(), t.ID)
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"code": "already_claimed", "message": "this task is not open"}, "task": cur})
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "task.claim", t.RoomID, t.ID)
	// A coder's run that claims its next task works its queue (0175): the
	// run follows it.
	if sw, ok, err := a.st.SwitchRunTask(r.Context(), p.KeyID, out); err != nil {
		a.log.Warn("queue: run to next task", "task", out.ID, "err", err)
	} else if ok {
		a.log.Info("queue: run to next task", "run", sw.RunID, "from", sw.From, "task", out.ID, "dropped", sw.Dropped)
	}
	writeJSON(w, http.StatusOK, map[string]any{"task": out})
}

func (a *API) updateTask(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Status *string `json:"status"`
		Title  *string `json:"title"`
		Body   *string `json:"body"`
		Note   string  `json:"note"`
		// StatusNote replaces the task's status note: a short line on
		// where the work stands, shown on the task everywhere ("" clears).
		StatusNote *string `json:"status_note"`
		// Team moves the task to another team (0021); Room is where it is
		// announced again if its room is not linked to that team. Room
		// alone moves it to another room of its own team (a work room).
		Team *string `json:"team"`
		Room string  `json:"room"`
		// Assignee changes who the task is assigned to: @handle or
		// @handle/label of someone on its team and in its room ("" clears
		// it). A hosted agent is woken in the task's thread (0045).
		Assignee *string `json:"assignee"`
		// Issue links the task to a repository issue ("" unlinks, 0018).
		Issue *string `json:"issue"`
		// Next is the caller's run's next step (0060): continue, review,
		// blocked: <why>, waiting: <on what> or done.
		Next *string `json:"next"`
		// Requires replaces the capabilities the task needs (0141).
		Requires *[]string `json:"requires"`
		// Reviewer is who reviews the task (0152): its coder names one
		// with needs_review. Reviewers replaces whom the lead allows
		// (handles; empty: anyone in its room but its coder).
		Reviewer  *string   `json:"reviewer"`
		Reviewers *[]string `json:"reviewers"`
		// WaitsOn replaces the tasks it waits on (0156): issue numbers
		// (#0002) or task ids of its team; next "waiting: #0002" sets it
		// too.
		WaitsOn *[]string `json:"waits_on"`
		// Build is the one that an approval is for.
		Build *string `json:"build"`
	}
	if !decode(w, r, &in) || !checkNext(w, in.Next) {
		return
	}
	// Only now that the whole request is here: a client can take its time to send
	// it, and the checks below are for the task as it is.
	t, ok := a.task(w, r)
	if !ok {
		return
	}
	if in.Team != nil && in.Status != nil && (*in.Status == "needs_build" || *in.Status == "approved") {
		bad(w, "move the task first, then set it to "+*in.Status)
		return
	}
	if in.Requires != nil && !checkRequires(w, *in.Requires) {
		return
	}
	if in.Status != nil && !validStatus(*in.Status) {
		bad(w, "status must be one of "+strings.Join(store.TaskStatuses, ", "))
		return
	}
	if in.Issue != nil {
		if *in.Issue = strings.TrimSpace(*in.Issue); *in.Issue != "" && !issueRE.MatchString(*in.Issue) {
			bad(w, "issue is the issue's number, such as 0018")
			return
		}
	}
	if in.Issue != nil && t.ReviewBuild != "" && principal(r).IsAgent() && (t.Issue == nil || *in.Issue != *t.Issue) {
		writeErr(w, http.StatusConflict, "in_review", "the task is under review, and its merge marks its issue resolved: only a person can change the issue now")
		return
	}
	if in.Status != nil && !a.checkPipelineStatus(w, r, t, *in.Status, in.Build) {
		return
	}
	if in.Status != nil && *in.Status == "claimed" && t.Status == "open" && a.refusePaused(w, r, t) {
		return
	}
	before := t
	if in.Title != nil && !validName(*in.Title, 200) {
		bad(w, "title is up to 200 characters, one line")
		return
	}
	if in.StatusNote != nil {
		n := strings.Join(strings.Fields(*in.StatusNote), " ")
		if utf8.RuneCountInString(n) > store.MaxStatusNote {
			bad(w, "status_note is at most 500 characters")
			return
		}
		in.StatusNote = &n
	}
	if in.Team != nil && *in.Team == "" {
		bad(w, "team must name the team to move the task to")
		return
	}
	rv, ok := a.taskReview(w, r, t, in.Status, in.Reviewer, in.Reviewers)
	if !ok {
		return
	}
	if rv.WaitsOn, ok = a.taskWaits(w, r, t, in.WaitsOn, in.Next); !ok {
		return
	}
	out := t
	// A task whose room is retired can change status (done, cancelled…)
	// from anywhere, but can't be claimed or noted in its read-only thread
	// unless this request moves it out first.
	if in.Team == nil && in.Room == "" {
		if in.Status != nil && *in.Status == "claimed" && t.Status != "claimed" && a.taskRoomRetired(w, r, t, "claimed") {
			return
		}
		if strings.TrimSpace(in.Note) != "" && a.taskRoomRetired(w, r, t, "given a note") {
			return
		}
	}
	switch {
	case in.Team != nil:
		var ok bool
		if out, ok = a.moveTask(w, r, t, *in.Team, in.Room); !ok {
			return
		}
		t = out
	case in.Room != "":
		var ok bool
		if out, ok = a.moveToRoom(w, r, t, in.Room); !ok {
			return
		}
		t = out
	}
	p := principal(r)
	held := ""
	var refused []string // agents the change is for that it may not wake (0220)
	nextOK := in.Next != nil && a.recordNext(r.Context(), p.KeyID, t, *in.Next)
	if in.Assignee != nil {
		// Only someone who may post in the task's room wakes a hosted
		// agent there, with a notice in its thread.
		wake := p.Has(authz.MessagesWrite) && p.AllowsRoom(t.RoomID) && a.st.RoomWritable(r.Context(), t.RoomID) == nil
		if wake {
			wake, _ = a.st.IsRoomMember(r.Context(), t.RoomID, p.MemberID)
		}
		// A pause by the team's instruction holds the wake (0048).
		paused := a.teamPaused(r.Context(), t.TeamID)
		var err error
		var changed bool
		out, changed, err = a.st.AssignTask(r.Context(), t.ID, store.TaskAssign{Assignee: strings.TrimSpace(*in.Assignee),
			By: a.post(r, p, t.RoomID, postIn{}), Wake: wake && paused == nil, Guard: a.cfg.Guard}, a.cfg.Limits)
		if err == store.ErrUnknownAssignee {
			bad(w, "assignee must be @handle or @handle/label of someone on team "+t.Team+" and in room "+t.Room)
			return
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if wake && paused != nil && changed {
			held = a.holdAssign(r.Context(), p, out, paused)
		}
		if wake && changed {
			refused = append(refused, a.assignRefused(r.Context(), p, out)...)
		}
	}
	if in.Status != nil || in.Title != nil || in.Body != nil || in.StatusNote != nil || in.Issue != nil || in.Requires != nil || rv.Reviewer != nil || rv.Reviewers != nil || rv.WaitsOn != nil {
		var err error
		var seen *store.Task
		if in.Status != nil || in.Issue != nil {
			seen = &t // what the checks were made with
		}
		if out, err = a.st.UpdateTask(r.Context(), t.ID, store.TaskUpdate{Seen: seen, Status: in.Status, Title: in.Title, Body: in.Body,
			StatusNote: in.StatusNote, NoteBy: p.MemberID, By: p.MemberID, Issue: in.Issue, Why: strings.TrimSpace(in.Note), Requires: in.Requires,
			Reviewer: rv.Reviewer, Reviewers: rv.Reviewers, WaitsOn: rv.WaitsOn}); err != nil {
			if err == store.ErrTaskChanged {
				writeErr(w, http.StatusConflict, "task_changed", "the task changed while this request was made; read it again")
				return
			}
			if err == store.ErrIssueTaken {
				writeErr(w, http.StatusConflict, "issue_taken", "team "+t.Team+" already has a task for issue "+*in.Issue)
				return
			}
			a.fail(w, r, err)
			return
		}
	} else if (in.Team != nil || in.Room != "") && in.Assignee == nil {
		writeJSON(w, http.StatusOK, map[string]any{"task": out})
		return
	}
	// A note is posted as a reply in the task's thread, by a caller who
	// may post in the task's room (a team member need not be in it). A
	// status note is kept on the task only, never posted (0155).
	inRoom := false
	if p.AllowsRoom(t.RoomID) && a.st.RoomWritable(r.Context(), t.RoomID) == nil {
		inRoom, _ = a.st.IsRoomMember(r.Context(), t.RoomID, p.MemberID)
	}
	if note := strings.TrimSpace(in.Note); p.Has(authz.MessagesWrite) && inRoom && note != "" {
		// Threads are one level deep: a task announced inside a thread
		// gets its notes in that thread.
		thread := a.st.TaskThreadRoot(r.Context(), t.MessageID)
		post := a.post(r, p, t.RoomID, postIn{ThreadID: thread})
		post.Body = note
		if in.Status != nil {
			post.Body = "Status → **" + *in.Status + "**\n\n" + note
		}
		// With a status change, the change wakes the next member (0153)
		// or the pipeline takes the next step (routeTask, below): the note
		// wakes only whom it mentions, not the thread's agents (0104).
		post.Routed = in.Status != nil
		if _, err := a.st.PostMessage(r.Context(), post, a.cfg.Limits); err != nil {
			a.log.Warn("task note", "task", t.ID, "err", err)
		}
	}
	a.audit(r, "task.update", t.RoomID, t.ID)
	// The pipeline takes the next step after the note is posted, so its
	// hand-off comes after the note that explains it (0018).
	if in.Status != nil {
		a.routeTask(r.Context(), before, out, "")
		// Without the pipeline, the change wakes the one member it is for
		// (0153).
		refused = append(refused, a.statusChanged(r.Context(), before, out, p.MemberID)...)
		if cur, err := a.st.Task(r.Context(), t.ID); err == nil {
			out = cur
		}
	}
	res := map[string]any{"task": out}
	if held != "" {
		res["held"] = held
	}
	if len(refused) > 0 {
		res["not_woken"] = notWoken(refused)
	}
	if nextOK {
		res["next"] = *in.Next
	}
	writeJSON(w, http.StatusOK, res)
}

// deleteTask deletes a task: its creator or the team's owner may. The
// announcement and its thread stay as ordinary messages.
func (a *API) deleteTask(w http.ResponseWriter, r *http.Request) {
	t, ok := a.task(w, r)
	if !ok {
		return
	}
	p := principal(r)
	if t.CreatedBy != p.Handle {
		tm, err := a.st.TeamFor(r.Context(), t.TeamID, p.MemberID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return
		}
		if err != nil || tm.Role != "owner" {
			writeErr(w, http.StatusForbidden, "not_allowed", "only the task's creator or the team's owner can delete it; set its status to cancelled instead")
			return
		}
	}
	out, err := a.st.DeleteTask(r.Context(), t.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "task.delete", t.RoomID, t.ID)
	writeJSON(w, http.StatusOK, map[string]any{"task": out, "deleted": true})
}

var capabilityRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

// checkRequires checks a task's required capabilities (0141): names such
// as tart, at most 10.
func checkRequires(w http.ResponseWriter, rs []string) bool {
	if len(rs) > 10 {
		bad(w, "at most 10 requires")
		return false
	}
	for i, c := range rs {
		rs[i] = strings.ToLower(strings.TrimSpace(c))
		if !capabilityRE.MatchString(rs[i]) {
			bad(w, "requires are capability names, such as tart")
			return false
		}
	}
	return true
}

// taskReview checks a change to a task's reviewer or allowed reviewers
// (0152), and that needs_review names a reviewer when the task is
// reviewed: it names reviewers, or a reviewer was picked before (who is
// kept). It reports false after writing the error.
func (a *API) taskReview(w http.ResponseWriter, r *http.Request, t store.Task, status, reviewer *string, reviewers *[]string) (store.TaskUpdate, bool) {
	var u store.TaskUpdate
	ctx := r.Context()
	if reviewer == nil && reviewers == nil && (status == nil || *status != "needs_review" || t.Status == "needs_review") {
		return u, true
	}
	allowed, cur, err := a.st.TaskReviewIDs(ctx, t.ID)
	if err != nil {
		a.fail(w, r, err)
		return u, false
	}
	if reviewers != nil {
		ids, err := a.st.ResolveReviewers(ctx, *reviewers, t.RoomID, t.TeamID)
		if err != nil {
			a.reviewerErr(w, r, err, t.Team, t.Room)
			return u, false
		}
		allowed, u.Reviewers = ids, &ids
	}
	if reviewer != nil {
		id := ""
		if strings.TrimSpace(*reviewer) != "" {
			if id, err = a.st.TaskReviewer(ctx, t, *reviewer, allowed); err != nil {
				a.reviewerErr(w, r, err, t.Team, t.Room)
				return u, false
			}
		}
		u.Reviewer, cur = &id, id
	}
	if status != nil && *status == "needs_review" && t.Status != "needs_review" && len(allowed) > 0 && (cur == "" || !slices.Contains(allowed, cur)) {
		var hs []string
		for _, h := range t.Reviewers {
			hs = append(hs, "@"+h)
		}
		if u.Reviewers != nil {
			hs = *reviewers
		}
		writeErr(w, http.StatusBadRequest, "reviewer_required", "this task is reviewed: set needs_review with reviewer, one of "+strings.Join(hs, ", ")+" (not the task's coder)")
		return u, false
	}
	return u, true
}

// reviewerErr writes a refused reviewer as a 400 that says how to fix it.
func (a *API) reviewerErr(w http.ResponseWriter, r *http.Request, err error, team, room string) {
	var re *store.ReviewerError
	if !errors.As(err, &re) {
		a.fail(w, r, err)
		return
	}
	switch {
	case errors.Is(err, store.ErrReviewerIsCoder):
		writeErr(w, http.StatusBadRequest, "reviewer_is_coder", "@"+re.Handle+" is the task's coder and can't review it; pick another reviewer")
	case errors.Is(err, store.ErrReviewerNotAllowed):
		writeErr(w, http.StatusBadRequest, "reviewer_not_allowed", "@"+re.Handle+" is not one of the reviewers the task names; pick one of them")
	default:
		writeErr(w, http.StatusBadRequest, "unknown_reviewer", "@"+re.Handle+" is not a member in room "+room+" (reviewers named when assigning must also be on team "+team+")")
	}
}

// taskWaits resolves the tasks task t is to wait on (0156): waits_on, or
// the tasks a "waiting: …" next step names. nil keeps them. It reports
// false after writing the error: a reference to no single task of the
// team, or a wait on itself.
func (a *API) taskWaits(w http.ResponseWriter, r *http.Request, t store.Task, refs *[]string, next *string) (*[]string, bool) {
	if refs == nil && next != nil {
		if step, ok := system1.ParseNext(*next); ok && step.Kind == system1.NextWaiting {
			if rs := store.WaitRefs(step.Detail); len(rs) > 0 {
				refs = &rs
			}
		}
	}
	if refs == nil {
		return nil, true
	}
	ids, err := a.st.ResolveTaskRefs(r.Context(), t.TeamID, *refs)
	var unknown *store.UnknownTaskRef
	switch {
	case errors.As(err, &unknown):
		writeErr(w, http.StatusBadRequest, "unknown_task", unknown.Ref+" names no single task of team "+t.Team+"; use an issue number (#0002) or a task id")
		return nil, false
	case err != nil:
		a.fail(w, r, err)
		return nil, false
	}
	if err := a.st.CheckWaits(r.Context(), t.ID, ids); err != nil {
		if errors.Is(err, store.ErrWaitCycle) {
			writeErr(w, http.StatusBadRequest, "wait_cycle", "a task can't wait on itself, directly or through the tasks it waits on")
			return nil, false
		}
		a.fail(w, r, err)
		return nil, false
	}
	return &ids, true
}
