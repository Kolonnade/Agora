package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/mention"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/voice"
)

// --- sidebar ---

type sidebarView struct {
	Rooms []sideRoom
	// Retired are the viewer's retired rooms (0024), listed apart.
	Retired []sideRoom
	Section string // keys, activity, admin, new
	IsAdmin bool
	// Connect points a member with no runner yet at the one-command setup.
	Connect bool
	// FeedUnread is the notifications bell's number (0030), set by render.
	FeedUnread int

	// Room floors (0099, 0122). Floors are the viewer's own, with how
	// many of their active rooms are on each and what is waiting in them.
	// You always choose a room, never a floor (0122): FloorChoice is the
	// floor the sidebar shows -- the current room's floor when there is
	// one, else the per-device agora_floor cookie ("" is all rooms) --
	// and FloorName its name for the label. FloorFollow says the choice
	// moved to the current room's floor, so render sets the cookie.
	// Elsewhere are up to four rooms on other floors with mentions or
	// unread (mentions first), for the "Waiting elsewhere" list;
	// AnyUnread and AnyMentions say whether any room but the current one
	// has something waiting, for the dot on the phone's menu button.
	// FloorsData is the floors as JSON for the room picker's headings;
	// RoomsData is every room, on any floor, with its floor, for the
	// picker: both are on the room list, so a live refresh brings them
	// along. RoomFloor is the floor the current room is on, for its
	// menu's Move to floor…, and RoomFloorName its name, shown beside the
	// room's title once a second floor exists.
	Floors        []store.Floor
	FloorChoice   string
	FloorName     string
	FloorFollow   bool
	Elsewhere     []sideRoom
	AnyUnread     bool
	AnyMentions   bool
	FloorsData    string
	RoomsData     string
	RoomFloor     string
	RoomFloorName string

	// The pinned Account section (0100): AccountAll is every link, in
	// order; the essentials are its first three, so nothing reorders
	// when the section pins. Which links the compact layout hides is
	// script's doing (measured per viewport), from AccountMoreNum and
	// the per-device cookie; the server renders the full list, so a
	// short sidebar looks exactly as before.
	AccountAll     []accountLink
	AccountMoreNum int // how many links the compact layout would hide
	// Here is the page's own path, for the toggle's return (set by render).
	Here string
}

// accountLink is one link in the sidebar's Account section.
type accountLink struct {
	Href, Name, Icon, Section string
	Current                   bool
	// More marks a link the compact layout hides while collapsed (0100):
	// past the essentials, and not the current page's own.
	More bool
	// Update marks the newer-release link (0204): first, never hidden,
	// and opened in a new tab.
	Update bool
}

// accountSections are the pinned section's links, in sidebar order. Profile
// is not among them (0100): it moved to the foot, on the avatar and name.
var accountSections = []struct{ href, name, icon, section string }{
	{"/teams", "Teams", "task", "teams"},
	{"/agents", "Agents", "agent", "agents"},
	{"/a", "Artifacts", "grid", "artifacts"},
	{"/settings/keys", "API keys", "key", "keys"},
	{"/settings/invites", "Invites", "plus", "invites"},
	// Floors (0099): managing them. Choosing one is never needed (0122):
	// opening a room shows its floor.
	{"/floors", "Floors", "floors", "floors"},
	{"/settings/activity", "Activity", "clock", "activity"},
	{"/docs", "Help", "help", ""},
}

// accountEssentials is how many links show collapsed (0100): today's first
// three, so nothing reorders when the section pins.
const accountEssentials = 3

// accountMoreNum counts the links the compact layout would hide (0100):
// everything past the essentials, except the current page's own link,
// which always stays reachable.
func (sb *sidebarView) accountMoreNum() {
	n, essentials := 0, accountEssentials
	for i := range sb.AccountAll {
		l := &sb.AccountAll[i]
		if l.Update {
			essentials++ // an extra link, so it hides none of the usual ones
			continue
		}
		l.More = i >= essentials && !l.Current
		if l.More {
			n++
		}
	}
	sb.AccountMoreNum = n
}

// maxElsewhere is how many rooms the sidebar's "Waiting elsewhere" list
// shows (0122); the room picker lists them all.
const maxElsewhere = 4

type sideRoom struct {
	ID   string `json:"-"`
	Slug string `json:"slug"`
	Name string `json:"name"`
	// Team is the slug of the room's team, if it is linked to one; the
	// quick switcher (0052) shows it.
	Team     string `json:"team,omitempty"`
	Current  bool   `json:"current"`
	Retired  bool   `json:"retired"`
	Unread   int64  `json:"unread"`
	Mentions int64  `json:"mentions"`
	// Floor is the id of the viewer's floor the room is on (0099), for
	// the room picker's grouping (0122); FloorName names it on a
	// "Waiting elsewhere" row.
	Floor     string `json:"floor,omitempty"`
	FloorName string `json:"-"`
}

