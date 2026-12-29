package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// --- teams ---
//
// A team owns tasks. Its page lists them, its members and the rooms linked
// to it. Reads go to the store; changes go through the API.

func teamURL(slug string) string { return "/teams/" + url.PathEscape(slug) }

type teamsData struct {
	Teams []teamRow
	Name  string
	Error string
}

type teamRow struct {
	Name, URL, Role string
	Members         string
	OpenTasks       int
	Rooms           []store.TeamRoom
}

func (u *UI) teamsPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderTeams(w, r, v, http.StatusOK, teamsData{})
}

func (u *UI) renderTeams(w http.ResponseWriter, r *http.Request, v *viewer, status int, d teamsData) {
	ctx := r.Context()
	teams, err := u.st.TeamsFor(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	for _, t := range teams {
		d.Teams = append(d.Teams, teamRow{Name: t.Name, URL: teamURL(t.Slug), Role: t.Role, Members: plural(int64(t.MemberCount), "member", "members"),
			OpenTasks: t.OpenTasks, Rooms: t.Rooms})
	}
	p := &page{Title: "Teams · Agora", Me: &v.M, Heading: "Teams", Data: d}
	if p.Side, _, err = u.sidebar(ctx, v, "", "teams"); err != nil {
		u.serverError(w, r, err)
		return
	}
	if status == http.StatusOK {
		p.Notice = flashNotice(r)
	}
	u.render(w, r, status, "teams", p)
}

func (u *UI) createTeam(w http.ResponseWriter, r *http.Request, v *viewer) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		u.renderTeams(w, r, v, http.StatusUnprocessableEntity, teamsData{Error: "Enter a name for the team."})
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/teams", map[string]string{"name": name})
	if !res.OK() {
		u.renderTeams(w, r, v, http.StatusUnprocessableEntity, teamsData{Name: name, Error: res.Message()})
		return
	}
	var out struct {
		Team store.Team `json:"team"`
	}
	_ = res.Decode(&out)
	http.Redirect(w, r, teamURL(out.Team.Slug)+"?done=team-created", http.StatusSeeOther)
}

type teamData struct {
	Team    store.Team
	URL     string
	IsOwner bool
	Board   *tasksData
	Members []memberRow
	Rooms   []store.TeamRoom
	// Forms.
	Name, NameError    string
	AddValue, AddError string
	ConfirmErr         string
	TaskCount          string
	// The lead card: the team's lead agent, the team's agents (those that
	// can't be the lead disabled, with why: 0063), LeadIneligible those, the
	// current lead's problem (LeadProblem) and the lull check minutes.
	// LeadBanner is the warning at the top of the page.
	Lead           *memberRow
	LeadChoices    []leadChoice
	LeadIneligible []leadChoice
	LeadProblem    string
	LeadBanner     *leadBanner
	Lull           int
	Idle           int
	Retire         int // quiet days before a finished work room is retired (0024)
	// The team's context limits as typed ("" for the server's default).
	CtxDays, CtxMsgs string
	LeadError        string
	// Moving every task (or those with a status) to another team.
	MoveError string
	// The pipeline card (0018): members' duties, and the roster form.
	Duties                    []dutyRow
	RosterPrefix, RosterError string
	RosterCoders              int
	// DutyChoices are the team's agents with their duty, for the owner's
	// duty form (0050); DutyError is the form's error.
	DutyChoices []dutyRow
	DutyNames   []string
	DutyError   string
	// The team instruction (0048): the one in force, whether the viewer
	// may set it, the form as typed, past ones, and the people the owner
	// may allow to set it.
	Instruction                          *instructionView
	CanInstruct                          bool
	InstructionText, InstructionError    string
	InstructionExpires, InstructionPause string
	InstructionHistory                   []instructionView
	Instructors                          []instructorRow
	InstructionTimeZone                  string
}

// dutyRow is a member's pipeline duty on the team page. Runner says, for
// a coder, whether its owner has a runner online that takes the
// pipeline's jobs (0050).
type dutyRow struct{ Handle, Name, Duty, Runner string }

func (u *UI) teamPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderTeam(w, r, v, http.StatusOK, &teamData{}, taskForm{})
}

