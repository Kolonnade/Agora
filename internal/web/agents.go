package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/agentrisk"
	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/voice"
)

// Hosted agents: members backed by a coding-agent CLI. Every read and change
// goes through /api/v1/agents, so the page sees exactly what the API allows.

// --- API shapes ---

type apiRef struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Slug   string `json:"slug"`
	Name   string `json:"name"`
}

type apiAgent struct {
	ID            string     `json:"id"`
	Handle        string     `json:"handle"`
	Name          string     `json:"name"`
	Avatar        string     `json:"avatar"`
	Status        string     `json:"status"`
	DeletedAt     *time.Time `json:"deleted_at"`
	Owner         apiRef     `json:"owner"`
	Runtime       string     `json:"runtime"`
	Model         string     `json:"model"`
	Role          string     `json:"role"`
	Effort        string     `json:"effort"`
	ImageModel    string     `json:"image_model"`
	Instructions  string     `json:"instructions"`
	Scopes        []string   `json:"scopes"`
	Access        string     `json:"access"`
	MentionPolicy string     `json:"mention_policy"`
	Shared        bool       `json:"shared"`
	ShareSteps    bool       `json:"share_steps"`
	MaxRunsPerDay int        `json:"max_runs_per_day"`
	RunsToday     int        `json:"runs_today"`
	Rooms         []apiRef   `json:"rooms"`
	Runner        *struct {
		Online bool       `json:"online"`
		Name   string     `json:"name"`
		SeenAt *time.Time `json:"seen_at"`
		// The runner the agent is pinned to (0067).
		Pinned         bool                     `json:"pinned"`
		KeyID          string                   `json:"key_id"`
		MissingRuntime bool                     `json:"missing_runtime"`
		Environment    *store.RunnerEnvironment `json:"environment"`
		Notes          string                   `json:"notes"`
	} `json:"runner"`
	// The active profile and all of them (0037).
	ActiveProfile string       `json:"active_profile"`
	Profiles      []apiProfile `json:"profiles"`
	// Warnings are its full-access warnings (0107), for its owner.
	Warnings []agentrisk.Warning `json:"warnings"`
}