func (u *UI) sidebar(ctx context.Context, v *viewer, current, section string) (*sidebarView, []store.Room, error) {
	rooms, err := u.st.RoomsFor(ctx, v.M.ID)
	if err != nil {
		return nil, nil, err
	}
	sb := &sidebarView{Section: section, IsAdmin: v.M.IsAdmin}
	// A newer release (0204) comes first, for the admin, who can act on it.
	if v.M.IsAdmin && u.cfg.Update != nil {
		if ver, notes := u.cfg.Update(); ver != "" {
			sb.AccountAll = append(sb.AccountAll, accountLink{Href: notes, Name: "Update to " + ver, Icon: "download", Update: true})
		}
	}
	for _, l := range accountSections {
		sb.AccountAll = append(sb.AccountAll, accountLink{Href: l.href, Name: l.name, Icon: l.icon, Section: l.section,
			Current: l.section != "" && l.section == section})
	}
	if sb.IsAdmin {
		sb.AccountAll = append(sb.AccountAll,
			accountLink{Href: "/admin/members", Name: "Members", Icon: "users", Section: "admin", Current: section == "admin"},
			accountLink{Href: "/admin/invites", Name: "All invites", Icon: "users", Section: "admin-invites", Current: section == "admin-invites"})
	}
	if has, err := u.st.HasRunner(ctx, v.M.ID); err == nil && !has {
		sb.Connect = true
	}
	// Floors (0099): the viewer's own arrangement, and which floor each
	// room is on.
	if sb.Floors, err = u.st.ListFloors(ctx, v.M.ID); err != nil {
		return nil, nil, err
	}
	floorOf, err := u.st.FloorIDByRoom(ctx, v.M.ID)
	if err != nil {
		return nil, nil, err
	}
	floorName := map[string]string{}
	for _, f := range sb.Floors {
		floorName[f.ID] = f.Name
	}
	// The floor follows the room (0122): in a room, the sidebar shows the
	// room's floor, and render remembers it on this device. Elsewhere it
	// is the per-device cookie (v.Floor), not a pref, so it never follows
	// the person to another device. With one floor there is nothing to
	// follow.
	sb.FloorChoice = v.Floor
	for _, rm := range rooms {
		if rm.Slug != current || current == "" {
			continue
		}
		sb.RoomFloor = floorOf[rm.ID]
		sb.RoomFloorName = floorName[sb.RoomFloor]
		if len(sb.Floors) > 1 && sb.RoomFloor != "" && sb.RoomFloor != v.Floor {
			sb.FloorChoice = sb.RoomFloor
			sb.FloorFollow = true
		}
	}
	sb.FloorName = floorName[sb.FloorChoice] // "" for all rooms, or a stale or forged cookie
	if len(sb.Floors) < 2 {
		sb.RoomFloorName = "" // only worth saying once there is a choice
	}
	var all, elsewhere []sideRoom
	for _, rm := range rooms {
		s := sideRoom{ID: rm.ID, Slug: rm.Slug, Name: rm.Name, Current: rm.Slug == current, Retired: rm.Retired(), Unread: rm.Unread, Mentions: rm.Mentions,
			Floor: floorOf[rm.ID]}
		s.FloorName = floorName[s.Floor]
		if rm.Team != nil {
			s.Team = *rm.Team
		}
		if s.Current {
			s.Unread, s.Mentions = 0, 0
		}
		all = append(all, s)
		if rm.Retired() {
			sb.Retired = append(sb.Retired, s)
			continue
		}
		if !s.Current {
			sb.AnyUnread = sb.AnyUnread || s.Unread > 0 || s.Mentions > 0
			sb.AnyMentions = sb.AnyMentions || s.Mentions > 0
		}
		if sb.FloorName != "" && s.Floor != sb.FloorChoice && !s.Current {
			// On another floor: listed under "Waiting elsewhere" when
			// something waits in it (0122).
			if s.Unread > 0 || s.Mentions > 0 {
				elsewhere = append(elsewhere, s)
			}
			continue
		}
		sb.Rooms = append(sb.Rooms, s)
	}
	sort.SliceStable(elsewhere, func(i, j int) bool {
		a, b := elsewhere[i], elsewhere[j]
		if a.Mentions != b.Mentions {
			return a.Mentions > b.Mentions
		}
		if a.Unread != b.Unread {
			return a.Unread > b.Unread
		}
		return foldJump(a.Name) < foldJump(b.Name)
	})
	if len(elsewhere) > maxElsewhere {
		elsewhere = elsewhere[:maxElsewhere]
	}
	sb.Elsewhere = elsewhere
	// The room picker's data (0122): the floors, in order, for its
	// headings, with the one the sidebar shows; every room, on any floor,
	// with its floor.
	type pickFloor struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	pf := []pickFloor{}
	for _, f := range sb.Floors {
		pf = append(pf, pickFloor{f.ID, f.Name})
	}
	if data, err := json.Marshal(struct {
		Shown  string      `json:"shown"`
		Floors []pickFloor `json:"floors"`
	}{sb.FloorChoice, pf}); err == nil {
		sb.FloorsData = string(data)
	}
	if all == nil {
		all = []sideRoom{}
	}
	if data, err := json.Marshal(all); err == nil {
		sb.RoomsData = string(data)
	}
	return sb, rooms, nil
}