func (u *UI) renderTeam(w http.ResponseWriter, r *http.Request, v *viewer, status int, d *teamData, form taskForm) {
	ctx := r.Context()
	t, err := u.st.TeamFor(ctx, r.PathValue("team"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	ms, err := u.st.TeamMembers(ctx, t.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	tasks, err := u.st.ListTasks(ctx, store.TaskFilter{TeamIDs: []string{t.ID}})
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d.Team, d.URL, d.IsOwner, d.Rooms = t, teamURL(t.Slug), t.Role == "owner", t.Rooms
	if d.Name == "" && d.NameError == "" {
		d.Name = t.Name
	}
	d.TaskCount = plural(int64(len(tasks)), "task", "tasks")
	// Task cards name people as the room pages do, from the team's members.
	rc := &roomContext{ByID: map[string]store.RoomMember{}, ByHandl: map[string]store.RoomMember{}, MyTeams: map[string]bool{t.ID: true}, Team: &t}
	for _, m := range ms {
		rm := store.RoomMember{Member: m.Member, Role: m.Role}
		rc.ByID[m.ID], rc.ByHandl[m.Handle] = rm, rm
	}
	for _, m := range ms {
		row := memberRow{ID: m.ID, Handle: m.Handle, Name: m.Name, Initials: initials(m.Name, m.Handle), AvatarURL: localAvatar(m.Avatar),
			Role: m.Role, You: m.ID == v.M.ID, Agent: m.Kind == "agent"}
		if row.Name == "" {
			row.Name = "@" + m.Handle
		}
		if row.Agent {
			row.AgentURL = "/agents/" + url.PathEscape(m.Handle)
			if o, ok := rc.ByID[m.OwnerID]; ok {
				row.Owner = o.Name
			}
			if m.OwnerID == v.M.ID {
				row.Owner = "you"
			}
		}
		// The owner removes anyone; anyone may leave or take out their own agent.
		if m.Role != "owner" && (d.IsOwner || row.You || (row.Agent && m.OwnerID == v.M.ID)) {
			row.Removable = true
			row.Action = d.URL + "/members/" + url.PathEscape(m.ID) + "/remove"
		}
		d.Members = append(d.Members, row)
		if row.Agent && t.LeadID != nil && *t.LeadID == m.ID {
			lead := row
			d.Lead = &lead
		}
	}
	if warn, cands, err := u.st.TeamLeadWarning(ctx, t); err == nil {
		d.LeadChoices = leadChoices(t, cands, v)
		for _, ch := range d.LeadChoices {
			if ch.Reason != "" {
				d.LeadIneligible = append(d.LeadIneligible, ch)
			}
			if ch.Selected {
				d.LeadProblem = ch.Reason
			}
		}
		if warn == store.LeadWarnInactive && d.LeadProblem == "" {
			d.LeadProblem = "not active or no longer on the team"
		}
		d.LeadBanner = newLeadBanner(v, t, warn, cands, d.URL)
	} else {
		u.log.Warn("web: lead choices", "team", t.Slug, "err", err)
	}
	if d.Lull == 0 && d.LeadError == "" {
		d.Lull = t.LullMinutes
	}
	if d.Idle == 0 && d.LeadError == "" {
		d.Idle = t.IdleMinutes
	}
	if d.Retire == 0 && d.LeadError == "" {
		d.Retire = t.RetireAfterDays
	}
	if d.LeadError == "" {
		if t.ContextDays != nil {
			d.CtxDays = strconv.Itoa(*t.ContextDays)
		}
		if t.ContextMessages != nil {
			d.CtxMsgs = strconv.Itoa(*t.ContextMessages)
		}
	}
	if duties, err := u.st.TeamDuties(ctx, t.ID); err == nil {
		owners := map[string]string{}
		for _, m := range ms {
			owners[m.Handle] = m.OwnerID
		}
		runner := map[string]string{}
		for _, m := range d.Members {
			x := duties[m.Handle]
			if x != "" {
				row := dutyRow{Handle: m.Handle, Name: m.Name, Duty: x}
				if o := owners[m.Handle]; x == "coder" && o != "" {
					if _, ok := runner[o]; !ok {
						runner[o] = pipelineRunnerText(ctx, u.st, o)
					}
					row.Runner = runner[o]
				}
				d.Duties = append(d.Duties, row)
			}
			if m.Agent {
				d.DutyChoices = append(d.DutyChoices, dutyRow{Handle: m.Handle, Name: m.Name, Duty: x})
			}
		}
		d.DutyNames = store.Duties
	}
	d.CanInstruct = d.IsOwner || t.CanInstruct
	d.Instruction = newInstructionView(t.Instruction, v, d.CanInstruct, d.URL)
	d.InstructionTimeZone = v.Loc.String()
	if d.InstructionError == "" && t.Instruction != nil {
		d.InstructionText = t.Instruction.Text
		d.InstructionExpires = localInput(t.Instruction.ExpiresAt, v)
		d.InstructionPause = localInput(t.Instruction.PauseNewWorkAt, v)
	}
	if hist, err := u.st.InstructionHistory(ctx, t.ID, 5, v.Now); err == nil {
		for i := range hist {
			d.InstructionHistory = append(d.InstructionHistory, *newInstructionView(&hist[i], v, false, ""))
		}
	}
	if d.IsOwner {
		for _, m := range ms {
			if m.Kind == "person" && m.Role != "owner" {
				d.Instructors = append(d.Instructors, instructorRow{Handle: m.Handle, Name: nameOr(m.Name, m.Handle), Checked: m.CanInstruct})
			}
		}
	}
	if d.RosterPrefix == "" {
		d.RosterPrefix = t.Slug
		if len(d.RosterPrefix) > 12 {
			d.RosterPrefix = strings.Trim(d.RosterPrefix[:12], "-")
		}
	}
	if d.RosterCoders == 0 {
		d.RosterCoders = 2
	}
	board := u.taskBoard(r, v, rc, t.ID, tasks, d.URL, form)
	// A task is announced in one of the team's rooms; offer those the
	// viewer is in.
	for _, tr := range t.Rooms {
		if tr.RetiredAt != nil {
			continue // read-only: no new tasks there
		}
		if in, _ := u.st.IsRoomMember(ctx, tr.ID, v.M.ID); in {
			board.Rooms = append(board.Rooms, roomChoice{Slug: tr.Slug, Name: tr.Name, Selected: tr.Slug == form.Room})
		}
	}
	if len(board.Rooms) > 0 {
		board.Action = d.URL + "/tasks"
	}
	if len(board.Rows) == 0 && board.Empty == "" {
		board.Empty = "No tasks yet."
		if board.Action != "" {
			board.Empty += " Create one below."
		}
	}
	d.Board = board
	p := &page{Title: t.Name + " · Teams · Agora", Me: &v.M, Heading: t.Name, Data: d}
	if p.Side, _, err = u.sidebar(ctx, v, "", "teams"); err != nil {
		u.serverError(w, r, err)
		return
	}
	if status == http.StatusOK {
		p.Notice = flashNotice(r)
	}
	// Live: task events from the team's rooms update the board.
	cursor, _ := u.st.LatestEventID(ctx)
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, Page: "team"}
	u.render(w, r, status, "team", p)
}

// createRoster is the pipeline card's "Create this team" form: the
// recommended roster as the viewer's agents, the lead and duties set, and
// the pipeline on (0018).
func (u *UI) createRoster(w http.ResponseWriter, r *http.Request, v *viewer) {
	prefix := strings.TrimSpace(r.PostFormValue("prefix"))
	coders, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("coders")))
	if err != nil {
		coders = 0
	}
	body := map[string]any{"prefix": prefix, "coders": coders, "planner": r.PostFormValue("planner") != ""}
	res := u.apiCall(r, "POST", u.teamPath(r)+"/roster", body)
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{RosterPrefix: prefix, RosterCoders: coders, RosterError: res.Message()}, taskForm{})
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=saved#s-team-pipeline", http.StatusSeeOther)
}

