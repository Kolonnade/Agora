package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// --- API keys ---

type keysData struct {
	Keys    []keyRow
	Active  int
	Form    keyForm
	Created *createdKey
	BaseURL string
}

type keyRow struct {
	ID, Label, Mention, Preset string
	Scopes                     []string
	Rooms                      string
	LastUsed                   string
	Expires                    string
	ExpiresSoon                bool
	Revoked                    string
	Dead                       bool
	Action                     string
	Policy                     string
}

type keyForm struct {
	Label        string
	Preset       string
	Scopes       map[string]bool
	RoomMode     string
	Rooms        map[string]bool
	Policy       string
	Expiry       string
	Error        string
	Field        string
	ScopeList    []scopeOption
	PresetScopes map[string]string // preset → space-separated scopes, for the script
	RoomList     []store.Room
	ExpiryList   []expiryOption
}

type scopeOption struct {
	Value, ID, Hint string
	Checked, Locked bool
}

type expiryOption struct {
	Value, Label string
	Selected     bool
}

type createdKey struct {
	Label, Secret, Mention, MCP string
	Runner                      string // the kolo commands, for a runner key
	Invites                     string // and for an invites key
}

func presetName(scopes []string) string {
	for _, p := range []struct{ key, name string }{{"read-only", "Read-only"}, {"agent", "Agent"}, {"runner", "Runner"}, {"invites", "Invites"}} {
		want := authz.Presets[p.key]
		if len(want) != len(scopes) {
			continue
		}
		ok := true
		for _, s := range want {
			if !slices.Contains(scopes, string(s)) {
				ok = false
			}
		}
		if ok {
			return p.name
		}
	}
	return "Custom"
}

func (u *UI) keysPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderKeys(w, r, v, http.StatusOK, keyForm{Preset: "agent", RoomMode: "all", Policy: "owner", Expiry: "90"}, nil)
}