// --- room header ---

type roomView struct {
	ID, Slug, Name, Topic string
	Members               int
	// People and Agents list the members for the header's hover list
	// (0083), at most memberPeek of them in all; MembersMore counts the
	// rest.
	People, Agents []memberPeek
	MembersMore    int
	OpenTasks      int
	IsOwner        bool
	Bucket         string
	BytesUsed      int64
	LastSeq        int64
	TotalTasks     int
	// The room's team, if it is linked to one; HasTasks when the viewer is
	// on it, so the room has a Tasks tab for them.
	Team, TeamName string
	HasTasks       bool
	// Pins is how many pinned notes the room has.
	Pins int
	// A retired room (0024) is archived and read-only: retired by
	// RetiredBy on RetiredOn.
	Retired                          bool
	RetiredBy, RetiredOn, RetiredISO string
	// HasRepo: the room is linked to a git repository, so it has a Git
	// tab (0034).
	HasRepo bool
	// Sessions are the live sessions shown in the room (0035), online ones;
	// AllSessions every one, for the member list. Approvals are the
	// viewer's own sessions' requests awaiting their approval here.
	Sessions, AllSessions []sessionChip
	Approvals             []approvalRow
	// LeadWarning warns the team's owner that the team has no working lead
	// (0063), on every room page.
	LeadWarning *leadBanner
}

// roomContext is what every room page loads: the room, its members and tasks.
type roomContext struct {
	Room    store.Room
	Members []store.RoomMember
	ByID    map[string]store.RoomMember
	ByHandl map[string]store.RoomMember
	Agents  map[string]bool // lower-case handles of agent members
	Rooms   map[string]bool // slugs of the viewer's rooms, for #room links (0111)
	// Team is the room's team when the viewer is on it; Tasks are then
	// that team's tasks. MyTeams are the ids of every team the viewer is
	// on, to tell which task cards they may act on.
	Team    *store.Team
	MyTeams map[string]bool
	Tasks   []store.Task
	// Pins are the room's pinned notes; Pinned maps a pinned message's id
	// to its pin's id.
	Pins   []store.Pin
	Pinned map[string]string
	View   *roomView
}

// roomRetired reports whether roomID (a task's room) is retired (0024):
// read-only, so its tasks can't be claimed there.
func (rc *roomContext) roomRetired(roomID string) bool {
	if rc.Room.ID == roomID {
		return rc.Room.Retired()
	}
	if rc.Team != nil {
		for _, tr := range rc.Team.Rooms {
			if tr.ID == roomID {
				return tr.RetiredAt != nil
			}
		}
	}
	return false
}