// pipelineRunnerText says whether ownerID has a runner online that takes
// the pipeline's build and merge jobs.
func pipelineRunnerText(ctx context.Context, st *store.Store, ownerID string) string {
	online, pipeline, err := st.PipelineRunners(ctx, ownerID)
	switch {
	case err != nil:
		return ""
	case pipeline:
		return "its runner takes pipeline jobs"
	case online:
		return "its owner's runner is online but not started with --pipeline, or has an older kolo: builds and merges wait"
	}
	return "no runner of its owner is online: builds and merges wait"
}

// updateDuties is the pipeline card's duty form: each agent's duty, as
// PATCH /api/v1/teams/{team} {duties} (0050).
func (u *UI) updateDuties(w http.ResponseWriter, r *http.Request, v *viewer) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	duties := map[string]string{}
	for k, vs := range r.PostForm {
		if h, ok := strings.CutPrefix(k, "duty-"); ok && h != "" && len(vs) > 0 {
			duties[h] = strings.TrimSpace(vs[0])
		}
	}
	if len(duties) == 0 {
		http.Redirect(w, r, teamURL(r.PathValue("team"))+"#s-team-pipeline", http.StatusSeeOther)
		return
	}
	res := u.apiCall(r, "PATCH", u.teamPath(r), map[string]any{"duties": duties})
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{DutyError: res.Message()}, taskForm{})
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=saved#s-team-pipeline", http.StatusSeeOther)
}

