package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// The agents activity page (0038): which agents are running, queued or
// idle right now. Its data is GET /api/v1/agents/activity; agora.js reloads
// the list when an agent.run event arrives, and every 30 seconds.

type agentActivityData struct {
	Error   string
	Runners []activityRunnerView
	// Summary is the line under the runners: "2 queued · 4 idle".
	Summary string
	// Quiet is set when none of the viewer's agents is running or queued.
	Quiet        bool
	Mine, Shared []agentActivityRow
	// Recent are the viewer's agents' latest finished runs with what each
	// cost; Usage the totals over a period (0097).
	Recent []activityRunView
	Usage  *usageCard
}

type activityRunnerView struct {
	Name, Version string
	Online, Full  bool
	// Slots is "3 of 3 slots in use", or "2 runs in progress" from a kolo
	// that does not report its cap.
	Slots    string
	Draining []activityWorkerView
}

type activityWorkerView struct {
	Pid             int
	Version         string
	Runs            int
	Since, SinceISO string
}

// activityRun is one run in an activity row.
type activityRunView struct {
	ID              string
	Room, RoomURL   string
	LinkURL         string // the thread, or the message that woke it
	LinkLabel       string
	Trigger         string
	At, AtISO       string // started, queued or finished at
	For             string // how long: elapsed, waited
	Runner          string
	Worker          string // "draining worker 4410"
	Waiting         string
	WaitCode        string
	Result          string
	CancelAction    string
	CancelQuestion  string
	ResultIsFailure bool
	// Next and Decision are a task run's next step and what Agora did
	// when it ended, with why (0060): "continue", "woke the lead (…)".
	Next, Decision string
	// Progress is a running run's last report (0064).
	Progress *progressView
	// Agent is the run's agent (in Recent); Usage what the run cost (0097).
	Agent, AgentURL string
	Usage           *usageView
}

// progressView is a running run's last report_progress (0064), on the
// activity page and the task card.
type progressView struct {
	// Line is "doing: … · ETA ~12 min · last report 3 min ago".
	Line string
	// Overdue: 15 minutes or more past its ETA. Shown, never stopped.
	Overdue bool
}

// minutes is a duration in whole minutes, at least 1, for the progress
// line: "3 min".
func minutes(d time.Duration) string {
	return strconv.Itoa(max(1, int((d+30*time.Second)/time.Minute))) + " min"
}

func progressViewOf(p *store.RunProgress, now time.Time) *progressView {
	if p == nil {
		return nil
	}
	parts := []string{"doing: " + p.Doing}
	if p.Percent != nil {
		parts = append(parts, strconv.Itoa(*p.Percent)+"%")
	}
	if p.ETAAt != nil {
		if left := p.ETAAt.Sub(now); left > 0 {
			parts = append(parts, "ETA ~"+minutes(left))
		} else {
			parts = append(parts, "ETA passed "+minutes(-left)+" ago")
		}
	}
	ago := now.Sub(p.At)
	if ago < time.Minute {
		parts = append(parts, "last report just now")
	} else {
		parts = append(parts, "last report "+minutes(ago)+" ago")
	}
	return &progressView{Line: strings.Join(parts, " · "), Overdue: p.Overdue(now)}
}

// endActions says what Agora did when a task run ended (0060).
var endActions = map[string]string{
	"continue": "queued a continue run", "review": "handed on for review", "blocked": "blocked: woke the lead",
	"waiting": "waiting", "done": "done", "wake_pm": "woke the lead", "notify_owner": "told the owner", "leave": "left it for now",
}

// decisionText is a run end's decision in words, with who decided and why.
func decisionText(x store.ActivityRun) string {
	if x.EndAction == "" || x.EndAction == "none" {
		return ""
	}
	what := endActions[x.EndAction]
	if what == "" {
		what = x.EndAction
	}
	by := map[string]string{"laya": "Laya", "agent": "its next step", "status": "the task's status", "fallback": "fallback", "limit": "limit"}[x.EndBy]
	if by != "" {
		what += " (" + by
		if x.EndReason != "" {
			what += ": " + x.EndReason
		}
		what += ")"
	}
	return what
}

type agentActivityRow struct {
	Handle, Name, Initials, AvatarURL, URL string
	Mine                                   bool
	Owner                                  string
	State                                  string
	Running                                *activityRunView
	Queued                                 []activityRunView
	Last                                   *activityRunView
	BusyIn, BusyInURL                      string
	RunnerName                             string
	// Pinned names the runner the agent is pinned to (0067);
	// MissingRuntime: it lacks the agent's runtime.
	Pinned         string
	MissingRuntime bool
	// Held is work a team instruction's pause holds back (0048).
	Held []heldView
	// Warnings are its full-access warnings (0107), compact.
	Warnings []warningView
}