func (u *UI) loadRoom(ctx context.Context, v *viewer, ref string) (*roomContext, error) {
	rm, err := u.st.RoomFor(ctx, ref, v.M.ID)
	if err != nil {
		return nil, err
	}
	ms, err := u.st.RoomMembers(ctx, rm.ID)
	if err != nil {
		return nil, err
	}
	rc := &roomContext{Room: rm, Members: ms, ByID: map[string]store.RoomMember{}, ByHandl: map[string]store.RoomMember{}, MyTeams: map[string]bool{}}
	mine, err := u.st.TeamIDsFor(ctx, v.M.ID)
	if err != nil {
		return nil, err
	}
	for _, id := range mine {
		rc.MyTeams[id] = true
	}
	var ts []store.Task
	if rm.TeamID != nil && rc.MyTeams[*rm.TeamID] {
		t, err := u.st.TeamFor(ctx, *rm.TeamID, v.M.ID)
		if err != nil {
			return nil, err
		}
		rc.Team = &t
		if ts, err = u.st.ListTasks(ctx, store.TaskFilter{TeamIDs: []string{t.ID}}); err != nil {
			return nil, err
		}
	}
	rc.Tasks = ts
	if rc.Pins, err = u.st.ListPins(ctx, rm.ID); err != nil {
		return nil, err
	}
	rc.Rooms = map[string]bool{}
	if mine, err := u.st.RoomsFor(ctx, v.M.ID); err == nil {
		for _, r := range mine {
			rc.Rooms[r.Slug] = true
		}
	}
	rc.Pinned = map[string]string{}
	for _, p := range rc.Pins {
		if p.MessageID != nil {
			rc.Pinned[*p.MessageID] = p.ID
		}
	}
	for _, m := range ms {
		rc.ByID[m.ID] = m
		rc.ByHandl[m.Handle] = m
		if m.Kind == "agent" {
			if rc.Agents == nil {
				rc.Agents = map[string]bool{}
			}
			rc.Agents[strings.ToLower(m.Handle)] = true
		}
	}
	open := 0
	for _, t := range ts {
		if t.Status != "done" && t.Status != "cancelled" {
			open++
		}
	}
	rc.View = &roomView{ID: rm.ID, Slug: rm.Slug, Name: rm.Name, Topic: rm.Topic, Members: len(ms), OpenTasks: open,
		IsOwner: rm.Role == "owner", Bucket: rm.Bucket, BytesUsed: rm.BytesUsed, LastSeq: rm.LastSeq, TotalTasks: len(ts), HasTasks: rc.Team != nil, Pins: len(rc.Pins),
		HasRepo: rm.Repo != nil}
	if rm.Team != nil {
		rc.View.Team = *rm.Team
	}
	for _, m := range ms {
		if len(rc.View.People)+len(rc.View.Agents) >= memberPeekMax {
			rc.View.MembersMore++
			continue
		}
		mp := memberPeek{Name: m.Name, Handle: m.Handle, Initials: initials(m.Name, m.Handle), AvatarURL: localAvatar(m.Avatar), Owner: m.Role == "owner", Me: m.ID == v.M.ID}
		if mp.Name == "" {
			mp.Name = "@" + m.Handle
		}
		if m.Kind == "agent" {
			mp.Agent = true
		} else {
			mp.Description = m.Description
		}
		if mp.Agent {
			rc.View.Agents = append(rc.View.Agents, mp)
		} else {
			rc.View.People = append(rc.View.People, mp)
		}
	}
	if rm.Retired() {
		rc.View.Retired = true
		if rm.RetiredBy != nil {
			rc.View.RetiredBy = *rm.RetiredBy
		}
		rc.View.RetiredOn = rm.RetiredAt.In(v.Loc).Format("Mon 2 Jan 2006")
		rc.View.RetiredISO = rm.RetiredAt.UTC().Format(time.RFC3339)
	}
	if rc.Team != nil {
		rc.View.TeamName = rc.Team.Name
		rc.View.LeadWarning = u.leadBanner(ctx, v, *rc.Team, "/r/"+url.PathEscape(rm.Slug))
	}
	if err := u.loadSessions(ctx, rc, v); err != nil {
		return nil, err
	}
	return rc, nil
}

// who is how a handle (or handle/label) is shown: the member's name, and the
// key label separately. An agent member acts with short-lived run tokens
// whose labels mean nothing to people, so it gets the agent badge instead.
func (rc *roomContext) who(ref string) whoView {
	h, label, _ := strings.Cut(ref, "/")
	w := whoView{Name: "@" + h, Via: label}
	m, ok := rc.ByHandl[h]
	if ok && m.Kind == "agent" {
		w.Via, w.Agent = "", true
	} else if !ok && isRunLabel(label) {
		w.Via = ""
	}
	if ok && m.Name != "" {
		w.Name = m.Name
		if w.Via != "" {
			w.Name = firstName(m.Name)
		}
	}
	return w
}

// isRunLabel reports whether a key label is an agent run token's.
func isRunLabel(label string) bool { return strings.HasPrefix(label, "run-") }

type whoView struct {
	Name  string
	Via   string
	Agent bool // an agent member
}

// --- messages ---

