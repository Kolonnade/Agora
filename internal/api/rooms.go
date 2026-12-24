package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
)

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	m, err := a.st.MemberByID(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := map[string]any{"member": m}
	// How far the person is with getting started (0106); a hosted agent
	// sees its owner's, for the setup agent.
	if o, err := a.onboarding(r.Context(), p.Person()); err != nil {
		a.log.Warn("onboarding", "member", p.MemberID, "err", err)
	} else {
		out["onboarding"] = o
	}
	if m.Kind == "person" {
		// A person's own short description (0103).
		if out["description"], err = a.st.Description(r.Context(), m.ID); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if p.IsKey() {
		sc := make([]string, len(p.Scopes))
		for i, s := range p.Scopes {
			sc[i] = string(s)
		}
		key := map[string]any{"id": p.KeyID, "label": p.KeyLabel, "scopes": sc, "room_ids": p.RoomIDs,
			"mention": "@" + p.Handle + "/" + p.KeyLabel}
		if p.IsAgent() {
			// A run token says its run (0064): report_progress is for it.
			if id, err := a.st.RunningRunForToken(r.Context(), p.KeyID); err == nil && id != "" {
				key["run_id"] = id
			}
		}
		out["key"] = key
	}
	writeJSON(w, http.StatusOK, out)
}

// prefsTarget is whose preferences the caller reads and changes: their own,
// or, for a hosted agent holding prefs:write, its owner's. Nobody else's:
// the target never comes from the request.
func (a *API) prefsTarget(w http.ResponseWriter, r *http.Request) (string, bool) {
	p := principal(r)
	if !p.IsAgent() {
		return p.MemberID, true
	}
	if !p.Has(authz.PrefsWrite) {
		missingScope(w, authz.PrefsWrite)
		return "", false
	}
	return p.OwnerID, true
}

func (a *API) prefsBody(ctx context.Context, memberID string, prefs store.Prefs) (map[string]any, error) {
	m, err := a.st.MemberByID(ctx, memberID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"member": map[string]string{"id": m.ID, "handle": m.Handle}, "prefs": prefs, "settings": store.PrefSettings}, nil
}

func (a *API) getPrefs(w http.ResponseWriter, r *http.Request) {
	target, ok := a.prefsTarget(w, r)
	if !ok {
		return
	}
	p, err := a.st.Prefs(r.Context(), target)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out, err := a.prefsBody(r.Context(), target, p)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// setPrefs changes preferences listed in store.PrefSettings. A person (or
// their key with prefs:write) changes their own. A hosted agent with
// prefs:write changes its owner's, and only during a run its owner started
// with a message of their own, checked here against the run behind its
// token; each change is posted in that thread and put in the owner's inbox.
func (a *API) setPrefs(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	target, ok := a.prefsTarget(w, r)
	if !ok {
		return
	}
	var in map[string]string
	if !decode(w, r, &in) {
		return
	}
	if len(in) == 0 {
		bad(w, "give at least one setting; settings: "+store.PrefsHelp())
		return
	}
	var req store.OwnerRequest
	if p.IsAgent() {
		var err error
		req, err = a.st.OwnerRequestedRun(r.Context(), p.KeyID, p.OwnerID)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				a.fail(w, r, err)
				return
			}
			a.audit(r, "prefs.refused", "", "not asked by the owner")
			writeErr(w, http.StatusForbidden, "not_from_owner",
				"an agent may change its owner's settings only in a run its owner started with a message of their own; ask your owner to request it themselves")
			return
		}
	}
	cur, err := a.st.Prefs(r.Context(), target)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	next := cur
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var changes []store.PrefChange
	for _, k := range keys {
		if err := next.Set(k, in[k]); err != nil {
			bad(w, err.Error())
			return
		}
		if from := cur.Get(k); from != in[k] {
			changes = append(changes, store.PrefChange{Key: k, From: from, To: in[k]})
		}
	}
	out, err := a.st.SetPrefs(r.Context(), target, next)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	body, err := a.prefsBody(r.Context(), target, out)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if changes == nil {
		changes = []store.PrefChange{}
	}
	body["changed"] = changes
	if len(changes) > 0 && p.IsKey() {
		var what []string
		for _, c := range changes {
			what = append(what, c.Key+" "+c.From+"→"+c.To)
		}
		a.audit(r, "prefs.update", req.RoomID, strings.Join(what, ", "))
		if p.IsAgent() {
			// Also in the owner's own activity log, whose settings these are.
			a.st.Audit(r.Context(), p.OwnerID, p.KeyID, p.KeyLabel, "prefs.update", req.RoomID, "@"+p.Handle+": "+strings.Join(what, ", "))
		}
	}
	if len(changes) > 0 && p.IsAgent() {
		owner := body["member"].(map[string]string)["handle"]
		base := store.Post{AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel}
		if m, err := a.st.PrefsNotice(r.Context(), base, p.OwnerID, owner, req, changes, a.cfg.Limits); err != nil {
			a.log.Warn("prefs notice", "agent", p.Handle, "err", err)
		} else {
			body["notice_id"] = m.ID
		}
	}
	writeJSON(w, http.StatusOK, body)
}

