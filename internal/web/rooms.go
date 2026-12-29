package web

import (
	"bytes"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/agentrisk"
	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// --- new room ---

type newRoomData struct {
	HasRooms bool
	Name     string
	Error    string
}

func (u *UI) roomsNew(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderNewRoom(w, r, v, http.StatusOK, newRoomData{})
}

func (u *UI) renderNewRoom(w http.ResponseWriter, r *http.Request, v *viewer, status int, d newRoomData) {
	side, rooms, err := u.sidebar(r.Context(), v, "", "new")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d.HasRooms = len(rooms) > 0
	title := "Rooms"
	if d.HasRooms {
		title = "New room"
	}
	u.render(w, r, status, "rooms_new", &page{Title: title + " · Agora", Me: &v.M, Side: side, Heading: title, Data: d})
}

func (u *UI) createRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		u.renderNewRoom(w, r, v, http.StatusUnprocessableEntity, newRoomData{Name: name, Error: "Enter a name for the room."})
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/rooms", map[string]string{"name": name, "topic": strings.TrimSpace(r.PostFormValue("topic"))})
	if !res.OK() {
		u.renderNewRoom(w, r, v, http.StatusUnprocessableEntity, newRoomData{Name: name, Error: res.Message()})
		return
	}
	var out struct {
		Room store.Room `json:"room"`
	}
	_ = res.Decode(&out)
	// A room you create lands on the floor you were on (0099); from All
	// rooms (no choice) it stays on your Ground floor.
	if v.Floor != "" {
		_ = u.apiCall(r, "PUT", "/api/v1/floors/"+url.PathEscape(v.Floor)+"/rooms/"+url.PathEscape(out.Room.Slug), nil)
	}
	http.Redirect(w, r, roomURL(out.Room.Slug), http.StatusSeeOther)
}