type msgView struct {
	ID, Room    string
	Seq         int64
	AuthorName  string
	Initials    string
	AvatarURL   string
	Agent       bool // clay avatar: posted by an agent member or with a key
	AgentMember bool // the author is an agent member (badge, no "via")
	// Scheduled is "scheduled · <name>" on a scheduled run's message (0126).
	Scheduled string
	AuthorID  string
	Via       string
	// Check is a notice the server posted for a team (a lull, idle,
	// free, pipeline or run-end check): it is stored under the team
	// owner's account with a label and no key, and shown as a marker
	// (three dots, details on click), never as a message anyone wrote.
	Check bool
	// Session is "via Claude Code · 1a2b3c4d" for a message posted from a
	// person's interactive session (0058); SessionURL points at the
	// session in the room header while it is live there.
	Session, SessionTitle, SessionURL string
	TimeISO                           string
	TimeLabel                         string
	TimeTitle                         string
	HTML                              template.HTML
	Edited                            bool
	Deleted                           bool
	Mentioned                         bool
	Images                            []imageView
	Files                             []fileView
	Artifacts                         []artifactCard // cards for the artifacts it links to (0078), as the viewer may see them
	Task                              *taskView
	Replies                           string
	LastReply                         string
	ThreadURL                         string
	LinkURL                           string // the message's short link, /m/{id} (0074)
	TaskURL                           string
	// DeleteURL deletes the message (0129): the viewer's own, or one of
	// their agents'. DeleteWhose names it for the confirmation.
	DeleteURL, DeleteWhose string
	// PinURL pins the message; UnpinURL (set when it is pinned) unpins it.
	PinURL, UnpinURL string
	Pinned           bool
	Next             string // where a pin form returns to
	InThread         bool   // a reply, or the root shown in the thread panel: no actions
	Panel            bool   // rendered in the thread panel (ids are tm-…)
	// Speech: the message can be read aloud (0272).
	Speech     bool
	NeedsHuman string
	// ContinueURL lets the viewer release the agents this message held
	// (the room's owner, or the owner of a held agent).
	ContinueURL string
	// Usage is what the agent's run that posted it cost, for the agent's
	// owner only (0097).
	Usage *usageView

	DayKey   string
	DayLabel string
	DaySep   bool // render a day separator before this message
	NewLine  bool // render the "New" line before this message
	Hit      bool // the message a search result opened at
}

type imageView struct {
	Href, Src     string
	Width, Height int
	Alt, Caption  string
}

type fileView struct {
	Href, Name, Meta string
	Audio            bool // a voice message: shown with a player (0120)
	// Lang is the language a voice clip was transcribed in (0120), with
	// its native and English names for the tag; empty when it never was.
	Lang, LangName, LangEnglish string
}

type taskView struct {
	ID, Title, Status string
	URL               string
	Who               []whoLine
	Due               string
	Claimable         bool
	Action            string // claim form action
	StatusAction      string // status form action
	ReviewBuild       string // what an approval from this page is for
	Next              string
	Closed            bool
	Created           string
	Updated           string
	Room              string // the room it was announced in
	Editable          bool   // the viewer is on its team
	MoveAction        string // the "Move to team" form, when the viewer may move it
	// Working says whether the agent that claimed it is working now
	// ("Working now", "Claimed 10:02, idle"); StatusNote and NoteMeta are
	// its latest status note and who wrote it when.
	Working            string
	Progress           *progressView // the working run's last report (0064)
	StatusNote, NoteBy string
	NoteMeta           string
	// ShortID is the id's first 8 characters, as kolo shows it. Words and
	// Issues are the title as the filter compares it and the issue numbers
	// it names (store.TaskQuery), for the filter in agora.js; Hidden says
	// the board's status filter or query leaves the task out (0044).
	ShortID       string
	Words, Issues string
	Hidden        bool
}

type whoLine struct {
	Prefix string // "Claimed by", "Assigned to", "" for the task list
	whoView
}

func firstName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexFunc(s, unicode.IsSpace); i > 0 {
		return s[:i]
	}
	return s
}

// memberPeek is one member in the room header's hover list (0083).
type memberPeek struct {
	Name, Handle, Initials, AvatarURL string
	// Description is a person's short description of themselves (0103).
	Description      string
	Agent, Owner, Me bool
}

// memberPeekMax is how many members the hover list shows; the rest are a
// count and a link to the full list.
const memberPeekMax = 40

func initials(name, handle string) string {
	var out []rune
	for _, f := range strings.Fields(name) {
		r, _ := utf8.DecodeRuneInString(f)
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, unicode.ToUpper(r))
		}
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		for _, r := range handle {
			out = append(out, unicode.ToUpper(r))
			if len(out) == 2 {
				break
			}
		}
	}
	return string(out)
}

// --- times ---

func dayKey(t time.Time) string { return t.Format("2006-01-02") }

// dayLabel is "Today", "Yesterday", "Wed 18 Nov", or with the year.
func dayLabel(t, now time.Time) string {
	switch {
	case dayKey(t) == dayKey(now):
		return "Today"
	case dayKey(t) == dayKey(now.AddDate(0, 0, -1)):
		return "Yesterday"
	case t.Year() == now.Year():
		return t.Format("Mon 2 Jan")
	}
	return t.Format("Mon 2 Jan 2006")
}

// shortDate is "18 Nov", or "18 Nov 2025" in another year.
func shortDate(t, now time.Time) string {
	if t.Year() == now.Year() {
		return t.Format("2 Jan")
	}
	return t.Format("2 Jan 2006")
}

// when is "09:31" today, otherwise the short date.
func when(t, now time.Time) string {
	if dayKey(t) == dayKey(now) {
		return t.Format("15:04")
	}
	return shortDate(t, now)
}