func (a *API) listRooms(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	rooms, err := a.st.RoomsFor(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := []store.Room{}
	for _, rm := range rooms {
		if p.AllowsRoom(rm.ID) {
			out = append(out, rm)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": out})
}

func validName(s string, max int) bool {
	s = strings.TrimSpace(s)
	return s != "" && utf8.RuneCountInString(s) <= max && !strings.ContainsAny(s, "\x00\r\n")
}

func (a *API) createRoom(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		Topic string `json:"topic"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !validName(in.Name, 80) {
		bad(w, "name is required, up to 80 characters, one line")
		return
	}
	if utf8.RuneCountInString(in.Topic) > 300 {
		bad(w, "topic is at most 300 characters")
		return
	}
	p := principal(r)
	if p.IsKey() && p.RoomIDs != nil {
		writeErr(w, http.StatusForbidden, "forbidden", "a key limited to particular rooms cannot create rooms")
		return
	}
	id := store.NewUUID()
	bkt, err := a.cfg.Assets.BucketName(id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// The bucket comes first: a room never exists without its storage.
	if err := a.cfg.Assets.EnsureBucket(r.Context(), bkt); err != nil {
		a.log.Error("create bucket", "bucket", bkt, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not create the room's storage; try again")
		return
	}
	// A hosted agent's room belongs to its owner (0121).
	rm, err := a.st.CreateRoomAs(r.Context(), id, p.Person(), p.MemberID, strings.TrimSpace(in.Name), strings.TrimSpace(in.Topic), bkt)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.create", rm.ID, rm.Slug)
	writeJSON(w, http.StatusCreated, map[string]any{"room": rm})
}

func (a *API) getRoom(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	out := map[string]any{"room": rm}
	if rm.OpenedBy != nil {
		ids, err := a.st.WorkRoomTasks(r.Context(), rm.ID)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if ids == nil {
			ids = []string{}
		}
		out["work_tasks"] = ids
	}
	writeJSON(w, http.StatusOK, out)
}

func ownerOnly(w http.ResponseWriter, rm store.Room) bool {
	if rm.Role != "owner" {
		writeErr(w, http.StatusForbidden, "owner_only", "only the room's owner can do this")
		return false
	}
	return true
}

func (a *API) updateRoom(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.writableRoom(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	var in struct {
		Name  *string `json:"name"`
		Topic *string `json:"topic"`
		// Agents waking agents: null resets a limit to the server default.
		AgentHops          optInt `json:"agent_hops"`
		AgentBudget        optInt `json:"agent_budget"`
		RouteAgentMessages *bool  `json:"route_agent_messages"`
		// AgentHopsCheck: ask System 1 at the hop limit (0036).
		AgentHopsCheck *bool `json:"agent_hops_check"`
		// Team links the room to a team (slug or id) the caller is on;
		// "" unlinks it.
		Team *string `json:"team"`
		// ProjectPath is the room's project folder (0128); "" clears it.
		ProjectPath *string `json:"project_path"`
	}
	if !decode(w, r, &in) {
		return
	}
	var msg, projectPath string
	if in.ProjectPath != nil {
		if projectPath, msg = cleanProjectPath(*in.ProjectPath); msg != "" {
			bad(w, msg)
			return
		}
	}
	teamID := ""
	if in.Team != nil && *in.Team != "" {
		t, ok := a.team(w, r, *in.Team)
		if !ok {
			return
		}
		teamID = t.ID
	}
	if in.AgentHops.Set && in.AgentHops.V != nil && (*in.AgentHops.V < 0 || *in.AgentHops.V > MaxAgentHops) {
		bad(w, "agent_hops must be 0–10 (null for the default, 6)")
		return
	}
	if in.AgentBudget.Set && in.AgentBudget.V != nil && (*in.AgentBudget.V < 0 || *in.AgentBudget.V > MaxAgentBudget) {
		bad(w, "agent_budget must be 0–200 (null for the default, 30)")
		return
	}
	if in.Name != nil {
		if !validName(*in.Name, 80) {
			bad(w, "name is required, up to 80 characters, one line")
			return
		}
		t := strings.TrimSpace(*in.Name)
		in.Name = &t
	}
	if in.Topic != nil && utf8.RuneCountInString(*in.Topic) > 300 {
		bad(w, "topic is at most 300 characters")
		return
	}
	if in.Name != nil || in.Topic != nil {
		if err := a.st.UpdateRoom(r.Context(), rm.ID, in.Name, in.Topic); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.AgentHops.Set || in.AgentBudget.Set || in.RouteAgentMessages != nil || in.AgentHopsCheck != nil {
		if err := a.st.UpdateRoomAgents(r.Context(), rm.ID, store.AgentSettings{
			Hops: in.AgentHops.limit(), Budget: in.AgentBudget.limit(), Route: in.RouteAgentMessages, HopsCheck: in.AgentHopsCheck}); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.Team != nil {
		if err := a.st.SetRoomTeam(r.Context(), rm.ID, teamID); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	if in.ProjectPath != nil {
		if err := a.st.SetRoomProjectPath(r.Context(), rm.ID, projectPath); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	a.audit(r, "room.update", rm.ID, rm.Slug)
	rm, _ = a.st.RoomFor(r.Context(), rm.ID, principal(r).MemberID)
	writeJSON(w, http.StatusOK, map[string]any{"room": rm})
}

// seesEmail reports whether the caller sees member's email address in a room
// or team where the caller has role: its owner, an admin and the member do
// (0243), signed in and not through a key (0226).
func seesEmail(r *http.Request, role, member string) bool {
	p := principal(r)
	return !p.IsKey() && (role == "owner" || p.IsAdmin || p.MemberID == member)
}

func (a *API) listMembers(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	ms, err := a.st.RoomMembers(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for i := range ms {
		if !seesEmail(r, rm.Role, ms[i].ID) {
			ms[i].Email = ""
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": ms})
}

func (a *API) addMember(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.writableRoom(w, r)
	if !ok {
		return
	}
	var in struct {
		Member string `json:"member"` // handle or email
		// For an agent added by its owner: who in this room may wake it,
		// "room" (people and agents here) or "owner"; empty falls back to
		// the agent's mention_policy.
		Wake string `json:"wake"`
	}
	if !decode(w, r, &in) {
		return
	}
	m, err := a.st.MemberByHandleOrEmail(r.Context(), in.Member)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "no member with that handle or email; they need to sign in once, or use an invite link")
		return
	}
	// The room's owner adds anyone; any member may add their own agents, and
	// the owner may add shared agents too.
	if m.Kind == "agent" {
		p := principal(r)
		ag, err := a.st.AgentByRef(r.Context(), m.ID)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		mine := ag.Owner.ID == p.Person()
		if !mine && !(a.cfg.AllowSharedAgents && rm.Role == "owner" && ag.Shared) {
			msg := "you can add your own agents, or shared agents to rooms you own"
			if !a.cfg.AllowSharedAgents {
				msg = "you can add only your own agents: each person brings and runs their own"
			}
			writeErr(w, http.StatusForbidden, "forbidden", msg)
			return
		}
		if ag.ID == p.MemberID {
			writeErr(w, http.StatusForbidden, "forbidden", "an agent cannot add itself to rooms")
			return
		}
	} else if !ownerOnly(w, rm) {
		return
	}
	wake := ""
	if m.Kind == "agent" {
		switch in.Wake {
		case "", "room", "owner":
		default:
			bad(w, "wake must be room (anyone in this room, people and agents, can wake it, on your subscription) or owner (only you, your keys and your agents)")
			return
		}
		// Only the agent's owner chooses; empty keeps the agent's own
		// mention_policy (the web form offers "room" first).
		if m.OwnerID == principal(r).Person() {
			// An agent may add a sibling, but not let the whole room
			// wake it (the same widening as mention_policy room).
			if in.Wake == "room" && principal(r).IsAgent() {
				a.refuseAgent(w, r, m.Handle, "wake room in "+rm.Slug, "an agent can't let anyone in a room wake another agent")
				return
			}
			wake = in.Wake
		} else if in.Wake != "" {
			writeErr(w, http.StatusForbidden, "forbidden", "only the agent's owner chooses who can wake it")
			return
		}
	} else if in.Wake != "" {
		bad(w, "wake applies to agents only")
		return
	}
	if err := a.st.AddRoomMemberWake(r.Context(), rm.ID, m.ID, wake); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.member.add", rm.ID, m.Handle)
	if principal(r).IsKey() {
		m.Email = "" // as in every list of members (0226)
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m})
}

func (a *API) removeMember(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	ref := r.PathValue("member")
	m, err := a.st.MemberByHandleOrEmail(r.Context(), ref)
	if err != nil {
		m, err = a.st.MemberByID(r.Context(), ref)
	}
	if err != nil {
		notFound(w)
		return
	}
	// The room's owner removes anyone; an agent's owner may take their agent
	// out of any room it is in.
	if !(m.Kind == "agent" && m.OwnerID == principal(r).Person()) && !ownerOnly(w, rm) {
		return
	}
	if err := a.st.ExpelRoomMember(r.Context(), rm.ID, m.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.member.remove", rm.ID, m.Handle)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) createInvite(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.writableRoom(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	var in struct {
		Days    int `json:"days"`
		MaxUses int `json:"max_uses"`
	}
	if r.ContentLength != 0 && !decode(w, r, &in) {
		return
	}
	if in.Days <= 0 || in.Days > 30 {
		in.Days = 7
	}
	if in.MaxUses <= 0 || in.MaxUses > 100 {
		in.MaxUses = 1
	}
	secret, hash, _, err := keys.New()
	if err != nil {
		a.fail(w, r, err)
		return
	}
	token := strings.TrimPrefix(secret, keys.Prefix)
	inv, err := a.st.CreateInvite(r.Context(), rm.ID, principal(r).MemberID, InviteHash(token), time.Duration(in.Days)*24*time.Hour, in.MaxUses)
	_ = hash
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.invite", rm.ID, inv.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"invite": inv, "url": strings.TrimSuffix(a.cfg.BaseURL, "/") + "/invite/" + token})
}

// listInvites serves GET /api/v1/rooms/{room}/invites: the room's invite
// links that still work (0224). A link's URL is shown only when it is made.
func (a *API) listInvites(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	is, err := a.st.RoomInvites(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if is == nil {
		is = []store.Invite{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": is})
}

// revokeInvite serves DELETE /api/v1/rooms/{room}/invites/{id} (0224).
func (a *API) revokeInvite(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	if err := a.st.RevokeInvite(r.Context(), rm.ID, r.PathValue("id")); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.invite.revoke", rm.ID, r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

// InviteHash is the stored form of an invite token.
func InviteHash(token string) []byte { return keys.Hash("invite:" + token) }

func (a *API) markRead(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	var in struct {
		Seq int64 `json:"seq"`
	}
	if !decode(w, r, &in) {
		return
	}
	p := principal(r)
	if err := a.st.MarkRead(r.Context(), rm.ID, p.MemberID, in.Seq); err != nil {
		a.fail(w, r, err)
		return
	}
	if !p.IsKey() {
		_ = a.st.AckRoom(r.Context(), p.MemberID, rm.ID)
	}
	w.WriteHeader(http.StatusNoContent)
}

var errNoBody = errors.New("empty")

// Caps on a room's agent limits.
const (
	MaxAgentHops   = 10
	MaxAgentBudget = 200
)

// optInt is a JSON field that may be absent, null or a number.
type optInt struct {
	Set bool
	V   *int
}

func (o *optInt) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.V = nil
		return nil
	}
	var n int
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	o.V = &n
	return nil
}

// limit is the store's form: nil keeps, -1 resets to the default.
func (o optInt) limit() *int {
	if !o.Set {
		return nil
	}
	if o.V == nil {
		reset := -1
		return &reset
	}
	return o.V
}

// cleanProjectPath checks a room's project folder (0128): an absolute path
// or one under the home folder (~/...), at most 500 characters, no ".."
// and no control characters. "" clears it. The runner decides whether the
// folder exists and is inside the agent's workspace on its computer.
func cleanProjectPath(p string) (string, string) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", ""
	}
	const msg = "project_path is a folder on your computers: an absolute path or ~/..., like ~/Developer/brennanMKE/Projects"
	if len(p) > 500 || strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", msg
	}
	home := strings.HasPrefix(p, "~/")
	rest := p
	if home {
		rest = p[1:]
	}
	if !strings.HasPrefix(rest, "/") || rest == "/" {
		return "", msg
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == ".." {
			return "", msg
		}
	}
	c := path.Clean(rest)
	if home {
		c = "~" + c
	}
	return c, ""
}