// heldView is a wake held by a team's pause, on the activity page.
type heldView struct {
	Title, URL, Room, RoomURL, Team, What string
}

// waitText says why a queued run waits, in words.
func waitText(why string) string {
	switch why {
	case store.WaitNoSlot:
		return "no free slot: the runner is at its cap"
	case store.WaitAgentBusy:
		return "already running elsewhere (one run at a time)"
	case store.WaitNoRunner:
		return "no runner online"
	case store.WaitDisabled:
		return "the agent is disabled"
	case store.WaitClaiming:
		return "a runner is picking it up"
	case store.WaitPaused:
		return "paused by team instruction"
	}
	return why
}

// span is a short duration: 45s, 12m, 3h 10m, 2d.
func span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(max(0, int(d.Seconds()))) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		h, m := int(d.Hours()), int(d.Minutes())%60
		if m > 0 && h < 10 {
			return fmt.Sprintf("%dh %dm", h, m)
		}
		return strconv.Itoa(h) + "h"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

func runView(x store.ActivityRun, now time.Time) activityRunView {
	v := activityRunView{ID: x.ID, Room: x.Room.Slug, RoomURL: "/r/" + url.PathEscape(x.Room.Slug), Trigger: x.Reason,
		Runner: x.Runner, Waiting: waitText(x.Waiting), WaitCode: x.Waiting, Result: x.Result, ResultIsFailure: x.Result == "failed",
		Next: x.NextStep, Decision: decisionText(x), Progress: progressViewOf(x.Progress, now), Usage: usageViewOf(x.Usage)}
	if x.Agent != "" {
		v.Agent, v.AgentURL = x.Agent, "/agents/"+url.PathEscape(x.Agent)
	}
	switch {
	case x.ThreadID != nil:
		v.LinkURL, v.LinkLabel = v.RoomURL+"/t/"+url.PathEscape(*x.ThreadID), "thread"
	case x.MessageID != nil:
		v.LinkURL, v.LinkLabel = v.RoomURL+"#m-"+url.PathEscape(*x.MessageID), "message"
	}
	at := x.CreatedAt
	switch {
	case x.FinishedAt != nil:
		at = *x.FinishedAt
		v.For = span(now.Sub(at)) + " ago"
	case x.StartedAt != nil:
		at = *x.StartedAt
		v.For = span(now.Sub(at))
	default:
		v.For = span(now.Sub(at))
	}
	v.At, v.AtISO = when(at.In(now.Location()), now), at.UTC().Format(time.RFC3339)
	if x.Worker != nil && x.Worker.State != "" && x.Worker.State != "active" {
		v.Worker = x.Worker.State + " worker " + strconv.Itoa(x.Worker.Pid)
	}
	if x.FinishedAt == nil {
		v.CancelAction = "/agents/runs/" + url.PathEscape(x.ID) + "/cancel"
	}
	return v
}