// updatePipeline turns the team's pipeline on or off.
func (u *UI) updatePipeline(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "PATCH", u.teamPath(r), map[string]any{"pipeline": r.PostFormValue("pipeline") == "on"})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=saved#s-team-pipeline", http.StatusSeeOther)
}

func (u *UI) teamPath(r *http.Request) string {
	return "/api/v1/teams/" + url.PathEscape(r.PathValue("team"))
}

func (u *UI) updateTeam(w http.ResponseWriter, r *http.Request, v *viewer) {
	name := strings.TrimSpace(r.PostFormValue("name"))
	res := u.apiCall(r, "PATCH", u.teamPath(r), map[string]string{"name": name})
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{Name: name, NameError: res.Message()}, taskForm{})
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=saved#s-team-settings", http.StatusSeeOther)
}

// updateTeamLead saves the lead card: the lead agent ("" for none) and the lull
// check minutes.
func (u *UI) updateTeamLead(w http.ResponseWriter, r *http.Request, v *viewer) {
	lead := strings.TrimSpace(r.PostFormValue("lead"))
	if _, ok := r.PostForm["lead"]; !ok {
		lead = strings.TrimSpace(r.PostFormValue("pm")) // the field's name before 0069
	}
	minutes, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("lull_minutes")))
	if err != nil {
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{LeadError: "Enter the quiet time in minutes, 0 to 1440."}, taskForm{})
		return
	}
	body := map[string]any{"lead": lead, "lull_minutes": minutes}
	idle := 0
	if raw := strings.TrimSpace(r.PostFormValue("idle_minutes")); raw != "" {
		if idle, err = strconv.Atoi(raw); err != nil {
			u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{LeadError: "Enter the idle time in minutes, 0 to 1440.", Lull: minutes}, taskForm{})
			return
		}
		body["idle_minutes"] = idle
	}
	retire := 0
	// Agent context limits (0025): blank is the server's default.
	cDays, cMsgs := strings.TrimSpace(r.PostFormValue("context_days")), strings.TrimSpace(r.PostFormValue("context_messages"))
	failed := func(msg string) {
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{LeadError: msg, Lull: minutes, Idle: idle, Retire: retire, CtxDays: cDays, CtxMsgs: cMsgs}, taskForm{})
	}
	if raw := strings.TrimSpace(r.PostFormValue("retire_after_days")); raw != "" {
		if retire, err = strconv.Atoi(raw); err != nil {
			failed("Enter the quiet days before a finished work room is retired, 0 to 365.")
			return
		}
		body["retire_after_days"] = retire
	}
	if r.Form.Has("context_days") {
		body["context_days"] = nil
		if cDays != "" {
			n, err := strconv.Atoi(cDays)
			if err != nil || n < 0 || n > 365 {
				failed("Enter the days of history as a whole number, 0 to 365, or leave it blank.")
				return
			}
			body["context_days"] = n
		}
	}
	if r.Form.Has("context_messages") {
		body["context_messages"] = nil
		if cMsgs != "" {
			n, err := strconv.Atoi(cMsgs)
			if err != nil || n < 1 || n > 200 {
				failed("Enter the number of messages as a whole number, 1 to 200, or leave it blank.")
				return
			}
			body["context_messages"] = n
		}
	}
	res := u.apiCall(r, "PATCH", u.teamPath(r), body)
	if !res.OK() {
		if res.Status == http.StatusForbidden && !strings.Contains(res.Message(), "answers only") || res.Status == http.StatusNotFound && !strings.Contains(res.Message(), "handle") {
			u.apiFailure(w, r, res)
			return
		}
		failed(res.Message())
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=saved#s-team-lead", http.StatusSeeOther)
}

func (u *UI) addTeamMember(w http.ResponseWriter, r *http.Request, v *viewer) {
	who := strings.TrimSpace(r.PostFormValue("member"))
	if who == "" {
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{AddError: "Enter a handle, such as @mina or @elliot, or an email address."}, taskForm{})
		return
	}
	res := u.apiCall(r, "POST", u.teamPath(r)+"/members", map[string]string{"member": strings.TrimPrefix(who, "@")})
	if !res.OK() {
		if res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		msg := res.Message()
		if res.Status == http.StatusNotFound && strings.Contains(msg, "handle") {
			msg = "Nobody here has that handle or email. They need to sign in to Agora once."
		} else if res.Status == http.StatusNotFound {
			u.apiFailure(w, r, res)
			return
		}
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{AddValue: who, AddError: msg}, taskForm{})
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=member-added#s-team-members", http.StatusSeeOther)
}