// ago is relative time, used only for "last used".
func ago(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "Just now"
	case d < time.Hour:
		return plural(int64(d/time.Minute), "minute", "minutes") + " ago"
	case d < 24*time.Hour:
		return plural(int64(d/time.Hour), "hour", "hours") + " ago"
	case d < 30*24*time.Hour:
		return plural(int64(d/(24*time.Hour)), "day", "days") + " ago"
	}
	return shortDate(t, now)
}

// --- building message views ---

type msgBuilder struct {
	ctx      context.Context
	u        *UI
	v        *viewer
	rc       *roomContext
	inThread bool
	panel    bool
	next     string // where a task card's claim form returns to
	lastDay  string // day key of the previous message, for separators
	lastRead int64  // seq of the last message read; -1 disables the New line
	newDone  bool
	hit      string // id of the message a search result opened at
	// cards keeps each linked artifact's card for the viewer (0078).
	cards map[string]artifactCard
	// usage maps a reply to the usage of the viewer's agent's run that
	// posted it (loadUsage, 0097).
	usage map[string]*store.RunUsage
}

func (u *UI) newMsgBuilder(ctx context.Context, v *viewer, rc *roomContext, inThread bool) *msgBuilder {
	return &msgBuilder{ctx: ctx, u: u, v: v, rc: rc, inThread: inThread, lastRead: -1, cards: map[string]artifactCard{}}
}

func (b *msgBuilder) build(m store.Message) msgView {
	v, rc := b.v, b.rc
	t := m.CreatedAt.In(v.Loc)
	mv := msgView{
		ID: m.ID, Room: rc.Room.Slug, Seq: m.Seq,
		AuthorName: m.Author.Name, Initials: initials(m.Author.Name, m.Author.Handle), AvatarURL: localAvatar(m.Author.Avatar), AuthorID: m.Author.ID,
		TimeISO: m.CreatedAt.UTC().Format(time.RFC3339), TimeLabel: t.Format("15:04"), TimeTitle: t.Format("Mon 2 Jan 2006 15:04 MST"),
		Edited: m.EditedAt != nil && !m.Deleted, Deleted: m.Deleted, InThread: b.inThread || m.ThreadID != nil, Panel: b.panel,
		DayKey: dayKey(t), DayLabel: dayLabel(t, v.Now.In(v.Loc)), Hit: b.hit != "" && m.ID == b.hit,
		Usage: usageViewOf(b.usage[m.ID]),
	}
	if mv.AuthorName == "" {
		mv.AuthorName = "@" + m.Author.Handle
	}
	switch {
	case m.Author.Kind == "agent":
		// An agent member posts with a run token; its label is noise,
		// except a scheduled run's, which names the schedule (0126).
		mv.Agent, mv.AgentMember = true, true
		if m.Via != nil && strings.HasPrefix(m.Via.Label, store.ScheduleLabel+" · ") {
			mv.Scheduled = m.Via.Label
		}
	case m.Via != nil && m.Via.KeyID == "":
		// Posted by the server itself (a check), not by a key or a person.
		mv.Check = true
		mv.Via = m.Via.Label
		mv.AuthorName, mv.Initials, mv.AvatarURL, mv.AuthorID = "", "", "", ""
	case m.Via != nil:
		mv.Agent = true
		mv.Via = m.Via.Label
		mv.AuthorName = firstName(mv.AuthorName)
		mv.AvatarURL = "" // a key's post shows the agent chip
	}
	if m.ViaSession != "" && m.Author.Kind != "agent" {
		mv.Session, mv.SessionTitle, mv.SessionURL = sessionLabel(m.ViaSession, rc)
	}
	if mv.DayKey != b.lastDay {
		mv.DaySep = true
		b.lastDay = mv.DayKey
	}
	if b.lastRead >= 0 && !b.newDone && m.Seq > b.lastRead && m.Author.ID != v.M.ID {
		mv.NewLine = true
		b.newDone = true
	}
	base := "/r/" + url.PathEscape(rc.Room.Slug)
	mv.ThreadURL = base + "/t/" + m.ID
	mv.LinkURL = "/m/" + shortid.Of(m.ID)
	if m.ThreadID == nil && rc.Team != nil && !rc.Room.Retired() {
		mv.TaskURL = base + "/tasks?from=" + m.ID + "#new"
	}
	mv.Next = b.next
	if !m.Deleted && !rc.Room.Retired() {
		if id, ok := rc.Pinned[m.ID]; ok {
			mv.Pinned, mv.UnpinURL = true, base+"/pins/"+url.PathEscape(id)+"/remove"
		} else {
			mv.PinURL = base + "/pins"
		}
	}
	if !m.Deleted && !rc.Room.Retired() {
		if m.Author.ID == v.M.ID {
			mv.DeleteURL, mv.DeleteWhose = base+"/m/"+url.PathEscape(m.ID)+"/delete", "your message"
		} else if a, ok := rc.ByID[m.Author.ID]; ok && a.Kind == "agent" && a.OwnerID == v.M.ID {
			mv.DeleteURL, mv.DeleteWhose = base+"/m/"+url.PathEscape(m.ID)+"/delete", "@"+a.Handle+"'s message"
		}
	}
	if !m.Deleted {
		mv.Speech = b.u.cfg.Speech && !mv.Check && strings.TrimSpace(m.Body) != ""
		mv.HTML = MarkdownIn(m.Body, v.M.Handle, rc.Agents, rc.Rooms)
		mv.Artifacts = b.u.artifactCards(b.ctx, v, m.Body, b.cards)
		for _, h := range m.Mentions {
			if h == strings.ToLower(v.M.Handle) {
				mv.Mentioned = true
			}
		}
	}
	for _, a := range m.Attachments {
		b.attachment(&mv, a)
	}
	if m.Task != nil {
		tv := b.u.taskView(v, rc, *m.Task, mv.InThread)
		tv.Next = b.next
		mv.Task = &tv
	}
	if m.ReplyCount > 0 && m.ThreadID == nil {
		mv.Replies = plural(int64(m.ReplyCount), "reply", "replies")
		if m.LastReplyAt != nil {
			lr := m.LastReplyAt.In(v.Loc)
			now := v.Now.In(v.Loc)
			switch dayLabel(lr, now) {
			case "Today":
				mv.LastReply = "last reply today at " + lr.Format("15:04")
			case "Yesterday":
				mv.LastReply = "last reply yesterday at " + lr.Format("15:04")
			default:
				mv.LastReply = "last reply " + dayLabel(lr, now)
			}
		}
	}
	if m.NeedsHuman {
		mv.NeedsHuman = b.needsHuman(m)
		if b.mayContinue(m) && !rc.Room.Retired() {
			mv.ContinueURL = roomURL(rc.Room.Slug) + "/m/" + url.PathEscape(m.ID) + "/continue"
		}
	}
	return mv
}