func (u *UI) renderKeys(w http.ResponseWriter, r *http.Request, v *viewer, status int, f keyForm, created *createdKey) {
	ctx := r.Context()
	side, rooms, err := u.sidebar(ctx, v, "", "keys")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	ks, err := u.st.ListKeys(ctx, v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	names := map[string]string{}
	for _, rm := range rooms {
		names[rm.ID] = rm.Slug
	}
	now := v.Now.In(v.Loc)
	d := &keysData{Created: created, BaseURL: u.cfg.BaseURL}
	for _, k := range ks {
		label := k.Label
		if i := strings.IndexByte(label, '~'); i > 0 && k.RevokedAt != nil {
			label = label[:i] // a revoked key whose label was freed for reuse
		}
		row := keyRow{ID: k.ID, Label: label, Mention: "@" + v.M.Handle + "/" + label, Preset: presetName(k.Scopes),
			Scopes: append([]string(nil), k.Scopes...), Policy: k.MentionPolicy,
			Action: "/settings/keys/" + url.PathEscape(k.ID) + "/revoke"}
		slices.Sort(row.Scopes)
		if k.RoomIDs == nil {
			row.Rooms = "All rooms"
		} else {
			var rs []string
			for _, id := range k.RoomIDs {
				if n, ok := names[id]; ok {
					rs = append(rs, n)
				}
			}
			row.Rooms = strings.Join(rs, ", ")
			if row.Rooms == "" {
				row.Rooms = "No rooms you are still in"
			}
		}
		row.LastUsed = "Never"
		if k.LastUsedAt != nil {
			row.LastUsed = ago(k.LastUsedAt.In(v.Loc), now)
		}
		row.Expires = "Never"
		if k.ExpiresAt != nil {
			e := k.ExpiresAt.In(v.Loc)
			switch left := e.Sub(now); {
			case left <= 0:
				row.Expires = "Expired " + shortDate(e, now)
				row.Dead = true
			case left < 7*24*time.Hour:
				row.ExpiresSoon = true
				days := int64(left / (24 * time.Hour))
				if days == 0 {
					row.Expires = "Today"
				} else {
					row.Expires = "In " + plural(days, "day", "days")
				}
			default:
				row.Expires = e.Format("2 Jan 2006")
			}
		}
		if k.RevokedAt != nil {
			row.Revoked = "Revoked " + shortDate(k.RevokedAt.In(v.Loc), now)
			row.Dead = true
		}
		if !row.Dead {
			d.Active++
		}
		d.Keys = append(d.Keys, row)
	}

	// The form, with the scopes the chosen preset implies.
	if f.Scopes == nil {
		f.Scopes = map[string]bool{}
	}
	if f.Rooms == nil {
		f.Rooms = map[string]bool{}
	}
	locked := f.Preset != "custom"
	if locked {
		f.Scopes = map[string]bool{}
		for _, s := range authz.Presets[f.Preset] {
			f.Scopes[string(s)] = true
		}
	}
	for _, s := range authz.AllScopes {
		f.ScopeList = append(f.ScopeList, scopeOption{Value: string(s), ID: "scope-" + strings.ReplaceAll(string(s), ":", "-"),
			Hint: authz.ScopeInfo[s] + ".", Checked: f.Scopes[string(s)], Locked: locked})
	}
	f.RoomList = rooms
	f.PresetScopes = map[string]string{}
	for name, scopes := range authz.Presets {
		var ss []string
		for _, sc := range scopes {
			ss = append(ss, string(sc))
		}
		f.PresetScopes[name] = strings.Join(ss, " ")
	}
	for _, e := range []expiryOption{{"", "Never", false}, {"30", "In 30 days", false}, {"90", "In 90 days", false}, {"365", "In 1 year", false}} {
		if e.Value != "" {
			n, _ := strconv.Atoi(e.Value)
			e.Label += " (" + now.AddDate(0, 0, n).Format("2 Jan 2006") + ")"
		}
		e.Selected = e.Value == f.Expiry
		f.ExpiryList = append(f.ExpiryList, e)
	}
	d.Form = f

	p := &page{Title: "API keys · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: d}
	if created != nil {
		// The secret is in this response only: nothing may keep it.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
	} else if status == http.StatusOK {
		p.Notice = flashNotice(r)
	}
	u.render(w, r, status, "keys", p)
}

func (u *UI) createKey(w http.ResponseWriter, r *http.Request, v *viewer) {
	if err := r.ParseForm(); err != nil {
		u.keysPage(w, r, v)
		return
	}
	f := keyForm{
		Label:    strings.TrimSpace(r.PostFormValue("label")),
		Preset:   r.PostFormValue("preset"),
		RoomMode: r.PostFormValue("room_mode"),
		Policy:   r.PostFormValue("mention_policy"),
		Expiry:   r.PostFormValue("expiry"),
		Scopes:   map[string]bool{},
		Rooms:    map[string]bool{},
	}
	if f.Preset != "read-only" && f.Preset != "agent" && f.Preset != "runner" && f.Preset != "invites" && f.Preset != "custom" {
		f.Preset = "agent"
	}
	if f.RoomMode != "list" {
		f.RoomMode = "all"
	}
	if f.Policy != "room" {
		f.Policy = "owner"
	}
	for _, s := range r.PostForm["scopes"] {
		f.Scopes[s] = true
	}
	for _, id := range r.PostForm["rooms"] {
		f.Rooms[id] = true
	}
	req := api.KeyRequest{Label: f.Label, MentionPolicy: f.Policy}
	// Disabled checkboxes are not submitted, so a preset's scopes come from
	// the preset, never from the form.
	if f.Preset == "custom" {
		req.Preset = "custom"
		req.Scopes = sortedKeys(f.Scopes)
	} else {
		req.Preset = f.Preset
	}
	if f.RoomMode == "list" {
		if len(f.Rooms) == 0 {
			f.Error, f.Field = "Choose at least one room, or allow all rooms.", "rooms"
			u.renderKeys(w, r, v, http.StatusUnprocessableEntity, f, nil)
			return
		}
		req.RoomIDs = sortedKeys(f.Rooms)
	}
	if f.Expiry != "" {
		n, err := strconv.Atoi(f.Expiry)
		if err != nil {
			f.Expiry = "90"
			n = 90
		}
		req.ExpiresInDays = n
	}
	k, secret, status, msg := u.cfg.API.CreateKey(r, authzPrincipal{v}.principal(), req)
	if status != 0 {
		f.Error = msg
		switch {
		case strings.HasPrefix(msg, "label") || strings.Contains(msg, "labelled"):
			f.Field = "label"
		case strings.Contains(msg, "scope"):
			f.Field = "scopes"
		case strings.Contains(msg, "room"):
			f.Field = "rooms"
		}
		u.renderKeys(w, r, v, http.StatusUnprocessableEntity, f, nil)
		return
	}
	mention := "@" + v.M.Handle + "/" + k.Label
	created := &createdKey{Label: k.Label, Secret: secret, Mention: mention,
		MCP: "claude mcp add --transport http agora " + u.cfg.BaseURL + "/mcp \\\n  --header \"Authorization: Bearer " + secret + "\""}
	if f.Preset == "runner" {
		created.Runner = "kolo config set --profile " + k.Label + " --url " + u.cfg.BaseURL + " --key " + secret + "\nkolo runner --profile " + k.Label
	}
	if f.Preset == "invites" {
		created.Invites = "kolo config set --profile invites --url " + u.cfg.BaseURL + " --key -"
	}
	u.renderKeys(w, r, v, http.StatusOK, keyForm{Preset: "agent", RoomMode: "all", Policy: "owner", Expiry: "90"}, created)
}

// authzPrincipal builds the principal of the signed-in member for calls that
// take one directly.
type authzPrincipal struct{ v *viewer }

func (a authzPrincipal) principal() *authz.Principal {
	return &authz.Principal{MemberID: a.v.M.ID, Handle: a.v.M.Handle, Name: a.v.M.Name, IsAdmin: a.v.M.IsAdmin}
}

func (u *UI) revokeKey(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/keys/"+url.PathEscape(r.PathValue("id")), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/settings/keys?done=revoked", http.StatusSeeOther)
}

// --- activity ---

type activityRow struct {
	When, WhenISO, Key, Action, Room, Target string
	AgentRun                                 bool // done with an agent's run token
}

func (u *UI) activityPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	side, rooms, err := u.sidebar(ctx, v, "", "activity")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	es, err := u.st.AuditFor(ctx, v.M.ID, 200)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	names := map[string]string{}
	for _, rm := range rooms {
		names[rm.ID] = rm.Slug
	}
	now := v.Now.In(v.Loc)
	var rows []activityRow
	for _, e := range es {
		t := e.CreatedAt.In(v.Loc)
		row := activityRow{When: when(t, now), WhenISO: e.CreatedAt.UTC().Format(time.RFC3339), Key: e.KeyLabel, AgentRun: isRunLabel(e.KeyLabel), Action: e.Action, Target: e.Target}
		if dayKey(t) == dayKey(now) {
			row.When = t.Format("15:04")
		} else {
			row.When = shortDate(t, now) + " " + t.Format("15:04")
		}
		if e.RoomID != "" {
			if n, ok := names[e.RoomID]; ok {
				row.Room = n
			} else {
				row.Room = "(a room you left or that was deleted)"
			}
		}
		rows = append(rows, row)
	}
	u.render(w, r, http.StatusOK, "activity", &page{Title: "Activity · Agora", Me: &v.M, Side: side, Heading: "Settings", Data: rows})
}