func activityOf(act store.Activity, now time.Time) *agentActivityData {
	d := &agentActivityData{}
	for _, u := range act.Runners {
		rv := activityRunnerView{Name: u.Name, Version: u.Version, Online: u.Online, Full: u.Full()}
		if u.Concurrency > 0 {
			rv.Slots = fmt.Sprintf("%d of %d slots in use", u.Running, u.Concurrency)
		} else {
			rv.Slots = plural(int64(u.Running), "run", "runs") + " in progress"
		}
		for _, w := range u.Workers {
			if w.State == "active" {
				continue
			}
			wv := activityWorkerView{Pid: w.Pid, Version: w.Version, Runs: len(w.Runs)}
			if w.DrainStarted != nil {
				wv.Since, wv.SinceISO = span(now.Sub(*w.DrainStarted)), w.DrainStarted.UTC().Format(time.RFC3339)
			}
			rv.Draining = append(rv.Draining, wv)
		}
		d.Runners = append(d.Runners, rv)
	}
	n := act.Counts
	parts := []string{fmt.Sprintf("%d running", n.Running), fmt.Sprintf("%d queued", n.Queued), fmt.Sprintf("%d idle", n.Idle)}
	if n.Offline > 0 {
		parts = append(parts, fmt.Sprintf("%d offline", n.Offline))
	}
	if n.Disabled > 0 {
		parts = append(parts, fmt.Sprintf("%d disabled", n.Disabled))
	}
	d.Summary = strings.Join(parts, " · ")
	d.Quiet = n.Running == 0 && n.Queued == 0
	for _, a := range act.Agents {
		row := agentActivityRow{Handle: a.Handle, Name: a.Name, Initials: initials(a.Name, a.Handle), AvatarURL: localAvatar(a.Avatar),
			URL: "/agents/" + url.PathEscape(a.Handle), Mine: a.Mine, Owner: a.Owner.Handle, State: a.State}
		if row.Name == "" {
			row.Name = "@" + a.Handle
		}
		row.Warnings = warningViews(a.Warnings, a.Handle, "/agents/activity", true)
		if a.Runner != nil {
			row.RunnerName = a.Runner.Name
			if a.Runner.Pinned {
				row.Pinned = orStr(a.Runner.Name, "a runner that is gone")
				row.MissingRuntime = a.Runner.MissingRuntime
			}
		}
		if a.Running != nil {
			v := runView(*a.Running, now)
			v.CancelQuestion = "Stop @" + a.Handle + "'s run in #" + v.Room + "? The runner stops it within a minute and the room is told it was cancelled."
			row.Running = &v
		}
		for _, q := range a.Queued {
			v := runView(q, now)
			v.CancelQuestion = "Cancel this queued run of @" + a.Handle + " in #" + v.Room + "? It never starts."
			row.Queued = append(row.Queued, v)
		}
		if a.Last != nil {
			v := runView(*a.Last, now)
			row.Last = &v
		}
		for _, h := range a.Held {
			hv := heldView{Title: h.Title, Room: h.Room.Slug, RoomURL: "/r/" + url.PathEscape(h.Room.Slug), Team: h.Team, What: "assignment"}
			hv.URL = hv.RoomURL + "/t/" + url.PathEscape(h.MessageID)
			if h.Kind == "route" {
				hv.What = "pipeline step at " + h.Status
			}
			row.Held = append(row.Held, hv)
		}
		if a.BusyIn != nil {
			row.BusyIn, row.BusyInURL = a.BusyIn.Slug, "/r/"+url.PathEscape(a.BusyIn.Slug)
		}
		if a.Mine {
			d.Mine = append(d.Mine, row)
		} else {
			d.Shared = append(d.Shared, row)
		}
	}
	for _, x := range act.Recent {
		d.Recent = append(d.Recent, runView(x, now))
	}
	return d
}

// loadActivity asks the API what the viewer's agents are doing.
func (u *UI) loadActivity(r *http.Request) (store.Activity, apiResult) {
	var act store.Activity
	res := u.apiCall(r, "GET", "/api/v1/agents/activity", nil)
	if res.OK() {
		_ = res.Decode(&act)
	}
	return act, res
}

func (u *UI) agentActivityPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	side, _, err := u.sidebar(r.Context(), v, "", "agents")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	act, res := u.loadActivity(r)
	d := activityOf(act, v.Now.In(v.Loc))
	if !res.OK() {
		d.Error = "Agora could not load your agents' activity: " + res.Message()
	}
	d.Usage = u.loadUsageCard(r, v, "/agents/activity", nil, true)
	p := &page{Title: "Activity · Agents · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: d}
	switch r.URL.Query().Get("done") {
	case "cancelled":
		p.Notice = &notice{Kind: "success", Title: "Run cancelled.", Text: "A running run stops at the runner's next check, within a minute."}
	case "finished":
		p.Notice = &notice{Kind: "warning", Title: "That run had already finished."}
	}
	// Live: agent.run events for the viewer's agents reload the list.
	cursor, _ := u.st.LatestEventID(r.Context())
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, Page: "agent-activity"}
	u.render(w, r, http.StatusOK, "agents_activity", p)
}

// cancelAgentRun cancels a queued or running run, then goes back to the
// activity page.
func (u *UI) cancelAgentRun(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", "/api/v1/runs/"+url.PathEscape(r.PathValue("id"))+"/cancel", map[string]any{})
	switch {
	case res.OK():
		http.Redirect(w, r, "/agents/activity?done=cancelled", http.StatusSeeOther)
	case res.Status == http.StatusConflict:
		http.Redirect(w, r, "/agents/activity?done=finished", http.StatusSeeOther)
	default:
		u.apiFailure(w, r, res)
	}
}

// busyBadges maps an agent's handle to its busy badge on the Agents list:
// "running in #room", "queued" or "busy".
func busyBadges(act store.Activity) map[string]agentBusy {
	out := map[string]agentBusy{}
	for _, a := range act.Agents {
		switch {
		case a.State == store.ActivityRunning && a.Running != nil:
			out[a.Handle] = agentBusy{State: "running", Room: a.Running.Room.Slug}
		case a.State == store.ActivityQueued:
			out[a.Handle] = agentBusy{State: "queued"}
		case a.State == store.ActivityBusy:
			b := agentBusy{State: "busy"}
			if a.BusyIn != nil {
				b.Room = a.BusyIn.Slug
			}
			out[a.Handle] = b
		}
	}
	return out
}

// agentBusy is the busy badge on an agent's row or card.
type agentBusy struct {
	State string // running, queued, busy
	Room  string
}