func (u *UI) removeTeamMember(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", u.teamPath(r)+"/members/"+url.PathEscape(r.PathValue("member")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	if r.PathValue("member") == v.M.ID {
		http.Redirect(w, r, "/teams", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=member-removed#s-team-members", http.StatusSeeOther)
}

// deleteTeam compares the typed slug, then deletes through the API.
func (u *UI) deleteTeam(w http.ResponseWriter, r *http.Request, v *viewer) {
	t, err := u.st.TeamFor(r.Context(), r.PathValue("team"), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	typed := strings.TrimSpace(r.PostFormValue("confirm"))
	if typed != t.Slug {
		msg := "Type the team's name, " + t.Slug + ", exactly. The team was not deleted."
		if typed == "" {
			msg = "Type the team's name to confirm. The team was not deleted."
		}
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{ConfirmErr: msg}, taskForm{})
		return
	}
	res := u.apiCall(r, "DELETE", "/api/v1/teams/"+url.PathEscape(t.ID)+"?confirm="+url.QueryEscape(t.Slug), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/teams", http.StatusSeeOther)
}

// createTeamTask is the new-task form on a team's page: the task is
// announced in the room chosen from the team's rooms.
func (u *UI) createTeamTask(w http.ResponseWriter, r *http.Request, v *viewer) {
	f, in := readTaskForm(r, v)
	if in == nil {
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{}, f)
		return
	}
	in["team"] = r.PathValue("team")
	if f.Room != "" {
		in["room"] = f.Room
	}
	if !u.createTaskVia(r, &f, in) {
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{}, f)
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=created", http.StatusSeeOther)
}

// moveTeamTasks is the team page's "Move tasks" card: every task (or those
// with a status) the viewer may move goes to another of their teams.
func (u *UI) moveTeamTasks(w http.ResponseWriter, r *http.Request, v *viewer) {
	in := map[string]any{"from": r.PathValue("team"), "team": strings.TrimSpace(r.PostFormValue("team"))}
	if s := r.PostFormValue("status"); s != "" {
		in["status"] = s
	}
	if in["team"] == "" {
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{MoveError: "Choose a team to move the tasks to."}, taskForm{})
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/tasks/move", in)
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{MoveError: res.Message()}, taskForm{})
		return
	}
	var out struct {
		Moved   []store.Task `json:"moved"`
		Skipped []struct {
			Task    store.Task `json:"task"`
			Message string     `json:"message"`
		} `json:"skipped"`
	}
	_ = res.Decode(&out)
	if len(out.Skipped) > 0 {
		msg := plural(int64(len(out.Moved)), "task", "tasks") + " moved; " + plural(int64(len(out.Skipped)), "task was", "tasks were") + " not moved: " + out.Skipped[0].Message
		u.renderTeam(w, r, v, http.StatusUnprocessableEntity, &teamData{MoveError: msg}, taskForm{})
		return
	}
	http.Redirect(w, r, teamURL(r.PathValue("team"))+"?done=tasks-moved", http.StatusSeeOther)
}

// roomTeam is the room settings' Team card: link the room to one of the
// viewer's teams, unlink it, or make a team of the room's members.
func (u *UI) roomTeam(w http.ResponseWriter, r *http.Request, v *viewer) {
	var res apiResult
	done := "team-linked"
	switch r.PostFormValue("action") {
	case "create":
		res = u.apiCall(r, "POST", "/api/v1/teams", map[string]string{"room": r.PathValue("room")})
	case "unlink":
		res = u.apiCall(r, "PATCH", u.roomPath(r), map[string]string{"team": ""})
		done = "team-unlinked"
	default:
		team := strings.TrimSpace(r.PostFormValue("team"))
		if team == "" {
			u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{TeamError: "Choose a team."})
			return
		}
		res = u.apiCall(r, "PATCH", u.roomPath(r), map[string]string{"team": team})
	}
	if !res.OK() {
		if res.Status == http.StatusForbidden || (res.Status == http.StatusNotFound && r.PostFormValue("action") != "") {
			u.apiFailure(w, r, res)
			return
		}
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{TeamError: res.Message()})
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/settings?done="+done+"#s-team", http.StatusSeeOther)
}