// --- admin ---

type adminRow struct {
	ID, Name, Handle, Email, Initials, AvatarURL, Status, Joined string
	Admin, You, Agent                                            bool
	Action                                                       string
	RenameAction                                                 string // an admin renames a person's handle (0046)
}

func (u *UI) adminMembers(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.M.IsAdmin {
		u.notFound(w, r)
		return
	}
	ctx := r.Context()
	side, _, err := u.sidebar(ctx, v, "", "admin")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	ms, err := u.st.ListMembers(ctx)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	now := v.Now.In(v.Loc)
	var rows []adminRow
	for _, m := range ms {
		row := adminRow{ID: m.ID, Name: m.Name, Handle: m.Handle, Email: m.Email, Initials: initials(m.Name, m.Handle), AvatarURL: localAvatar(m.Avatar), Agent: m.Kind == "agent",
			Status: m.Status, Admin: m.IsAdmin, You: m.ID == v.M.ID, Joined: shortDate(m.CreatedAt.In(v.Loc), now),
			Action: "/admin/members/" + url.PathEscape(m.ID) + "/status", RenameAction: "/admin/members/" + url.PathEscape(m.ID) + "/handle"}
		if row.Name == "" {
			row.Name = "@" + m.Handle
		}
		rows = append(rows, row)
	}
	p := &page{Title: "Members · Agora", Me: &v.M, Side: side, Heading: "Admin", Data: rows}
	switch r.URL.Query().Get("done") {
	case "disabled":
		p.Notice = &notice{Kind: "success", Title: "Member disabled.", Text: "Their browser sessions and API keys stopped working."}
	case "active":
		p.Notice = &notice{Kind: "success", Title: "Member enabled.", Text: "Keys they did not revoke work again."}
	case "renamed":
		p.Notice = &notice{Kind: "success", Title: "Handle renamed.", Text: "The old handle stays reserved for them for 30 days. The change is in your activity log and theirs."}
	}
	u.render(w, r, http.StatusOK, "admin_members", p)
}

func (u *UI) adminSetStatus(w http.ResponseWriter, r *http.Request, v *viewer) {
	if !v.M.IsAdmin {
		u.notFound(w, r)
		return
	}
	status := r.PostFormValue("status")
	res := u.apiCall(r, "POST", "/api/v1/admin/members/"+url.PathEscape(r.PathValue("id"))+"/status", map[string]string{"status": status})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/admin/members?done="+url.QueryEscape(status), http.StatusSeeOther)
}