// apiRun is one row of GET /agents/{agent}/runs. The room may be an object
// or an id.
type apiRun struct {
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	Reason         string     `json:"reason"`
	Error          string     `json:"error"`
	Attempts       int        `json:"attempts"`
	Room           flexRef    `json:"room"`
	RoomID         string     `json:"room_id"`
	ThreadID       *string    `json:"thread_id"`
	MessageID      string     `json:"message_id"`
	ReplyMessageID *string    `json:"reply_message_id"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
	// Usage is what the run cost (0097).
	Usage *store.RunUsage `json:"usage"`
}

// flexRef decodes either {"id","slug","name"} or a bare slug.
type flexRef struct{ apiRef }

func (f *flexRef) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		f.Slug = s
		return nil
	}
	return json.Unmarshal(b, &f.apiRef)
}

// runtimeInfo is one runtime from GET /agents/runtimes.
type runtimeInfo struct {
	Name          string
	Label         string
	Models        []string
	Efforts       []string
	ModelHint     string
	DefaultModel  string
	DefaultEffort string
	Online        bool
	// ModelInfo details some of Models (OpenCode's OpenRouter models), and
	// ModelsStale says a runner reported its last good list (0093).
	ModelInfo   map[string]api.ModelInfo
	ModelsStale bool
}

// fallbackRuntimes is used when the runtimes endpoint does not answer, so
// the form still works.
var fallbackRuntimes = []runtimeInfo{
	{Name: "claude", Label: "Claude Code", Efforts: []string{"low", "medium", "high", "xhigh", "max"}},
	{Name: "codex", Label: "Codex", Efforts: []string{"minimal", "low", "medium", "high", "xhigh"}},
	{Name: "opencode", Label: "OpenCode"},
}

// decodeRuntimes reads the runtimes answer. A runtime is online when an
// online runner reports it.
func decodeRuntimes(body []byte) []runtimeInfo {
	var out struct {
		Runtimes []api.Runtime `json:"runtimes"`
		Runners  []struct {
			Online   bool            `json:"online"`
			Runtimes json.RawMessage `json:"runtimes"`
		} `json:"runners"`
	}
	if json.Unmarshal(body, &out) != nil {
		return nil
	}
	online := map[string]bool{}
	for _, rn := range out.Runners {
		if !rn.Online {
			continue
		}
		var m map[string]json.RawMessage
		if json.Unmarshal(rn.Runtimes, &m) == nil {
			for k := range m {
				online[k] = true
			}
			continue
		}
		var l []string
		if json.Unmarshal(rn.Runtimes, &l) == nil {
			for _, k := range l {
				online[k] = true
			}
		}
	}
	var rs []runtimeInfo
	for _, rt := range out.Runtimes {
		ri := runtimeInfo{Name: rt.ID, Label: rt.Name, Models: rt.Models, Efforts: rt.Efforts, ModelHint: rt.ModelHint,
			DefaultModel: rt.DefaultModel, DefaultEffort: rt.DefaultEffort, Online: online[rt.ID], ModelsStale: rt.ModelsStale}
		if len(rt.ModelInfo) > 0 {
			ri.ModelInfo = map[string]api.ModelInfo{}
			for _, m := range rt.ModelInfo {
				ri.ModelInfo[m.ID] = m
			}
		}
		if ri.Label == "" {
			ri.Label = ri.Name
		}
		rs = append(rs, ri)
	}
	return rs
}

func (u *UI) runtimes(r *http.Request) []runtimeInfo {
	rs, _ := u.runtimesAndRunners(r)
	return rs
}

// runtimesAndRunners returns the runtimes and the viewer's runners.
func (u *UI) runtimesAndRunners(r *http.Request) ([]runtimeInfo, []apiRunner) {
	res := u.apiCall(r, "GET", "/api/v1/agents/runtimes", nil)
	if !res.OK() {
		return fallbackRuntimes, nil
	}
	var out struct {
		Runners []apiRunner `json:"runners"`
	}
	_ = json.Unmarshal(res.Body, &out)
	if rs := decodeRuntimes(res.Body); len(rs) > 0 {
		return rs, out.Runners
	}
	return fallbackRuntimes, out.Runners
}

// listAgents returns the agents the viewer can see.
func (u *UI) listAgents(r *http.Request) ([]apiAgent, apiResult) {
	return u.listAgentsAt(r, "/api/v1/agents")
}

func (u *UI) listAgentsAt(r *http.Request, path string) ([]apiAgent, apiResult) {
	res := u.apiCall(r, "GET", path, nil)
	if !res.OK() {
		return nil, res
	}
	var out struct {
		Agents []apiAgent `json:"agents"`
	}
	_ = res.Decode(&out)
	return out.Agents, res
}

func (u *UI) getAgent(r *http.Request, ref string) (apiAgent, apiResult) {
	res := u.apiCall(r, "GET", "/api/v1/agents/"+url.PathEscape(ref), nil)
	var a apiAgent
	if !res.OK() {
		return a, res
	}
	var wrap struct {
		Agent *apiAgent `json:"agent"`
	}
	if res.Decode(&wrap) == nil && wrap.Agent != nil {
		return *wrap.Agent, res
	}
	_ = res.Decode(&a)
	return a, res
}

// --- views ---

type agentRow struct {
	Handle, Name, Initials, AvatarURL string
	Runtime, Model, Effort            string
	ImageModel                        string // its image model (0096), "" for none
	Role                              string
	Status                            string
	Disabled                          bool
	Deleted                           string // when it was deleted (0081), or ""
	Online                            bool
	RunnerName                        string
	Rooms                             []apiRef
	Owner                             string
	Mine                              bool
	Shared                            bool
	URL                               string
	MaxRunsPerDay, RunsToday          int
	// Busy is the "running in #room" or "queued" badge (0038).
	Busy agentBusy
	// Profile names the active profile when the agent has several (0037).
	Profile string
	// Pinned names the runner the agent is pinned to (0067), and
	// RunnerText says how its runner is: "runner online", "pinned to
	// yoyo, offline". PinWarning is set when the pinned runner lacks its
	// runtime; EnvSummary and Notes describe the pinned runner's computer
	// (the owner's view only).
	Pinned, RunnerText, PinWarning string
	EnvSummary, Notes              string
	// Warnings are its full-access warnings not dismissed (0107), compact.
	Warnings []warningView
}

func agentRowOf(a apiAgent, meID string) agentRow {
	row := agentRow{Handle: a.Handle, Name: a.Name, Initials: initials(a.Name, a.Handle), AvatarURL: localAvatar(a.Avatar),
		Runtime: a.Runtime, Model: orDefault(a.Model), Effort: orDefault(a.Effort), ImageModel: a.ImageModel, Role: a.Role, Status: a.Status, Disabled: a.Status != "" && a.Status != "active",
		Rooms: a.Rooms, Owner: a.Owner.Handle, Mine: a.Owner.ID == meID, Shared: a.Shared, URL: "/agents/" + url.PathEscape(a.Handle),
		MaxRunsPerDay: a.MaxRunsPerDay, RunsToday: a.RunsToday}
	if row.Name == "" {
		row.Name = "@" + a.Handle
	}
	if a.DeletedAt != nil {
		row.Status = "deleted"
		row.Deleted = a.DeletedAt.Format("Jan 2, 2006")
	}
	row.RunnerText = "runner offline"
	if a.Runner != nil {
		row.Online = a.Runner.Online
		row.RunnerName = a.Runner.Name
		if row.Online {
			row.RunnerText = "runner online"
		}
		if a.Runner.Pinned {
			row.Pinned = orStr(a.Runner.Name, "a runner that is gone")
			row.RunnerText = pinText(row.Pinned, a.Runner.Online, a.Runner.MissingRuntime, a.Runtime)
			if a.Runner.MissingRuntime {
				row.PinWarning = row.Pinned + " doesn't report " + a.Runtime + ", the agent's runtime, so its runs wait. Install and sign in to " + a.Runtime + " there, switch to a profile it has, or run it on another runner."
			}
			row.EnvSummary = a.Runner.Environment.Summary()
			row.Notes = a.Runner.Notes
		}
	}
	if len(a.Profiles) > 1 {
		row.Profile = a.ActiveProfile
	}
	row.Warnings = warningViews(a.Warnings, a.Handle, row.URL, true)
	return row
}

// pinText is a pinned agent's runner state: "pinned to yoyo, online".
func pinText(name string, online, missing bool, runtime string) string {
	switch {
	case missing:
		return "pinned to " + name + ", which lacks " + runtime
	case online:
		return "pinned to " + name + ", online"
	}
	return "pinned to " + name + ", offline"
}

func orStr(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// sentence capitalizes s and ends it with a period.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// A leading machine value such as "lmstudio/…" keeps its spelling.
	if first, _, _ := strings.Cut(s, " "); !strings.ContainsAny(first, "/:_") {
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

func orDefault(s string) string {
	if s == "" {
		return "default"
	}
	return s
}

type agentsData struct {
	Mine, Shared []agentRow
	// Deleted are the viewer's deleted agents (0081), listed apart.
	Deleted []agentRow
	Error   string
	// Offline is set when one of the viewer's active agents has no runner
	// online, to point at the runners page.
	Offline bool
	// View is "list" or "grid" (0039): the viewer's agents_view pref.
	View string
	// NoArtifacts counts the viewer's active agents without artifact
	// scopes, which "Enable artifacts for all my agents" would give (0090).
	NoArtifacts int
}

func (u *UI) agentsPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	// The List and Grid toggle is a pair of links, so it works without
	// JavaScript: ?view= saves the pref and comes back to the page.
	view := r.URL.Query().Get("view")
	if view == "list" || view == "grid" {
		if res := u.apiCall(r, "PATCH", "/api/v1/me/prefs", map[string]string{"agents_view": view}); res.OK() {
			http.Redirect(w, r, "/agents", http.StatusSeeOther)
			return
		}
	} else {
		view = store.DefaultPrefs.AgentsView
		if prefs, err := u.st.Prefs(r.Context(), v.M.ID); err == nil && prefs.AgentsView != "" {
			view = prefs.AgentsView
		}
	}
	side, _, err := u.sidebar(r.Context(), v, "", "agents")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d := &agentsData{View: view}
	agents, res := u.listAgentsAt(r, "/api/v1/agents?deleted=1")
	if !res.OK() {
		d.Error = "Agora could not list agents: " + res.Message()
	}
	var busy map[string]agentBusy
	if act, res := u.loadActivity(r); res.OK() {
		busy = busyBadges(act)
	}
	for _, a := range agents {
		row := agentRowOf(a, v.M.ID)
		row.Busy = busy[a.Handle]
		row.Warnings = withBack(row.Warnings, "/agents")
		if lacksArtifacts(a, row) {
			d.NoArtifacts++
		}
		if a.DeletedAt != nil {
			// Deleted agents (0081) wait out of the way, restorable.
			if row.Mine {
				d.Deleted = append(d.Deleted, row)
			}
			continue
		}
		if row.Mine {
			if !row.Online && !row.Disabled {
				d.Offline = true
			}
			d.Mine = append(d.Mine, row)
		} else {
			d.Shared = append(d.Shared, row)
		}
	}
	p := &page{Title: "Agents · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: d}
	p.Notice = agentNotice(r)
	u.render(w, r, http.StatusOK, "agents", p)
}

func agentNotice(r *http.Request) *notice {
	switch r.URL.Query().Get("done") {
	case "created":
		return &notice{Kind: "success", Title: "Agent created.", Text: "Add it to a room below, then mention it there to hand it work. A runner must be online for it to answer."}
	case "saved":
		return &notice{Kind: "success", Title: "Changes saved.", Text: "Runs that start from now on use them."}
	case "disabled":
		return &notice{Kind: "success", Title: "Agent disabled.", Text: "Mentions no longer wake it, and its run tokens stopped working."}
	case "active":
		return &notice{Kind: "success", Title: "Agent enabled.", Text: "Mentions in its rooms wake it again."}
	case "deleted":
		return &notice{Kind: "success", Title: "Agent deleted.", Text: "It was disabled and removed from every room, and is listed under Deleted at the bottom of this page. Its messages stay."}
	case "avatar":
		return &notice{Kind: "success", Title: "Avatar updated."}
	case "artifacts":
		return artifactsNotice(r)
	case "prefs":
		return &notice{Kind: "success", Title: "Saved.", Text: "Message boxes use your send key once their page reloads."}
	case "details":
		return &notice{Kind: "success", Title: "Name and handle saved.", Text: "People see the change on their next page load. A handle you changed away from stays reserved for you for 30 days."}
	case "theme":
		return &notice{Kind: "success", Title: "Theme saved.", Text: "Your other open pages switch to it too."}
	case "notify":
		return &notice{Kind: "success", Title: "Saved.", Text: "New messages notify you at this level while you're away."}
	case "push-removed":
		return &notice{Kind: "success", Title: "Device removed.", Text: "It gets no more push notifications from Agora."}
	case "push-on":
		return &notice{Kind: "success", Title: "Notifications are on for this device.", Text: "While you're away, new messages arrive here as one notification."}
	case "avatar-removed":
		return &notice{Kind: "success", Title: "Avatar removed.", Text: "Initials show in its place."}
	case "room-added":
		return &notice{Kind: "success", Title: "Added to the room.", Text: "Mention it there to hand it work."}
	case "room-removed":
		return &notice{Kind: "success", Title: "Removed from the room.", Text: "Its messages there stay."}
	case "profile":
		return &notice{Kind: "success", Title: "Profile switched.", Text: "Its next run uses it, in a fresh CLI session. A run in progress finishes with the profile it started with."}
	case "profile-added":
		return &notice{Kind: "success", Title: "Profile added.", Text: "Choose it under Profiles to switch to it."}
	case "profile-saved":
		return &notice{Kind: "success", Title: "Profile saved.", Text: "If it is the active one, runs that start from now on use it."}
	case "profile-removed":
		return &notice{Kind: "success", Title: "Profile removed."}
	case "risk-fixed":
		return &notice{Kind: "success", Title: "Changes saved.", Text: "Runs that start from now on use them."}
	case "risk-dismissed":
		return &notice{Kind: "success", Title: "Warning hidden for 7 days.", Text: "It comes back sooner if the agent's setup gets riskier. kolo doctor still lists it."}
	}
	return nil
}

// --- the form ---

type agentForm struct {
	New           bool
	Handle        string // the agent's current handle, for edit actions
	Name          string
	NewHandle     string
	Role          string
	Runtime       string
	Model         string
	Effort        string
	Instructions  string
	Access        string
	MentionPolicy string
	Shared        bool
	ShareSteps    bool
	MaxRunsPerDay string // as typed; empty or 0 is unlimited
	Scopes        map[string]bool
	// AllowShared shows the sharing setting (ALLOW_SHARED_AGENTS).
	AllowShared bool

	Error string
	Field string

	Runtimes    []runtimeOption
	Efforts     []string
	ScopeList   []scopeOption
	Current     runtimeOption
	ModelGroups []modelGroup // the chosen runtime's models, with the saved one selected
	CustomModel string       // a saved model the list does not know

	// Runner is the key id of the runner it is pinned to, "" for any
	// (0067). ShowRunner: the viewer is its owner, so the form offers
	// Runners, theirs.
	Runner     string
	ShowRunner bool
	Runners    []runnerOption
	// RunnerWarning says the chosen runner lacks the agent's runtime.
	RunnerWarning string

	// ImageModel is the agent's image model (0096), "" for none.
	// ImageGroups are OpenRouter's image models by author, with it
	// selected; CustomImageModel keeps one the list doesn't have, and
	// ImageWarning says why the list is missing. ShowImage: the form
	// posted has the field, so saving sends it.
	ImageModel       string
	ImageGroups      []modelGroup
	ImageCount       int
	CustomImageModel string
	ImageWarning     string
	ShowImage        bool
}

// runnerOption is one of the owner's runners in the form's "Run on" list.
type runnerOption struct {
	KeyID, Name string
	Online      bool
	// Has: it reports the agent's runtime; Runtimes lists those it reports.
	Has      bool
	Runtimes string
	Selected bool
}

// fillRunners lists the owner's runners for the "Run on" choice, marking
// those with the form's runtime.
func (f *agentForm) fillRunners(rs []apiRunner, runtime string) {
	f.Runners = nil
	f.RunnerWarning = ""
	for _, rn := range rs {
		var m map[string]json.RawMessage
		_ = json.Unmarshal(rn.Runtimes, &m)
		var names []string
		for k := range m {
			names = append(names, k)
		}
		slices.Sort(names)
		_, has := m[runtime]
		o := runnerOption{KeyID: rn.KeyID, Name: orStr(rn.Name, rn.Hostname), Online: rn.Online, Has: has,
			Runtimes: strings.Join(names, ", "), Selected: rn.KeyID == f.Runner}
		if o.Selected && !has {
			f.RunnerWarning = o.Name + " doesn't report " + runtime + ", the agent's runtime: its runs wait until it does."
		}
		f.Runners = append(f.Runners, o)
	}
}

// modelGroup is an <optgroup> of models from one provider (or, for
// OpenRouter, one author), or the ungrouped models when Label is empty.
type modelGroup struct {
	Label  string
	Models []modelOpt
}

type modelOpt struct {
	Value    string
	Label    string // the name, context and price when the runner gave them
	Selected bool
	info     *api.ModelInfo
}

// groupModels groups models by provider (the part before "/"): models with
// no provider first, ungrouped, in their given order; then lmstudio, the
// other providers by name, and OpenRouter's models by author
// ("OpenRouter · anthropic", with the ~ of its "latest" aliases dropped),
// authors by name. Within an author the newest come first, then by name;
// other providers' models are by ID.
func groupModels(models []string, info map[string]api.ModelInfo, selected string) []modelGroup {
	var plain modelGroup
	byKey := map[string]*modelGroup{}
	var keys []string
	for _, m := range models {
		o := modelOpt{Value: m, Label: m, Selected: m == selected}
		prov, rest, ok := strings.Cut(m, "/")
		if !ok {
			plain.Models = append(plain.Models, o)
			continue
		}
		key, label := "1"+prov, prov
		switch {
		case prov == "lmstudio":
			key = "0"
		case prov == "openrouter":
			author, _, _ := strings.Cut(rest, "/")
			author = strings.TrimPrefix(author, "~")
			key, label = "2"+author, "OpenRouter · "+author
			if d, ok := info[m]; ok {
				o.info = &d
				o.Label = modelLabel(d, m)
			}
		}
		g := byKey[key]
		if g == nil {
			g = &modelGroup{Label: label}
			byKey[key] = g
			keys = append(keys, key)
		}
		g.Models = append(g.Models, o)
	}
	slices.Sort(keys)
	var out []modelGroup
	if len(plain.Models) > 0 {
		out = append(out, plain)
	}
	for _, k := range keys {
		g := byKey[k]
		slices.SortStableFunc(g.Models, compareModels)
		out = append(out, *g)
	}
	return out
}

// compareModels orders described models newest first, then by name, before
// the others by ID.
func compareModels(a, b modelOpt) int {
	switch {
	case a.info != nil && b.info == nil:
		return -1
	case a.info == nil && b.info != nil:
		return 1
	case a.info != nil:
		if c := strings.Compare(b.info.Released, a.info.Released); c != 0 {
			return c
		}
		if c := strings.Compare(strings.ToLower(a.info.Name), strings.ToLower(b.info.Name)); c != 0 {
			return c
		}
	}
	return strings.Compare(a.Value, b.Value)
}

// modelLabel is "Claude Fable Latest — 1M ctx · $8/$40": the model's name,
// context and price in US dollars per million input/output tokens.
func modelLabel(m api.ModelInfo, id string) string {
	name := m.Name
	if name == "" {
		name = id[strings.LastIndexByte(id, '/')+1:]
	}
	var parts []string
	if m.Context > 0 {
		parts = append(parts, tokenCount(m.Context)+" ctx")
	}
	if m.Cost != nil {
		if m.Cost.Input == 0 && m.Cost.Output == 0 {
			parts = append(parts, "free")
		} else {
			parts = append(parts, dollars(m.Cost.Input)+"/"+dollars(m.Cost.Output))
		}
	}
	if len(parts) == 0 {
		return name
	}
	return name + " — " + strings.Join(parts, " · ")
}

// tokenCount is 1000000 as "1M", 1048576 as "1M", 262144 as "262K".
func tokenCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return strconv.FormatFloat(math.Round(float64(n)/100_000)/10, 'f', -1, 64) + "M"
	case n >= 1000:
		return strconv.FormatInt((n+500)/1000, 10) + "K"
	}
	return strconv.FormatInt(n, 10)
}

// dollars is a price with at most two decimals, or two significant digits
// under 10 cents: $8, $0.25, $0.07.
func dollars(v float64) string {
	if v >= 0.1 {
		return "$" + strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	}
	return "$" + strconv.FormatFloat(v, 'g', 2, 64)
}

type runtimeOption struct {
	Name, Label   string
	Models        []string
	Groups        []modelGroup // for the script to copy when the runtime changes
	Efforts       string       // space separated, for the script
	ModelHint     string
	DefaultModel  string
	DefaultEffort string
	Online        bool
	Selected      bool
}

func (f *agentForm) fill(rs []runtimeInfo) {
	if f.Runtime == "" {
		f.Runtime = "claude"
	}
	f.Runtimes = nil
	for _, ri := range rs {
		hint := sentence(ri.ModelHint)
		if ri.ModelsStale {
			hint += " A runner couldn't list the models just now, so this is the last list it had."
		}
		o := runtimeOption{Name: ri.Name, Label: ri.Label, Models: ri.Models, Efforts: strings.Join(ri.Efforts, " "), ModelHint: strings.TrimSpace(hint),
			DefaultModel: ri.DefaultModel, DefaultEffort: ri.DefaultEffort, Online: ri.Online, Selected: ri.Name == f.Runtime,
			Groups: groupModels(ri.Models, ri.ModelInfo, "")}
		if o.Selected {
			f.Efforts = ri.Efforts
			f.Current = o
			f.ModelGroups = groupModels(ri.Models, ri.ModelInfo, f.Model)
			if f.Model != "" && !slices.Contains(ri.Models, f.Model) {
				// Keep a model the list does not know, so saving does not drop it.
				f.CustomModel = f.Model
			}
		}
		f.Runtimes = append(f.Runtimes, o)
	}
	if f.Effort != "" && !slices.Contains(f.Efforts, f.Effort) {
		// Keep a value the runtime list does not know, so saving does not drop it.
		f.Efforts = append(append([]string(nil), f.Efforts...), f.Effort)
	}
	if f.Scopes == nil {
		f.Scopes = map[string]bool{}
	}
	f.ScopeList = nil
	for _, s := range authz.AllScopes {
		if !authz.ValidAgentScope(string(s)) {
			continue
		}
		f.ScopeList = append(f.ScopeList, scopeOption{Value: string(s), ID: "scope-" + strings.ReplaceAll(string(s), ":", "-"),
			Hint: authz.ScopeInfo[s] + ".", Checked: f.Scopes[string(s)]})
	}
}

func formOfAgent(a apiAgent) agentForm {
	f := agentForm{Handle: a.Handle, Name: a.Name, NewHandle: a.Handle, Role: a.Role, Runtime: a.Runtime, Model: a.Model, Effort: a.Effort, ImageModel: a.ImageModel,
		Instructions: a.Instructions, Access: a.Access, MentionPolicy: a.MentionPolicy, Shared: a.Shared, ShareSteps: a.ShareSteps, Scopes: map[string]bool{}}
	if a.Runner != nil && a.Runner.Pinned {
		f.Runner = a.Runner.KeyID
	}
	if a.MaxRunsPerDay > 0 {
		f.MaxRunsPerDay = strconv.Itoa(a.MaxRunsPerDay)
	}
	for _, s := range a.Scopes {
		f.Scopes[s] = true
	}
	return f
}

func readAgentForm(r *http.Request) agentForm {
	_ = r.ParseForm()
	f := agentForm{
		Name:          strings.TrimSpace(r.PostFormValue("name")),
		NewHandle:     strings.TrimPrefix(strings.TrimSpace(r.PostFormValue("handle")), "@"),
		Role:          strings.Join(strings.Fields(r.PostFormValue("role")), " "),
		Runtime:       r.PostFormValue("runtime"),
		Model:         strings.TrimSpace(r.PostFormValue("model")),
		Effort:        r.PostFormValue("effort"),
		Instructions:  r.PostFormValue("instructions"),
		Access:        r.PostFormValue("access"),
		MentionPolicy: r.PostFormValue("mention_policy"),
		Shared:        r.PostFormValue("shared") != "",
		ShareSteps:    r.PostFormValue("share_steps") != "",
		MaxRunsPerDay: strings.TrimSpace(r.PostFormValue("max_runs_per_day")),
		Scopes:        map[string]bool{},
		Runner:        strings.TrimSpace(r.PostFormValue("runner")),
		ImageModel:    strings.TrimSpace(r.PostFormValue("image_model")),
	}
	_, f.ShowRunner = r.PostForm["runner"]
	_, f.ShowImage = r.PostForm["image_model"]
	for _, s := range r.PostForm["scopes"] {
		f.Scopes[s] = true
	}
	if f.Access != "chat" && f.Access != "full" {
		f.Access = "workspace"
	}
	if f.MentionPolicy != "room" && f.MentionPolicy != agentrisk.PolicyOwnerOnly {
		f.MentionPolicy = "owner"
	}
	return f
}

// maxRuns parses the daily run limit; ok is false when it is not a whole
// number from 0 to api.MaxRunsPerDay.
func (f agentForm) maxRuns() (int, bool) {
	if f.MaxRunsPerDay == "" {
		return 0, true
	}
	n, err := strconv.Atoi(f.MaxRunsPerDay)
	return n, err == nil && n >= 0 && n <= api.MaxRunsPerDay
}

func (f agentForm) body() map[string]any {
	n, _ := f.maxRuns()
	b := map[string]any{
		"name": f.Name, "handle": f.NewHandle, "role": f.Role,
		"instructions": f.Instructions, "access": f.Access, "mention_policy": f.MentionPolicy, "share_steps": f.ShareSteps, "max_runs_per_day": n,
		"scopes": sortedKeys(f.Scopes),
	}
	// An existing agent's settings form has no runtime, model or effort:
	// those belong to its profiles (0037). Sent anyway, they change the
	// active profile.
	if f.New || f.Runtime != "" {
		b["runtime"], b["model"], b["effort"] = f.Runtime, f.Model, f.Effort
	}
	// Sharing is only sent when the server offers it, so saving the form
	// never trips over a setting the page did not show.
	if f.AllowShared {
		b["shared"] = f.Shared
	}
	// The runner it runs on (0067): only the owner's form has it, so an
	// admin saving someone else's agent never changes it.
	if f.ShowRunner {
		b["runner"] = f.Runner
	}
	// The image model (0096): sent when the form had the field.
	if f.ShowImage {
		b["image_model"] = f.ImageModel
	}
	return b
}

// imageModels is GET /api/v1/models?output=image (0096): OpenRouter's
// models that make images. The page waits at most a few seconds for
// OpenRouter; the warning says why the list is empty.
func (u *UI) imageModels(r *http.Request) ([]api.ModelEntry, string) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	res := u.apiCall(r.WithContext(ctx), "GET", "/api/v1/models?output=image&limit=200&sort=name", nil)
	if !res.OK() {
		return nil, "OpenRouter's image models can't be listed now."
	}
	var out struct {
		Models  []api.ModelEntry `json:"models"`
		Warning string           `json:"warning"`
	}
	if res.Decode(&out) != nil {
		return nil, "OpenRouter's image models can't be listed now."
	}
	if len(out.Models) == 0 && out.Warning != "" {
		return nil, "OpenRouter's image models can't be listed now; try again in a minute."
	}
	return out.Models, ""
}

// fillImageModels groups the image models by author for the picker, with
// the form's image model selected (kept as custom when the list lacks it).
func (f *agentForm) fillImageModels(ms []api.ModelEntry, warning string) {
	f.ImageWarning = warning
	f.ImageGroups, f.ImageCount = imageModelGroups(ms, f.ImageModel)
	f.CustomImageModel = ""
	if f.ImageModel != "" && !slices.ContainsFunc(ms, func(m api.ModelEntry) bool { return m.ID == f.ImageModel }) {
		f.CustomImageModel = f.ImageModel
	}
}

// imageModelGroups is groupModels for image models: "OpenRouter · google"
// groups, newest first, each labelled with its name, token prices and the
// price of image output ("Gemini 3.1 Flash Image — $0.3/$2.5 · images
// $30/M tok").
func imageModelGroups(ms []api.ModelEntry, selected string) ([]modelGroup, int) {
	ids := make([]string, 0, len(ms))
	info := map[string]api.ModelInfo{}
	extra := map[string]string{}
	for _, m := range ms {
		if !strings.HasPrefix(m.ID, "openrouter/") {
			continue
		}
		ids = append(ids, m.ID)
		name := m.Name
		if _, after, ok := strings.Cut(name, ": "); ok && after != "" {
			name = after // "Google: Gemini 3.1 Flash Image"
		}
		mi := api.ModelInfo{ID: m.ID, Name: name, Released: m.Released}
		if m.Price != nil {
			c := *m.Price
			mi.Cost = &c
		}
		if p := m.ImagePrice; p != nil && p.Output != nil {
			extra[m.ID] = " · images " + dollars(*p.Output) + "/M tok"
		} else if p != nil && p.Input != nil {
			extra[m.ID] = " · " + dollars(*p.Input) + "/input image"
		}
		if c := mi.Cost; c != nil && c.Input == 0 && c.Output == 0 && extra[m.ID] != "" {
			mi.Cost = nil // not "free": it charges for the images
		}
		info[m.ID] = mi
	}
	gs := groupModels(ids, info, selected)
	for i := range gs {
		for j := range gs[i].Models {
			o := &gs[i].Models[j]
			// No context in the label: an image model's matters little.
			if d, ok := info[o.Value]; ok {
				d.Context = 0
				o.Label = modelLabel(d, o.Value) + extra[o.Value]
			}
		}
	}
	return gs, len(ids)
}

// checkForm catches what the page can say better than the API.
func (f *agentForm) checkForm() bool {
	if f.Name == "" {
		f.Error, f.Field = "Enter a name for the agent.", "name"
		return false
	}
	if _, ok := f.maxRuns(); !ok {
		f.Error, f.Field = "Enter a whole number of runs a day, from 0 (no limit) to "+strconv.Itoa(api.MaxRunsPerDay)+".", "max_runs"
		return false
	}
	return true
}

// fieldOf guesses which field an API error is about.
func fieldOf(msg string) string {
	m := strings.ToLower(msg)
	if strings.Contains(m, "max_runs_per_day") {
		return "max_runs"
	}
	if strings.HasPrefix(m, "runner:") || strings.Contains(m, "only the agent's owner can choose which runner") {
		return "runner"
	}
	if strings.Contains(m, "image_model") {
		return "image_model"
	}
	for _, f := range []string{"role", "handle", "runtime", "model", "effort", "instructions", "access", "scope", "mention", "name"} {
		if strings.Contains(m, f) {
			if f == "scope" {
				return "scopes"
			}
			return f
		}
	}
	return ""
}

// --- detail page ---

type agentPageData struct {
	Agent     agentRow
	Owner     apiRef
	CanManage bool
	Form      agentForm
	Avatar    avatarEditor
	Rooms     []agentRoomRow
	AddRooms  []apiRef
	RoomError string
	Runs      []runRow
	RunsError string
	// Schedules are the agent's schedules (0126), for its owner.
	Schedules []scheduleRow
	// Warm are the rooms where it is warm (0180), for its owner.
	Warm   []warmRow
	Access string
	Policy string
	Scopes []string
	Instr  string
	// Profiles is the agent's profiles card (0037; owners only).
	Profiles *profilesCard
}

type agentRoomRow struct {
	apiRef
	URL    string
	Action string
}

type runRow struct {
	When, WhenISO, Status, Reason, Room, RoomURL, Took, Error, Reply string
	// Usage is what the run cost (0097).
	Usage *usageView
}

// avatarEditor is the avatar upload control, shared by agents and profiles.
type avatarEditor struct {
	URL, Initials string
	Agent         bool
	Action        string // multipart form post, without script
	RemoveAction  string
	API           string // PUT target for the script
	Error         string
}

func (u *UI) agentNew(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := agentForm{New: true, Runtime: "claude", Access: "workspace", MentionPolicy: "owner", Scopes: map[string]bool{}}
	for _, s := range authz.DefaultAgentScopes {
		f.Scopes[string(s)] = true
	}
	u.renderAgentNew(w, r, v, http.StatusOK, f)
}

func (u *UI) renderAgentNew(w http.ResponseWriter, r *http.Request, v *viewer, status int, f agentForm) {
	side, _, err := u.sidebar(r.Context(), v, "", "agents")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	f.New = true
	f.AllowShared = u.cfg.AllowSharedAgents
	rts, runners := u.runtimesAndRunners(r)
	f.fill(rts)
	f.ShowRunner = true
	f.fillRunners(runners, f.Runtime)
	f.fillImageModels(u.imageModels(r))
	d := &agentPageData{CanManage: true, Form: f}
	u.render(w, r, status, "agent", &page{Title: "New agent · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: d})
}

func (u *UI) createAgent(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := readAgentForm(r)
	f.AllowShared = u.cfg.AllowSharedAgents
	if !f.checkForm() {
		u.renderAgentNew(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/agents", f.body())
	if !res.OK() {
		f.Error = res.Message()
		f.Field = fieldOf(f.Error)
		u.renderAgentNew(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	var out struct {
		Agent apiAgent `json:"agent"`
	}
	_ = res.Decode(&out)
	h := out.Agent.Handle
	if h == "" {
		h = f.NewHandle
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(h)+"?done=created", http.StatusSeeOther)
}

func (u *UI) agentPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderAgent(w, r, v, http.StatusOK, nil, "", "")
}

// renderAgent shows one agent. form, when set, is a form being re-shown with
// an error.
func (u *UI) renderAgent(w http.ResponseWriter, r *http.Request, v *viewer, status int, form *agentForm, roomErr, avatarErr string) {
	u.renderAgentWith(w, r, v, status, agentRender{Form: form, RoomErr: roomErr, AvatarErr: avatarErr})
}

// agentRender is what renderAgentWith re-shows after a failed change.
type agentRender struct {
	Form               *agentForm
	RoomErr, AvatarErr string
	// Profile is a profile form re-shown with its error (0037), and
	// ProfileErr an error switching profiles.
	Profile    *profileForm
	ProfileErr string
}

func (u *UI) renderAgentWith(w http.ResponseWriter, r *http.Request, v *viewer, status int, o agentRender) {
	form, roomErr, avatarErr := o.Form, o.RoomErr, o.AvatarErr
	ctx := r.Context()
	a, res := u.getAgent(r, r.PathValue("agent"))
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	side, rooms, err := u.sidebar(ctx, v, "", "agents")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	base := "/agents/" + url.PathEscape(a.Handle)
	d := &agentPageData{Agent: agentRowOf(a, v.M.ID), Owner: a.Owner, CanManage: a.Owner.ID == v.M.ID || v.M.IsAdmin, RoomError: roomErr,
		Access: a.Access, Policy: a.MentionPolicy, Instr: a.Instructions}
	// On its own page a warning explains itself (0107).
	d.Agent.Warnings = warningViews(a.Warnings, a.Handle, base, false)
	d.Scopes = append(d.Scopes, a.Scopes...)
	slices.Sort(d.Scopes)
	if form != nil {
		d.Form = *form
	} else {
		d.Form = formOfAgent(a)
	}
	d.Form.Handle = a.Handle
	d.Form.AllowShared = u.cfg.AllowSharedAgents
	rts, runners := u.runtimesAndRunners(r)
	d.Form.fill(rts)
	// Only the owner chooses its runner, from their own runners (0067).
	d.Form.ShowRunner = a.Owner.ID == v.M.ID
	if d.Form.ShowRunner {
		d.Form.fillRunners(runners, a.Runtime)
	}
	if d.CanManage {
		d.Form.fillImageModels(u.imageModels(r))
	}
	if d.CanManage {
		d.Profiles = profilesOf(a, rts, o.Profile, o.ProfileErr)
	}
	d.Avatar = avatarEditor{URL: localAvatar(a.Avatar), Initials: initials(a.Name, a.Handle), Agent: true,
		Action: base + "/avatar", RemoveAction: base + "/avatar/remove", API: "/api/v1/agents/" + url.PathEscape(a.ID) + "/avatar", Error: avatarErr}

	in := map[string]bool{}
	for _, rm := range a.Rooms {
		in[rm.ID] = true
		row := agentRoomRow{apiRef: rm, URL: roomURL(rm.Slug)}
		if d.CanManage {
			row.Action = base + "/rooms/" + url.PathEscape(rm.ID) + "/remove"
		}
		d.Rooms = append(d.Rooms, row)
	}
	// Rooms the viewer may add it to: any of theirs when it is their agent,
	// only rooms they own otherwise.
	for _, rm := range rooms {
		if in[rm.ID] {
			continue
		}
		if !d.CanManage && rm.Role != "owner" {
			continue
		}
		d.AddRooms = append(d.AddRooms, apiRef{ID: rm.ID, Slug: rm.Slug, Name: rm.Name})
	}

	runs := u.apiCall(r, "GET", "/api/v1/agents/"+url.PathEscape(a.ID)+"/runs", nil)
	if runs.OK() {
		var out struct {
			Runs []apiRun `json:"runs"`
		}
		_ = runs.Decode(&out)
		slugs := map[string]apiRef{}
		for _, rm := range rooms {
			slugs[rm.ID] = apiRef{ID: rm.ID, Slug: rm.Slug, Name: rm.Name}
		}
		now := v.Now.In(v.Loc)
		for _, run := range out.Runs {
			d.Runs = append(d.Runs, runRowOf(run, slugs, v.Loc, now))
		}
	} else if runs.Status != http.StatusNotFound {
		d.RunsError = runs.Message()
	}

	if d.CanManage {
		if res := u.apiCall(r, "GET", "/api/v1/agents/"+url.PathEscape(a.ID)+"/schedules", nil); res.OK() {
			var out struct {
				Schedules []apiSchedule `json:"schedules"`
			}
			if res.Decode(&out) == nil {
				d.Schedules = scheduleRows(out.Schedules, base, v.Loc)
			}
		}
	}
	if a.Owner.ID == v.M.ID {
		if res := u.apiCall(r, "GET", "/api/v1/agents/"+url.PathEscape(a.ID)+"/warm", nil); res.OK() {
			var out struct {
				Warm []apiWarm `json:"warm"`
			}
			if res.Decode(&out) == nil {
				d.Warm = warmRows(out.Warm, base, v.Now)
			}
		}
	}
	p := &page{Title: d.Agent.Name + " · Agents · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: d}
	if status == http.StatusOK {
		p.Notice = agentNotice(r)
	}
	u.render(w, r, status, "agent", p)
}

func runRowOf(run apiRun, rooms map[string]apiRef, loc *time.Location, now time.Time) runRow {
	t := run.CreatedAt.In(loc)
	row := runRow{WhenISO: run.CreatedAt.UTC().Format(time.RFC3339), Status: run.Status, Reason: run.Reason, Error: run.Error}
	if dayKey(t) == dayKey(now) {
		row.When = t.Format("15:04")
	} else {
		row.When = shortDate(t, now) + " " + t.Format("15:04")
	}
	ref := run.Room.apiRef
	if ref.ID == "" {
		ref.ID = run.RoomID
	}
	if known, ok := rooms[ref.ID]; ok && ref.Slug == "" {
		ref = known
	}
	if ref.Slug != "" {
		row.Room = ref.Slug
		row.RoomURL = roomURL(ref.Slug)
		if run.ReplyMessageID != nil && *run.ReplyMessageID != "" {
			if run.ThreadID != nil && *run.ThreadID != "" {
				row.Reply = row.RoomURL + "/t/" + url.PathEscape(*run.ThreadID) + "#tm-" + *run.ReplyMessageID
			} else {
				row.Reply = row.RoomURL + "#m-" + *run.ReplyMessageID
			}
		}
	} else {
		row.Room = "(a room you are not in)"
	}
	if run.StartedAt != nil && run.FinishedAt != nil {
		row.Took = duration(run.FinishedAt.Sub(*run.StartedAt))
	}
	row.Usage = usageViewOf(run.Usage)
	return row
}

// duration says how long something takes, in words: "45 seconds",
// "2 minutes 10 seconds", "15 minutes", "1 hour 30 minutes", "2 days".
func duration(d time.Duration) string {
	if d < time.Second {
		return "under a second"
	}
	unit := func(n int64, one, many string) string { return plural(n, one, many) }
	pair := func(a, b string) string {
		if b == "" {
			return a
		}
		return a + " " + b
	}
	switch {
	case d < time.Minute:
		return unit(int64(d.Round(time.Second)/time.Second), "second", "seconds")
	case d < 10*time.Minute:
		d = d.Round(time.Second)
		m, sec := int64(d/time.Minute), int64(d%time.Minute/time.Second)
		rest := ""
		if sec > 0 {
			rest = unit(sec, "second", "seconds")
		}
		return pair(unit(m, "minute", "minutes"), rest)
	case d < time.Hour:
		return unit(int64(d.Round(time.Minute)/time.Minute), "minute", "minutes")
	case d < 48*time.Hour:
		d = d.Round(time.Minute)
		h, m := int64(d/time.Hour), int64(d%time.Hour/time.Minute)
		rest := ""
		if m > 0 {
			rest = unit(m, "minute", "minutes")
		}
		return pair(unit(h, "hour", "hours"), rest)
	}
	d = d.Round(time.Hour)
	days, h := int64(d/(24*time.Hour)), int64(d%(24*time.Hour)/time.Hour)
	rest := ""
	if h > 0 {
		rest = unit(h, "hour", "hours")
	}
	return pair(unit(days, "day", "days"), rest)
}

func (u *UI) updateAgent(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := readAgentForm(r)
	f.AllowShared = u.cfg.AllowSharedAgents
	ref := r.PathValue("agent")
	if !f.checkForm() {
		u.renderAgent(w, r, v, http.StatusUnprocessableEntity, &f, "", "")
		return
	}
	res := u.apiCall(r, "PATCH", "/api/v1/agents/"+url.PathEscape(ref), f.body())
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		f.Error = res.Message()
		f.Field = fieldOf(f.Error)
		u.renderAgent(w, r, v, http.StatusUnprocessableEntity, &f, "", "")
		return
	}
	h := f.NewHandle
	var out struct {
		Agent apiAgent `json:"agent"`
	}
	if res.Decode(&out) == nil && out.Agent.Handle != "" {
		h = out.Agent.Handle
	}
	if h == "" {
		h = ref
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(h)+"?done=saved", http.StatusSeeOther)
}

func (u *UI) setAgentStatus(w http.ResponseWriter, r *http.Request, v *viewer) {
	status := r.PostFormValue("status")
	if status != "active" {
		status = "disabled"
	}
	ref := r.PathValue("agent")
	res := u.apiCall(r, "PATCH", "/api/v1/agents/"+url.PathEscape(ref), map[string]string{"status": status})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(ref)+"?done="+status, http.StatusSeeOther)
}

func (u *UI) deleteAgent(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/agents/"+url.PathEscape(r.PathValue("agent")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/agents?done=deleted", http.StatusSeeOther)
}

func (u *UI) agentAddRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref := r.PathValue("agent")
	room := r.PostFormValue("room")
	if room == "" {
		u.renderAgent(w, r, v, http.StatusUnprocessableEntity, nil, "Choose a room.", "")
		return
	}
	a, res := u.getAgent(r, ref)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	res = u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(room)+"/members", map[string]string{"member": a.Handle})
	if !res.OK() {
		u.renderAgent(w, r, v, http.StatusUnprocessableEntity, nil, res.Message(), "")
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(a.Handle)+"?done=room-added#s-rooms", http.StatusSeeOther)
}

func (u *UI) agentRemoveRoom(w http.ResponseWriter, r *http.Request, v *viewer) {
	ref := r.PathValue("agent")
	a, res := u.getAgent(r, ref)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	res = u.apiCall(r, "DELETE", "/api/v1/rooms/"+url.PathEscape(r.PathValue("room"))+"/members/"+url.PathEscape(a.ID), nil)
	if !res.OK() {
		u.renderAgent(w, r, v, http.StatusUnprocessableEntity, nil, res.Message(), "")
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(a.Handle)+"?done=room-removed#s-rooms", http.StatusSeeOther)
}

// --- avatars ---

const maxAvatarBytes = 8 << 20

// putAvatar sends the image in the form's "avatar" file to apiPath. It
// returns a message for the person when it fails.
func (u *UI) putAvatar(w http.ResponseWriter, r *http.Request, apiPath string) string {
	r.Body = http.MaxBytesReader(w, r.Body, maxAvatarBytes+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return "The image was not uploaded. It is larger than the 8 MB limit for avatars."
	}
	defer r.MultipartForm.RemoveAll()
	f, fh, err := r.FormFile("avatar")
	if err != nil {
		return "Choose an image to upload."
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxAvatarBytes+1))
	if err != nil {
		return "The image could not be read."
	}
	if len(b) > maxAvatarBytes {
		return "The image was not uploaded. It is larger than the 8 MB limit for avatars."
	}
	ct := fh.Header.Get("Content-Type")
	if ct == "" || ct == "application/octet-stream" {
		ct = http.DetectContentType(b)
	}
	res := u.apiCallType(r, "PUT", apiPath, ct, int64(len(b)), bytes.NewReader(b))
	if !res.OK() {
		return "The image was not uploaded. " + res.Message()
	}
	return ""
}

func (u *UI) agentAvatar(w http.ResponseWriter, r *http.Request, v *viewer) {
	a, res := u.getAgent(r, r.PathValue("agent"))
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	if msg := u.putAvatar(w, r, "/api/v1/agents/"+url.PathEscape(a.ID)+"/avatar"); msg != "" {
		u.renderAgent(w, r, v, http.StatusUnprocessableEntity, nil, "", msg)
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(a.Handle)+"?done=avatar", http.StatusSeeOther)
}

func (u *UI) agentAvatarRemove(w http.ResponseWriter, r *http.Request, v *viewer) {
	a, res := u.getAgent(r, r.PathValue("agent"))
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	res = u.apiCall(r, "DELETE", "/api/v1/agents/"+url.PathEscape(a.ID)+"/avatar", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/agents/"+url.PathEscape(a.Handle)+"?done=avatar-removed", http.StatusSeeOther)
}

// --- profile ---

type profileData struct {
	Avatar avatarEditor
	Name   string
	Handle string
	Email  string
	Prefs  store.Prefs
	Themes []themeChoice
	// Rooms the viewer owns that are pending deletion (0032).
	Pending []pendingRow
	Notify  store.NotifySettings
	Hours   []int
	// Web Push (0028): whether the server has VAPID keys, its public key,
	// and the viewer's devices.
	PushOn      bool
	PushKey     string
	PushDevices []pushDevice
	// EmailOn: the server sends the evening email (0029).
	EmailOn bool
	// Details is the Name and handle form (0046): what was typed when it
	// was refused, the rules, and old handles still reserved.
	Details detailsForm
	// Sessions are the viewer's own live sessions (0035), shown here whether
	// or not they work in a room's repository.
	Sessions []sessionChip
	// Voice: the server has voice messages (0120), so the voice_language
	// choice is shown, with Languages as its options.
	Voice     bool
	Speech    bool // messages can be read aloud (0272)
	Languages []voice.Language
}

// detailsForm is the profile's Name and handle form.
type detailsForm struct {
	Name, Handle, Current string
	// Description is the person's short description of themselves (0103).
	Description string
	DescMax     int
	Error       string
	Rules       string
	Old         []oldHandle
}

// oldHandle is a handle the viewer changed away from that is still theirs.
type oldHandle struct{ Handle, Until string }

// pushDevice is one browser with push on, on the profile page.
type pushDevice struct {
	ID       int64
	Device   string
	Endpoint string
	Added    string
	LastPush string
}

// themeChoice is one theme on the profile page, with its light and dark
// swatches.
type themeChoice struct {
	Key, Name, Desc string
}

// themeChoices lists the themes from store.PrefSettings, whose descriptions
// read "Name: what it looks like".
func themeChoices() []themeChoice {
	s, _ := store.PrefSettingByKey("theme")
	out := make([]themeChoice, len(s.Values))
	for i, v := range s.Values {
		name, desc, _ := strings.Cut(v.Description, ": ")
		if desc != "" {
			desc = strings.ToUpper(desc[:1]) + desc[1:] + "."
		}
		out[i] = themeChoice{Key: v.Value, Name: name, Desc: desc}
	}
	return out
}

func (u *UI) profilePage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderProfile(w, r, v, http.StatusOK, "")
}

func (u *UI) renderProfile(w http.ResponseWriter, r *http.Request, v *viewer, status int, avatarErr string) {
	u.renderProfileWith(w, r, v, status, avatarErr, nil)
}

// renderProfileWith renders the profile; details, when set, is a refused
// Name and handle form to show again.
func (u *UI) renderProfileWith(w http.ResponseWriter, r *http.Request, v *viewer, status int, avatarErr string, details *detailsForm) {
	side, _, err := u.sidebar(r.Context(), v, "", "profile")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	prefs, err := u.st.Prefs(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	notify, err := u.st.NotifySettingsFor(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	hours := make([]int, 24)
	for i := range hours {
		hours[i] = i
	}
	d := &profileData{Name: v.M.Name, Handle: v.M.Handle, Email: v.M.Email, Prefs: prefs, Themes: themeChoices(), Notify: notify, Hours: hours,
		Avatar: avatarEditor{URL: localAvatar(v.M.Avatar), Initials: initials(v.M.Name, v.M.Handle), Action: "/settings/profile/avatar",
			RemoveAction: "/settings/profile/avatar/remove", API: "/api/v1/me/avatar", Error: avatarErr}}
	d.Details = detailsForm{Name: v.M.Name, Handle: v.M.Handle}
	if d.Details.Description, err = u.st.Description(r.Context(), v.M.ID); err != nil {
		u.serverError(w, r, err)
		return
	}
	if details != nil {
		d.Details = *details
	}
	d.Details.DescMax = store.MaxDescriptionLen
	d.Details.Current, d.Details.Rules = v.M.Handle, upperFirst(store.HandleRules)
	olds, err := u.st.RecentHandleChanges(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	for _, o := range olds {
		if o.OldHandle != v.M.Handle {
			d.Details.Old = append(d.Details.Old, oldHandle{Handle: o.OldHandle, Until: o.HeldUntil.In(v.Loc).Format("2 Jan 2006")})
		}
	}
	if d.Pending, err = u.pendingRows(r.Context(), v); err != nil {
		u.serverError(w, r, err)
		return
	}
	d.PushOn, d.PushKey = u.cfg.PushKey != "", u.cfg.PushKey
	d.EmailOn = u.cfg.EmailOn
	if u.cfg.Voice {
		d.Voice, d.Speech, d.Languages = true, u.cfg.Speech, voice.ByEnglish()
	}
	if ls, err := u.st.SessionsOf(r.Context(), v.M.ID); err == nil {
		for _, l := range ls {
			d.Sessions = append(d.Sessions, chipOf(l, "", v.M.ID, time.Now()))
		}
	}
	subs, err := u.st.PushSubscriptions(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	for _, s := range subs {
		pd := pushDevice{ID: s.ID, Device: s.Device, Endpoint: s.Endpoint, Added: s.CreatedAt.In(v.Loc).Format("2 Jan 2006")}
		if s.LastSuccessAt != nil {
			pd.LastPush = s.LastSuccessAt.In(v.Loc).Format("2 Jan 2006, 15:04")
		}
		d.PushDevices = append(d.PushDevices, pd)
	}
	p := &page{Title: "Profile · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: d}
	if status == http.StatusOK {
		p.Notice = agentNotice(r)
		if p.Notice == nil {
			p.Notice = deletionNotice(r)
		}
	}
	u.render(w, r, status, "profile", p)
}

// profilePrefs saves the settings a profile form sends: how messages are
// sent, or the color theme. Each form posts only its own settings.
func (u *UI) profilePrefs(w http.ResponseWriter, r *http.Request, v *viewer) {
	_ = r.ParseForm()
	in := map[string]string{}
	for _, s := range store.PrefSettings {
		if _, ok := r.PostForm[s.Key]; ok {
			in[s.Key] = r.PostFormValue(s.Key)
		}
	}
	res := u.apiCall(r, "PATCH", "/api/v1/me/prefs", in)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	if _, ok := in["theme"]; ok {
		http.Redirect(w, r, "/settings/profile?done=theme#p-theme", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings/profile?done=prefs#p-sending", http.StatusSeeOther)
}

// profileNotifications saves the away-notification settings. The push and
// email switches are on the form only when the server has push (0028) or
// email (0029); otherwise they keep their stored values.
func (u *UI) profileNotifications(w http.ResponseWriter, r *http.Request, v *viewer) {
	hour, err := strconv.Atoi(r.PostFormValue("email_hour"))
	if err != nil {
		hour = -1 // the API refuses it with a clear message
	}
	body := map[string]any{
		"notify_level": r.PostFormValue("notify_level"), "hide_previews": r.PostFormValue("hide_previews") == "1",
		"email_hour": hour, "timezone": strings.TrimSpace(r.PostFormValue("timezone"))}
	if r.PostFormValue("push_form") == "1" {
		body["push_enabled"] = r.PostFormValue("push_enabled") == "1"
	}
	if r.PostFormValue("email_form") == "1" {
		body["email_enabled"] = r.PostFormValue("email_enabled") == "1"
	}
	res := u.apiCall(r, "PATCH", "/api/v1/me/notifications", body)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/settings/profile?done=notify#p-notify", http.StatusSeeOther)
}

// profilePushRemove turns push off for one of the viewer's devices.
func (u *UI) profilePushRemove(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/push/subscriptions/"+url.PathEscape(r.PathValue("id")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/settings/profile?done=push-removed#p-push", http.StatusSeeOther)
}

func (u *UI) profileAvatar(w http.ResponseWriter, r *http.Request, v *viewer) {
	if msg := u.putAvatar(w, r, "/api/v1/me/avatar"); msg != "" {
		u.renderProfile(w, r, v, http.StatusUnprocessableEntity, msg)
		return
	}
	http.Redirect(w, r, "/settings/profile?done=avatar", http.StatusSeeOther)
}

func (u *UI) profileAvatarRemove(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/me/avatar", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/settings/profile?done=avatar-removed", http.StatusSeeOther)
}

// localAvatar returns an avatar URL the page may load: only paths on this
// site, since the CSP allows images from 'self' alone.
func localAvatar(s string) string {
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") && !strings.ContainsAny(s, "\\\"'<> ") {
		return s
	}
	return ""
}