// mayContinue: the viewer is a person who can release one of the agents
// the message held.
func (b *msgBuilder) mayContinue(m store.Message) bool {
	if len(m.Held) == 0 || b.v == nil || b.v.M.Kind == "agent" || b.rc == nil {
		return false
	}
	if me, ok := b.rc.ByID[b.v.M.ID]; ok && me.Role == "owner" {
		return true
	}
	for _, h := range m.Held {
		if a, ok := b.rc.ByHandl[strings.ToLower(h)]; ok && a.OwnerID == b.v.M.ID {
			return true
		}
	}
	return false
}

func (b *msgBuilder) needsHuman(m store.Message) string {
	var targets []string
	seen := map[string]bool{}
	for _, mm := range mention.Parse(m.Body) {
		h := strings.ToLower(mm.Handle)
		if mm.Label == "" && (b.rc == nil || !b.rc.Agents[h]) {
			continue // a person: nobody is held back from waking them
		}
		if strings.EqualFold(mm.Handle, m.Author.Handle) && mm.Label == "" || seen[mm.String()] {
			continue
		}
		seen[mm.String()] = true
		targets = append(targets, "@"+mm.String())
	}
	target, verb := "an agent", "was"
	if len(targets) > 0 {
		target = strings.Join(targets, ", ")
		if len(targets) > 1 {
			verb = "were"
		}
	}
	if len(m.Held) == 0 && m.HeldReason != "" {
		return "Needs a person: " + m.HeldReason // an attention message (0139)
	}
	if m.HeldReason != "" {
		return fmt.Sprintf("Agents paused: %s, so %s %s not woken. Waiting for a person to reply.", m.HeldReason, target, verb)
	}
	maxHops := b.u.cfg.API.Config().Limits.MaxHops
	if b.rc != nil && b.rc.Room.AgentHops != nil {
		maxHops = *b.rc.Room.AgentHops
	}
	if maxHops > 0 && m.Hop >= maxHops {
		return fmt.Sprintf("Agents paused: %d agent turns in a row, so %s %s not woken. Waiting for a person to reply.", m.Hop, target, verb)
	}
	return fmt.Sprintf("Agents paused: this room's budget for agents waking agents is used up, so %s %s not woken. Waiting for a person to reply.", target, verb)
}

const thumbMax = 320