// sidebarPartial is the room list alone, for the script to refresh after the
// member joins a room.
func (u *UI) sidebarPartial(w http.ResponseWriter, r *http.Request, v *viewer) {
	side, _, err := u.sidebar(r.Context(), v, r.URL.Query().Get("room"), r.URL.Query().Get("section"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	var buf bytes.Buffer
	if err := u.pages["room"].ExecuteTemplate(&buf, "room-list", side); err != nil {
		u.serverError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

// --- tasks ---

type tasksData struct {
	Statuses []string
	Filters  []filterView
	Rows     []taskView
	Status   string
	Form     taskForm
	Empty    string
	// Query is the title and number filter (?q=, 0044). Rows holds every
	// task of the team, those the status and query leave out hidden, so
	// the filter can change as you type; Shown counts the rest. Base is
	// the board's URL, ClearHref the board with the query cleared.
	Query     string
	Shown     int
	Base      string
	ClearHref string
	// Action is where the new-task form posts. Rooms, when set, are the
	// rooms the task may be announced in (the team page asks).
	Action   string
	MeHandle string
	Rooms    []roomChoice
	// NoTasks explains why a room has no tasks: no team, or not on it.
	NoTasks *noTasks
	// TeamID is the team whose tasks these are. MoveTo are the viewer's
	// other teams, which a task here may be moved to (0021).
	TeamID string
	MoveTo []roomChoice
}

type roomChoice struct {
	Slug, Name string
	Selected   bool
}

type noTasks struct {
	Title, Text string
	TeamURL     string
	SettingsURL string
}

type filterView struct {
	Label, Href string
	Status      string // "" for All
	Count       int
	Current     bool
}

// boardURL is a task board's URL with its status filter and query.
func boardURL(base, status, q string) string {
	v := url.Values{}
	if status != "" {
		v.Set("status", status)
	}
	if q != "" {
		v.Set("q", q)
	}
	if len(v) == 0 {
		return base
	}
	return base + "?" + v.Encode()
}

type taskForm struct {
	Title, Body, Assignee, Due, ThreadID, Room string
	FromText                                   string
	Error                                      string
	Field                                      string // the field the error is about
	prefilled                                  bool   // Title came from a thread, not from the person
}

func validTaskStatus(s string) bool {
	for _, v := range store.TaskStatuses {
		if v == s {
			return true
		}
	}
	return false
}

// taskBoard builds the task list with its filters; base is the page's URL.
func (u *UI) taskBoard(r *http.Request, v *viewer, rc *roomContext, teamID string, tasks []store.Task, base string, form taskForm) *tasksData {
	sel := r.URL.Query().Get("status")
	if !validTaskStatus(sel) {
		sel = ""
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(tasks) == 0 {
		q = "" // nothing to filter
	}
	query := store.ParseTaskQuery(q)
	d := &tasksData{Status: sel, Form: form, Statuses: store.TaskStatuses, MeHandle: v.M.Handle, TeamID: teamID,
		Query: q, Base: base, ClearHref: boardURL(base, sel, "")}
	// A task moves to another of the viewer's teams if they own its team
	// or created it; the API decides, this only offers it.
	owner := false
	if teams, err := u.st.TeamsFor(r.Context(), v.M.ID); err == nil {
		for _, t := range teams {
			if t.ID == teamID {
				owner = t.Role == "owner"
			} else {
				d.MoveTo = append(d.MoveTo, roomChoice{Slug: t.Slug, Name: t.Name})
			}
		}
	}
	// The status counts are of the tasks the query matches.
	counts := map[string]int{}
	all := 0
	matched := make([]bool, len(tasks))
	for i, t := range tasks {
		if matched[i] = query.Match(t.ID, t.Title); matched[i] {
			counts[t.Status]++
			all++
		}
	}
	d.Filters = append(d.Filters, filterView{Label: "All", Href: boardURL(base, "", q), Count: all, Current: sel == ""})
	for _, s := range store.TaskStatuses {
		d.Filters = append(d.Filters, filterView{Label: s, Status: s, Href: boardURL(base, s, q), Count: counts[s], Current: sel == s})
	}
	next := boardURL(base, sel, q)
	// Open work first, then the rest, newest first within each.
	var open, closed []taskView
	for i, t := range tasks {
		tv := u.taskView(v, rc, t, false)
		tv.Hidden = (sel != "" && t.Status != sel) || !matched[i]
		if !tv.Hidden {
			d.Shown++
		}
		tv.Next = next
		if tv.Editable && len(d.MoveTo) > 0 && (owner || t.CreatedBy == v.M.Handle) {
			tv.MoveAction = "/tasks/" + t.ID + "/move"
		}
		if tv.Closed {
			closed = append(closed, tv)
		} else {
			open = append(open, tv)
		}
	}
	d.Rows = append(open, closed...)
	if sel != "" {
		// Shown when no task has the status (and no query is typed).
		d.Empty = "No tasks are " + sel + "."
	}
	return d
}

func (u *UI) tasksPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	form := taskForm{}
	if from := r.URL.Query().Get("from"); from != "" {
		if m, err := u.st.MessageByID(r.Context(), from); err == nil && !m.Deleted {
			form.ThreadID = m.ID
			first := strings.TrimSpace(strings.SplitN(strings.TrimSpace(m.Body), "\n", 2)[0])
			first = strings.Trim(first, "*#> ")
			if len([]rune(first)) > 120 {
				first = string([]rune(first)[:120]) + "…"
			}
			form.Title, form.prefilled = first, true
			form.FromText = "The task is posted in this message's thread, so its results are replies there."
		}
	}
	u.renderTasks(w, r, v, http.StatusOK, form)
}

func (u *UI) renderTasks(w http.ResponseWriter, r *http.Request, v *viewer, status int, form taskForm) {
	ctx := r.Context()
	rc, err := u.loadRoom(ctx, v, r.PathValue("room"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	if form.ThreadID != "" {
		if m, err := u.st.MessageByID(ctx, form.ThreadID); err != nil || m.RoomID != rc.Room.ID {
			// Nor its first line, which only this room's messages may prefill.
			if form.prefilled {
				form.Title = ""
			}
			form.ThreadID, form.FromText = "", ""
		}
	}
	base := roomURL(rc.Room.Slug)
	var d *tasksData
	switch {
	case rc.Team != nil:
		d = u.taskBoard(r, v, rc, rc.Team.ID, rc.Tasks, base+"/tasks", form)
		if !rc.Room.Retired() {
			d.Action = base + "/tasks" // a retired room takes no new tasks
		}
		if len(d.Rows) == 0 && d.Empty == "" {
			d.Empty = "Team " + rc.Team.Name + " has no tasks yet. Create one below, or use “Make this a task” on a message."
		}
	case rc.Room.Team != nil:
		d = &tasksData{NoTasks: &noTasks{Title: "This room's tasks belong to team " + *rc.Room.Team + ", and you are not on it.",
			Text: "Ask the team's owner to add you. Until then you can read the task announcements in the chat, but not the task list."}}
	default:
		d = &tasksData{NoTasks: &noTasks{Title: "This room is not linked to a team, so it has no tasks.",
			Text: "Tasks belong to teams. Link this room to a team, or make a team of this room's members, and its Tasks tab shows that team's tasks."}}
		if rc.View.IsOwner {
			d.NoTasks.SettingsURL = base + "/settings#s-team"
		} else {
			d.NoTasks.Text += " The room's owner can link it in the room's settings."
		}
	}
	p := &page{Title: "Tasks · " + rc.Room.Slug + " · Agora", Me: &v.M, Room: rc.View, Tab: "tasks", Data: d}
	if p.Side, _, err = u.sidebar(ctx, v, rc.Room.Slug, ""); err != nil {
		u.serverError(w, r, err)
		return
	}
	cursor, _ := u.st.LatestEventID(ctx)
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, RoomID: rc.Room.ID, Room: rc.Room.Slug, Page: "tasks"}
	if status == http.StatusOK {
		p.Notice = flashNotice(r)
	}
	u.render(w, r, status, "tasks", p)
}

// readTaskForm reads the new-task form into f and the API request in, or
// sets f's error.
func readTaskForm(r *http.Request, v *viewer) (taskForm, map[string]any) {
	f := taskForm{Title: strings.TrimSpace(r.PostFormValue("title")), Body: r.PostFormValue("body"),
		Assignee: strings.TrimSpace(r.PostFormValue("assignee")), Due: strings.TrimSpace(r.PostFormValue("due")), ThreadID: r.PostFormValue("thread_id"),
		Room: r.PostFormValue("room")}
	if f.ThreadID != "" {
		f.FromText = "The task is posted in this message's thread, so its results are replies there."
	}
	in := map[string]any{"title": f.Title, "body": f.Body}
	if f.Assignee != "" {
		in["assignee"] = strings.TrimPrefix(f.Assignee, "@")
	}
	if f.ThreadID != "" {
		in["thread_id"] = f.ThreadID
	}
	if f.Title == "" {
		f.Error, f.Field = "Enter a title for the task.", "title"
		return f, nil
	}
	if f.Due != "" {
		d, err := time.ParseInLocation("2006-01-02", f.Due, v.Loc)
		if err != nil {
			f.Error, f.Field = "Write the due date as YYYY-MM-DD, for example 2026-11-27.", "due"
			return f, nil
		}
		in["due_at"] = d.Add(17 * time.Hour) // end of the working day
	}
	return f, in
}

// createTaskVia posts the task; on failure it fills f's error.
func (u *UI) createTaskVia(r *http.Request, f *taskForm, in map[string]any) bool {
	res := u.apiCall(r, "POST", "/api/v1/tasks", in)
	if res.OK() {
		return true
	}
	f.Error = res.Message()
	if strings.Contains(f.Error, "ssignee") {
		f.Field = "assignee"
	} else if strings.Contains(f.Error, "itle") {
		f.Field = "title"
	}
	return false
}

func (u *UI) createTask(w http.ResponseWriter, r *http.Request, v *viewer) {
	rc, err := u.loadRoom(r.Context(), v, r.PathValue("room"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	f, in := readTaskForm(r, v)
	if in == nil {
		u.renderTasks(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	in["room"] = rc.Room.ID
	if !u.createTaskVia(r, &f, in) {
		u.renderTasks(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	http.Redirect(w, r, roomURL(rc.Room.Slug)+"/tasks?done=created", http.StatusSeeOther)
}

// continueHeld releases the agents a message held, then returns to it.
func (u *UI) continueHeld(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", "/api/v1/messages/"+url.PathEscape(r.PathValue("id"))+"/continue", nil)
	if !res.OK() && res.Status != http.StatusConflict {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"#m-"+url.PathEscape(r.PathValue("id")), http.StatusSeeOther)
}

// tasksHome is where a task form returns to when it names nowhere.
func tasksHome(r *http.Request) string {
	if room := r.PathValue("room"); room != "" {
		return roomURL(room) + "/tasks"
	}
	return "/teams"
}

func (u *UI) claimTask(w http.ResponseWriter, r *http.Request, v *viewer) {
	next := localNext(r.PostFormValue("next"), tasksHome(r))
	res := u.apiCall(r, "POST", "/api/v1/tasks/"+url.PathEscape(r.PathValue("id"))+"/claim", nil)
	switch {
	case res.Status == http.StatusConflict:
		next = addQuery(next, "done", "taken")
	case !res.OK():
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// moveTask is a task row's "Move to team" form. The task is announced
// again in one of the new team's rooms (the API's default) when its room is
// not linked to that team.
func (u *UI) moveTask(w http.ResponseWriter, r *http.Request, v *viewer) {
	next := localNext(r.PostFormValue("next"), tasksHome(r))
	team := strings.TrimSpace(r.PostFormValue("team"))
	if team == "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	res := u.apiCall(r, "PATCH", "/api/v1/tasks/"+url.PathEscape(r.PathValue("id")), map[string]any{"team": team})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, addQuery(next, "done", "moved"), http.StatusSeeOther)
}

func (u *UI) setTaskStatus(w http.ResponseWriter, r *http.Request, v *viewer) {
	next := localNext(r.PostFormValue("next"), tasksHome(r))
	status := r.PostFormValue("status")
	if !validTaskStatus(status) {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	in := map[string]any{"status": status}
	// The page may show an earlier build than the one under review now.
	if c, ok := r.PostForm["build"]; ok && status == "approved" {
		in["build"] = c[0]
	}
	if note := strings.TrimSpace(r.PostFormValue("note")); note != "" {
		in["note"] = note
	}
	res := u.apiCall(r, "PATCH", "/api/v1/tasks/"+url.PathEscape(r.PathValue("id")), in)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// moveTaskWorktree is the thread's form that moves a pipeline task to
// another of the owner's runners (0055): POST
// /api/v1/tasks/{id}/move-worktree.
func (u *UI) moveTaskWorktree(w http.ResponseWriter, r *http.Request, v *viewer) {
	in := map[string]any{"runner": r.PostFormValue("runner"), "remote": strings.TrimSpace(r.PostFormValue("remote")),
		"from_main": r.PostFormValue("from_main") != ""}
	res := u.apiCall(r, "POST", "/api/v1/tasks/"+url.PathEscape(r.PathValue("id"))+"/move-worktree", in)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, localNext(r.PostFormValue("next"), tasksHome(r)), http.StatusSeeOther)
}

// apiFailure shows an API refusal that has no form to go back to.
func (u *UI) apiFailure(w http.ResponseWriter, r *http.Request, res apiResult) {
	switch res.Status {
	case http.StatusNotFound:
		u.notFound(w, r)
	case http.StatusForbidden:
		u.renderError(w, r, http.StatusForbidden, errPage{Status: "[FAIL] 403 not allowed", Title: res.Message(), Lede: "Go back and try something else."})
	default:
		u.renderError(w, r, res.Status, errPage{Status: "[FAIL] " + http.StatusText(res.Status), Title: res.Message(), Lede: "Go back and try again."})
	}
}

func addQuery(p, k, v string) string {
	sep := "?"
	if strings.Contains(p, "?") {
		sep = "&"
	}
	frag := ""
	if i := strings.IndexByte(p, '#'); i >= 0 {
		p, frag = p[:i], p[i:]
	}
	return p + sep + k + "=" + url.QueryEscape(v) + frag
}

// flashNotice turns ?done= after a redirect into a notice.
func flashNotice(r *http.Request) *notice {
	switch r.URL.Query().Get("done") {
	case "created":
		return &notice{Kind: "success", Title: "Task created.", Text: "It is posted in the room, and its assignee, if any, was notified."}
	case "moved":
		return &notice{Kind: "success", Title: "Task moved.", Text: "Its old thread says where it went. If its room is not one of the new team's, it was announced again in one of that team's rooms."}
	case "tasks-moved":
		return &notice{Kind: "success", Title: "Tasks moved.", Text: "Each task's old thread says where it went."}
	case "team-created":
		return &notice{Kind: "success", Title: "Team created.", Text: "Add people and agents, then link a room to it so its tasks have somewhere to be discussed."}
	case "team-linked":
		return &notice{Kind: "success", Title: "Team linked.", Text: "This room's Tasks tab now shows the team's tasks."}
	case "team-unlinked":
		return &notice{Kind: "success", Title: "Team unlinked.", Text: "The team keeps its tasks. This room has no Tasks tab until it is linked again."}
	case "member-added":
		return &notice{Kind: "success", Title: "Member added.", Text: "They can see and work the team's tasks now."}
	case "member-removed":
		return &notice{Kind: "success", Title: "Member removed.", Text: "Tasks they claimed stay claimed until someone moves them on."}
	case "taken":
		return &notice{Kind: "warning", Title: "Someone else claimed that task first.", Text: "Its status below is current."}
	case "saved":
		return &notice{Kind: "success", Title: "Changes saved."}
	case "instruction-set":
		return &notice{Kind: "success", Title: "Team instruction set.", Text: "Every agent working the team's tasks sees it at the top of its prompt. A notice was posted in the team's rooms."}
	case "instruction-cleared":
		return &notice{Kind: "success", Title: "Team instruction cleared.", Text: "Any pause it set is lifted, and work it held goes on."}
	case "archiving":
		return archivingNotice
	case "added":
		return &notice{Kind: "success", Title: "Member added.", Text: "They can open the room now."}
	case "removed":
		return &notice{Kind: "success", Title: "Member removed.", Text: "Their messages stay. Their API keys lost access to this room."}
	case "agents-added":
		return &notice{Kind: "success", Title: "Agents added.", Text: "Mention one in the room to hand it work. Each answers when its owner's runner is online."}
	case "agent-added":
		return &notice{Kind: "success", Title: "Agent added.", Text: "Mention it in the room to hand it work. It answers when its owner's runner is online."}
	case "revoked":
		return &notice{Kind: "success", Title: "Key revoked.", Text: "Anything using it stopped working."}
	}
	return nil
}

// --- room settings ---

type agentChoice struct {
	Handle, Label, Initials, AvatarURL, Owner string
	Checked                                   bool
}

// agentChoices are the agents the viewer may add to the room: the room's
// owner may add any agent they can see, anyone else only their own.
func (u *UI) agentChoices(r *http.Request, v *viewer, rc *roomContext) []agentChoice {
	agents, res := u.listAgents(r)
	if !res.OK() {
		return nil
	}
	var out []agentChoice
	for _, a := range agents {
		if _, in := rc.ByID[a.ID]; in || (a.Status != "" && a.Status != "active") {
			continue
		}
		if !rc.View.IsOwner && a.Owner.ID != v.M.ID {
			continue
		}
		c := agentChoice{Handle: a.Handle, Label: a.Name, Initials: initials(a.Name, a.Handle), AvatarURL: localAvatar(a.Avatar)}
		if c.Label == "" {
			c.Label = "@" + a.Handle
		}
		if a.Owner.ID != v.M.ID {
			c.Owner = a.Owner.Handle
		}
		out = append(out, c)
	}
	return out
}

type settingsData struct {
	// Usage is what the viewer's agents' runs in the room cost (0097).
	Usage           *usageCard
	Members         []memberRow
	Name            string
	Topic           string
	NameError       string
	AddValue        string
	AddError        string
	AgentError      string
	AgentChoices    []agentChoice
	Picked          map[string]bool
	HasAgentMembers bool
	InviteURL       string
	InviteNote      string
	// Agents talking to agents (room owner).
	Hops, Budget               string
	RouteAgents                bool
	HopsCheck                  bool // ask System 1 at the hop limit (0036)
	AgentsError                string
	DefaultHops, DefaultBudget int
	ConfirmErr                 string
	Messages                   string
	Tasks                      string
	Bytes                      string
	// DeleteAfter says when a room deleted now is removed (0032), as "14
	// days" and the date.
	DeleteAfter string
	// The room's team: the linked one (TeamName, TeamURL when the viewer
	// is on it), and the viewer's teams to link it to.
	Team, TeamName, TeamURL string
	TeamChoices             []roomChoice
	// Muted: the viewer muted this room's away notifications (0027).
	Muted     bool
	TeamError string
	// The room's zip archives (0033), for the owner, and how long the
	// server keeps one.
	Archives    []archiveRow
	ArchiveKeep string
	// The room's git repository (0034): the form's values, and the linked
	// repository's web page and Git tab.
	// The project folder card (0128), and the repository the runners
	// found it is a checkout of.
	ProjectPath, PathError string
	RepoRemote, RepoBranch string
	RepoURL, GitURL        string
	HasRepo                bool
	// Public: the room is readable without an account (0019), since
	// PublishedOn, at PublicURL.
	Public                               bool
	PublicURL, PublishedOn, PublishedISO string
}

type memberRow struct {
	ID, Handle, Name, Email, Initials, AvatarURL, Role string
	Agent                                              bool
	Owner                                              string // an agent's owner, as a name
	AgentURL                                           string
	You                                                bool
	Removable                                          bool
	Action                                             string
	// For an agent: who may wake it here ("room", "owner" or "default"),
	// and whether the viewer (its owner) may change that.
	Wake, WakeText, WakeAction string
	WakeEdit                   bool
	// Warnings are the viewer's own full-access agent's warnings (0107).
	Warnings []warningView
}

func (u *UI) roomSettings(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderSettings(w, r, v, http.StatusOK, nil)
}

func (u *UI) renderSettings(w http.ResponseWriter, r *http.Request, v *viewer, status int, d *settingsData) {
	ctx := r.Context()
	rc, err := u.loadRoom(ctx, v, r.PathValue("room"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	if d == nil {
		d = &settingsData{}
	}
	if d.Name == "" && d.NameError == "" {
		d.Name, d.Topic = rc.Room.Name, rc.Room.Topic
	}
	base := roomURL(rc.Room.Slug)
	// The viewer's own agents here, for their mention policy and
	// full-access warnings (0107).
	mine := map[string]apiAgent{}
	for _, m := range rc.Members {
		if m.Kind == "agent" && m.OwnerID == v.M.ID {
			if as, res := u.listAgents(r); res.OK() {
				for _, a := range as {
					mine[a.ID] = a
				}
			}
			break
		}
	}
	for _, m := range rc.Members {
		row := memberRow{ID: m.ID, Handle: m.Handle, Name: m.Name, Email: m.Email, Initials: initials(m.Name, m.Handle), AvatarURL: localAvatar(m.Avatar),
			Role: m.Role, You: m.ID == v.M.ID, Agent: m.Kind == "agent"}
		if row.Name == "" {
			row.Name = "@" + m.Handle
		}
		if !row.You && !rc.View.IsOwner && !v.M.IsAdmin {
			row.Email = "" // for the room's owner and admins (0243)
		}
		if row.Agent {
			d.HasAgentMembers = true
			row.Email = ""
			row.AgentURL = "/agents/" + url.PathEscape(m.Handle)
			if o, ok := rc.ByID[m.OwnerID]; ok {
				row.Owner = o.Name
				if row.Owner == "" {
					row.Owner = "@" + o.Handle
				}
			}
			if m.OwnerID == v.M.ID {
				row.Owner = "you"
				row.WakeEdit = true
				row.WakeAction = base + "/members"
			}
			row.Wake = "default"
			if m.WakePolicy != nil {
				row.Wake = *m.WakePolicy
			}
			row.WakeText = wakeText(row.Wake)
			if ag, ok := mine[m.ID]; ok {
				if ag.MentionPolicy == agentrisk.PolicyOwnerOnly {
					// Owner only wins over the room's setting.
					row.WakeText, row.WakeEdit = "only your own messages wake it (set on the agent)", false
				}
				row.Warnings = warningViews(ag.Warnings, ag.Handle, base+"/settings#s-members", true)
			}
		}
		if rc.View.IsOwner && m.Role != "owner" && !row.You {
			row.Removable = true
			row.Action = base + "/members/" + url.PathEscape(m.ID) + "/remove"
		}
		d.Members = append(d.Members, row)
	}
	d.AgentChoices = u.agentChoices(r, v, rc)
	for i := range d.AgentChoices {
		d.AgentChoices[i].Checked = d.Picked[d.AgentChoices[i].Handle]
	}
	if d.Hops == "" && d.Budget == "" && d.AgentsError == "" {
		if rc.Room.AgentHops != nil {
			d.Hops = strconv.Itoa(*rc.Room.AgentHops)
		}
		if rc.Room.AgentBudget != nil {
			d.Budget = strconv.Itoa(*rc.Room.AgentBudget)
		}
		d.RouteAgents = rc.Room.RouteAgentMessages
		d.HopsCheck = rc.Room.AgentHopsCheck
	}
	d.DefaultHops, d.DefaultBudget = store.DefaultLimits.MaxHops, store.DefaultLimits.RoomBudget
	if rc.Room.Team != nil {
		d.Team, d.TeamName = *rc.Room.Team, *rc.Room.Team
		if rc.Team != nil {
			d.TeamName, d.TeamURL = rc.Team.Name, teamURL(rc.Team.Slug)
		}
	}
	if rc.View.IsOwner {
		teams, err := u.st.TeamsFor(ctx, v.M.ID)
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		for _, t := range teams {
			if t.Slug != d.Team {
				d.TeamChoices = append(d.TeamChoices, roomChoice{Slug: t.Slug, Name: t.Name})
			}
		}
	}
	d.Messages = plural(rc.Room.LastSeq, "message", "messages")
	nTasks, err := u.st.RoomTaskCount(ctx, rc.Room.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d.Tasks = plural(nTasks, "task", "tasks")
	d.Bytes = humanSize(rc.Room.BytesUsed)
	// The usage card is for people with agents in the room (their own
	// agents' runs only, 0097).
	for _, m := range rc.Members {
		if m.Kind == "agent" && m.OwnerID == v.M.ID {
			d.Usage = u.loadUsageCard(r, v, base+"/settings", url.Values{"room": {rc.Room.Slug}}, false)
			break
		}
	}
	d.DeleteAfter = u.deleteAfter(v)
	if d.Muted, err = u.st.RoomMuted(ctx, rc.Room.ID, v.M.ID); err != nil {
		u.serverError(w, r, err)
		return
	}
	d.ArchiveKeep = u.archiveKeep()
	repoSettings(d, rc.Room)
	if at, err := u.st.RoomPublishedAt(ctx, rc.Room.ID); err != nil {
		u.serverError(w, r, err)
		return
	} else if at != nil {
		d.Public = true
		d.PublishedOn, d.PublishedISO = at.In(v.Loc).Format("Mon 2 Jan 2006"), at.UTC().Format(time.RFC3339)
		d.PublicURL = strings.TrimSuffix(u.cfg.BaseURL, "/") + api.PublicPrefix + "/rooms/" + url.PathEscape(rc.Room.Slug)
	}
	if rc.View.IsOwner {
		if d.Archives, err = u.archiveRows(ctx, v, rc.Room.ID); err != nil {
			u.serverError(w, r, err)
			return
		}
	}
	p := &page{Title: "Settings · " + rc.Room.Slug + " · Agora", Me: &v.M, Room: rc.View, Tab: "settings", Data: d}
	if p.Side, _, err = u.sidebar(ctx, v, rc.Room.Slug, ""); err != nil {
		u.serverError(w, r, err)
		return
	}
	cursor, _ := u.st.LatestEventID(ctx)
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, RoomID: rc.Room.ID, Room: rc.Room.Slug, Page: "settings"}
	if status == http.StatusOK && d.InviteURL == "" {
		p.Notice = flashNotice(r)
	}
	if d.InviteURL != "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	u.render(w, r, status, "room_settings", p)
}

// roomMute mutes or unmutes this room's away notifications for the viewer.
func (u *UI) roomMute(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "PUT", u.roomPath(r)+"/mute", map[string]bool{"muted": r.PostFormValue("muted") == "1"})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done=saved#s-notify", http.StatusSeeOther)
}

// roomPublic makes the room public or private again (0019): the owner, from
// this page.
func (u *UI) roomPublic(w http.ResponseWriter, r *http.Request, v *viewer) {
	method := "DELETE"
	if r.PostFormValue("public") == "1" {
		method = "PUT"
	}
	res := u.apiCall(r, method, u.roomPath(r)+"/public", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done=saved#s-public", http.StatusSeeOther)
}

func (u *UI) roomPath(r *http.Request) string {
	return "/api/v1/rooms/" + url.PathEscape(r.PathValue("room"))
}

func (u *UI) updateRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	switch r.PostFormValue("section") {
	case "agents":
		u.updateRoomAgents(w, r, v)
		return
	case "project":
		u.updateRoomPath(w, r, v)
		return
	}
	name, topic := r.PostFormValue("name"), r.PostFormValue("topic")
	res := u.apiCall(r, "PATCH", u.roomPath(r), map[string]string{"name": name, "topic": strings.TrimSpace(topic)})
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{Name: name, Topic: topic, NameError: res.Message()})
		return
	}
	var out struct {
		Room store.Room `json:"room"`
	}
	_ = res.Decode(&out)
	slug := out.Room.Slug
	if slug == "" {
		slug = r.PathValue("room")
	}
	http.Redirect(w, r, roomURL(slug)+"/settings?done=saved", http.StatusSeeOther)
}

// updateRoomAgents saves the "Agents talking to agents" card: the hop
// limit, the budget (blank for the defaults), agent routing and System 1's
// judgment at the hop limit.
func (u *UI) updateRoomAgents(w http.ResponseWriter, r *http.Request, v *viewer) {
	in := map[string]any{"route_agent_messages": r.PostFormValue("route_agents") != "", "agent_hops_check": r.PostFormValue("hops_check") != ""}
	hops, budget := strings.TrimSpace(r.PostFormValue("hops")), strings.TrimSpace(r.PostFormValue("budget"))
	for _, f := range []struct {
		key, val, what string
		max            int
	}{{"agent_hops", hops, "Agent messages in a row", 10}, {"agent_budget", budget, "Agent-to-agent wakes per 10 minutes", 200}} {
		if f.val == "" {
			in[f.key] = nil
			continue
		}
		n, err := strconv.Atoi(f.val)
		msg := ""
		if err != nil {
			msg = "Enter whole numbers, or leave a box empty for the default."
		} else if n < 0 || n > f.max {
			msg = fmt.Sprintf("%s must be between 0 and %d.", f.what, f.max)
		}
		if msg != "" {
			u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{Hops: hops, Budget: budget, RouteAgents: in["route_agent_messages"].(bool),
				HopsCheck: in["agent_hops_check"].(bool), AgentsError: msg})
			return
		}
		in[f.key] = n
	}
	res := u.apiCall(r, "PATCH", u.roomPath(r), in)
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{Hops: hops, Budget: budget, RouteAgents: in["route_agent_messages"].(bool),
			HopsCheck: in["agent_hops_check"].(bool), AgentsError: res.Message()})
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done=saved#s-agent-talk", http.StatusSeeOther)
}

// wakeText says who may wake an agent in a room.
func wakeText(p string) string {
	switch p {
	case "room":
		return "anyone here, people and agents, can wake it"
	case "owner":
		return "only its owner can wake it here"
	}
	return "its own setting decides who can wake it"
}

func (u *UI) addMember(w http.ResponseWriter, r *http.Request, v *viewer) {
	who := strings.TrimSpace(r.PostFormValue("member"))
	switch r.PostFormValue("kind") {
	case "agent":
		u.addAgentsToRoom(w, r, v)
		return
	case "wake":
		// Change who may wake one of the viewer's agents in this room.
		wake := r.PostFormValue("wake")
		if wake == "default" {
			wake = ""
		}
		res := u.apiCall(r, "POST", u.roomPath(r)+"/members", map[string]string{"member": who, "wake": wake})
		if !res.OK() {
			u.apiFailure(w, r, res)
			return
		}
		http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done=saved#s-members", http.StatusSeeOther)
		return
	}
	if who == "" {
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{AddError: "Enter a handle, such as @mina, or an email address."})
		return
	}
	res := u.apiCall(r, "POST", u.roomPath(r)+"/members", map[string]string{"member": who})
	if !res.OK() {
		if res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		msg := res.Message()
		if res.Status == http.StatusNotFound {
			msg = "Nobody here has that handle or email. They need to sign in to Agora once, or you can send them an invite link."
		}
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{AddValue: who, AddError: msg})
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done=added#s-members", http.StatusSeeOther)
}

// addAgentsToRoom is the "Add agents" control: the checked agents, or all
// of them with the "Add all" button.
func (u *UI) addAgentsToRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	// Only the viewer's own agents take a wake setting; shared agents keep
	// their owner's.
	mine := map[string]bool{}
	if agents, res := u.listAgents(r); res.OK() {
		for _, a := range agents {
			if a.Owner.ID == v.M.ID {
				mine[a.Handle] = true
			}
		}
	}
	var handles []string
	if r.PostFormValue("all") != "" {
		rc, err := u.loadRoom(r.Context(), v, r.PathValue("room"))
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		for _, c := range u.agentChoices(r, v, rc) {
			handles = append(handles, c.Handle)
		}
	} else {
		for _, h := range r.PostForm["member"] {
			if h = strings.TrimPrefix(strings.TrimSpace(h), "@"); h != "" {
				handles = append(handles, h)
			}
		}
	}
	if len(handles) == 0 {
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{AgentError: "Choose at least one agent."})
		return
	}
	wake := r.PostFormValue("wake")
	if wake != "owner" {
		wake = "room"
	}
	added := 0
	var failed []string
	for _, h := range handles {
		body := map[string]string{"member": h}
		if mine[h] {
			body["wake"] = wake
		}
		res := u.apiCall(r, "POST", u.roomPath(r)+"/members", body)
		if !res.OK() {
			if res.Status == http.StatusNotFound && strings.Contains(strings.ToLower(res.Message()), "room") {
				u.apiFailure(w, r, res)
				return
			}
			failed = append(failed, "@"+h+": "+res.Message())
			continue
		}
		added++
	}
	if len(failed) > 0 {
		picked := map[string]bool{}
		for _, h := range handles {
			picked[h] = true
		}
		msg := strings.Join(failed, " ")
		if added > 0 {
			msg = plural(int64(added), "agent was", "agents were") + " added. Not added: " + msg
		}
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{AgentError: msg, Picked: picked})
		return
	}
	done := "agent-added"
	if added > 1 {
		done = "agents-added"
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done="+done+"#s-members", http.StatusSeeOther)
}

func (u *UI) removeMember(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", u.roomPath(r)+"/members/"+url.PathEscape(r.PathValue("member")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done=removed#s-members", http.StatusSeeOther)
}

// leaveRoom removes the viewer from a room they do not own. The API keeps
// member removal for owners, so this calls the store directly.
func (u *UI) leaveRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	rm, err := u.st.RoomFor(r.Context(), r.PathValue("room"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	if rm.Role == "owner" {
		u.renderError(w, r, http.StatusForbidden, errPage{Status: "[FAIL] 403 not allowed", Title: "The owner cannot leave their own room.", Lede: "Delete the room instead, from its settings."})
		return
	}
	if err := u.st.RemoveRoomMember(r.Context(), rm.ID, v.M.ID); err != nil {
		u.serverError(w, r, err)
		return
	}
	u.st.Audit(r.Context(), v.M.ID, "", "", "room.leave", rm.ID, rm.Slug)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (u *UI) createInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	uses := 1
	switch r.PostFormValue("max_uses") {
	case "5":
		uses = 5
	case "25":
		uses = 25
	}
	res := u.apiCall(r, "POST", u.roomPath(r)+"/invites", map[string]int{"days": 7, "max_uses": uses})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	var out struct {
		URL string `json:"url"`
	}
	_ = res.Decode(&out)
	note := "It works once and expires in 7 days."
	if uses > 1 {
		note = "It works for " + plural(int64(uses), "person", "people") + " and expires in 7 days."
	}
	u.renderSettings(w, r, v, http.StatusOK, &settingsData{InviteURL: out.URL, InviteNote: note})
}

// deleteRoom compares the typed name on the server, then deletes through the
// API, which schedules the deletion (0032): the room is hidden at once and
// the owner can cancel from their profile, where this goes next.
func (u *UI) deleteRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	rm, err := u.st.RoomFor(r.Context(), r.PathValue("room"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	typed := strings.TrimSpace(r.PostFormValue("confirm"))
	if typed != rm.Slug {
		msg := "Type the room's name, " + rm.Slug + ", exactly. The room was not deleted."
		if typed == "" {
			msg = "Type the room's name to confirm. The room was not deleted."
		}
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{ConfirmErr: msg})
		return
	}
	res := u.apiCall(r, "DELETE", "/api/v1/rooms/"+url.PathEscape(rm.ID)+"?confirm="+url.QueryEscape(rm.Slug), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/settings/profile?done=room-deleting#p-pending", http.StatusSeeOther)
}

// --- invites ---

type inviteData struct {
	Room   string
	Action string // where the join form posts
	Member bool
}

func (u *UI) invitePage(w http.ResponseWriter, r *http.Request, v *viewer) {
	tok := r.PathValue("token")
	roomID, name, err := u.st.InviteRoom(r.Context(), api.InviteHash(tok))
	if err != nil {
		u.renderError(w, r, http.StatusNotFound, errPage{Status: "[FAIL] invite not valid",
			Title: "This invitation has expired, was already used, or does not exist.",
			Lede:  "Ask the person who sent it for a new link."})
		return
	}
	u.renderInvite(w, r, v, "/invite/"+url.PathEscape(tok), roomID, name)
}

// renderInvite asks someone with an account whether to join a room; the form
// posts to action.
func (u *UI) renderInvite(w http.ResponseWriter, r *http.Request, v *viewer, action, roomID, name string) {
	member, _ := u.st.IsRoomMember(r.Context(), roomID, v.M.ID)
	w.Header().Set("Cache-Control", "no-store")
	u.render(w, r, http.StatusOK, "invite", &page{Title: "Join " + name + " · Agora", Frame: "site", Narrow: true, Me: &v.M,
		Data: inviteData{Room: name, Action: action, Member: member}})
}

func (u *UI) acceptInvite(w http.ResponseWriter, r *http.Request, v *viewer) {
	roomID, err := u.st.AcceptInvite(r.Context(), api.InviteHash(r.PathValue("token")), v.M.ID)
	if err != nil {
		u.renderError(w, r, http.StatusNotFound, errPage{Status: "[FAIL] invite not valid",
			Title: "This invitation has expired, was already used, or does not exist.",
			Lede:  "Ask the person who sent it for a new link."})
		return
	}
	rm, err := u.st.RoomFor(r.Context(), roomID, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	u.st.Audit(r.Context(), v.M.ID, "", "", "room.join", rm.ID, rm.Slug)
	http.Redirect(w, r, roomURL(rm.Slug), http.StatusSeeOther)
}