func (b *msgBuilder) attachment(mv *msgView, a store.Asset) {
	href := "/api/v1/assets/" + a.ID + "/content"
	meta := a.ContentType
	if a.SniffedType != "" && a.SniffedType != "application/octet-stream" && a.SniffedType != assets.BaseType(a.ContentType) &&
		!strings.HasPrefix(assets.BaseType(a.ContentType), "text/") {
		meta += " (looks like " + a.SniffedType + ")"
	}
	meta += " · " + humanSize(a.Size)
	if a.Kind == "image" && api.Inline(a, "") {
		var thumb, display *store.Variant
		for i := range a.Variants {
			switch a.Variants[i].Name {
			case "thumb":
				thumb = &a.Variants[i]
			case "display":
				display = &a.Variants[i]
			}
		}
		if thumb != nil {
			w, h := thumb.Width, thumb.Height
			if w > thumbMax {
				h = h * thumbMax / w
				w = thumbMax
			}
			if h > 240 {
				w = w * 240 / h
				h = 240
			}
			link := href
			if display != nil {
				link = href + "/display"
			}
			mv.Images = append(mv.Images, imageView{Href: link, Src: href + "/thumb", Width: w, Height: h,
				Alt: a.Filename, Caption: a.Filename + " · " + meta})
			return
		}
	}
	fv := fileView{Href: href, Name: a.Filename, Meta: meta, Audio: api.Audio(a.ContentType)}
	if fv.Audio && a.Language != "" {
		fv.Lang = a.Language
		fv.LangName, fv.LangEnglish = voice.Name(a.Language)
	}
	mv.Files = append(mv.Files, fv)
}

// taskView shows a task. Its link opens its thread in the room it was
// announced in; only members of its team may claim it or change its status.
func (u *UI) taskView(v *viewer, rc *roomContext, t store.Task, _ bool) taskView {
	now := v.Now.In(v.Loc)
	tv := taskView{ID: t.ID, Title: t.Title, Status: t.Status, URL: roomURL(t.Room) + "/t/" + t.MessageID, StatusAction: "/tasks/" + t.ID + "/status", ReviewBuild: t.ReviewBuild,
		Closed: t.Status == "done" || t.Status == "cancelled", Room: t.Room, Editable: rc.MyTeams[t.TeamID],
		ShortID: t.ID, Words: store.TaskTitleWords(t.Title)}
	if len(t.ID) > 8 {
		tv.ShortID = strings.ToLower(t.ID[:8])
	}
	for _, n := range store.TaskIssueNumbers(t.Title) {
		tv.Issues += " " + strconv.Itoa(n)
	}
	tv.Issues = strings.TrimSpace(tv.Issues)
	switch {
	case t.ClaimedBy != nil:
		tv.Who = append(tv.Who, whoLine{Prefix: "Claimed by", whoView: rc.who(*t.ClaimedBy)})
	case t.Assignee != nil:
		tv.Who = append(tv.Who, whoLine{Prefix: "Assigned to", whoView: rc.who(*t.Assignee)})
	}
	if t.Reviewer != nil {
		tv.Who = append(tv.Who, whoLine{Prefix: "Reviewer", whoView: rc.who(*t.Reviewer)})
	}
	if t.DueAt != nil {
		tv.Due = "Due " + dayLabel(t.DueAt.In(v.Loc), now)
		if dayKey(t.DueAt.In(v.Loc)) == dayKey(now) {
			tv.Due = "Due today"
		}
	}
	if t.Status == "claimed" {
		switch {
		case t.WorkingSince != nil:
			tv.Working = "Working since " + when(t.WorkingSince.In(v.Loc), now)
		case t.ClaimedAt != nil:
			tv.Working = "Claimed " + when(t.ClaimedAt.In(v.Loc), now) + ", not working now"
		}
	}
	if t.Progress != nil && !tv.Closed {
		tv.Progress = progressViewOf(t.Progress, v.Now)
	}
	if note := strings.TrimSpace(t.StatusNote); note != "" {
		tv.StatusNote = note
		if t.StatusNoteBy != nil {
			tv.NoteBy = firstName(rc.who(*t.StatusNoteBy).Name)
		}
		if t.StatusNoteAt != nil {
			tv.NoteMeta = when(t.StatusNoteAt.In(v.Loc), now)
		}
	}
	if t.Status == "open" && tv.Editable && !rc.roomRetired(t.RoomID) {
		tv.Claimable = true
		tv.Action = "/tasks/" + t.ID + "/claim"
	}
	creator := rc.who(t.CreatedBy)
	tv.Created = "Created by " + firstName(creator.Name) + ", " + shortDate(t.CreatedAt.In(v.Loc), now)
	switch t.Status {
	case "done":
		tv.Updated = "Done " + when(t.UpdatedAt.In(v.Loc), now)
	case "cancelled":
		tv.Updated = "Cancelled " + when(t.UpdatedAt.In(v.Loc), now)
	default:
		tv.Updated = "Updated " + when(t.UpdatedAt.In(v.Loc), now)
	}
	return tv
}
