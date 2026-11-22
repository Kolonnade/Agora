package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/store"
)

// A room's git repository and its members' git status (0034).

// GitStaleAfter is the age after which a git snapshot is shown as stale.
const GitStaleAfter = time.Hour

// optRepo is the repo field of PATCH /api/v1/rooms/{room}: an object
// {remote, branch, name}, a remote string, or null to unlink.
type optRepo struct {
	Set  bool
	Repo *repoIn
}

type repoIn struct {
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Name   string `json:"name"`
}

func (o *optRepo) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		if strings.TrimSpace(s) != "" {
			o.Repo = &repoIn{Remote: s}
		}
		return nil
	}
	var in repoIn
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Remote) != "" {
		o.Repo = &in
	}
	return nil
}

// roomRepo checks a repo setting and returns the store's form (nil to
// unlink), or an error message.
func roomRepo(in *repoIn) (*store.RoomRepo, string) {
	if in == nil {
		return nil, ""
	}
	remote, err := gitstatus.NormalizeRemote(in.Remote)
	if err != nil {
		return nil, "repo.remote: " + err.Error()
	}
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		branch = "main"
	}
	if !gitstatus.ValidBranch(branch) {
		return nil, "repo.branch must be a plain branch name such as main (letters, digits, . _ - and /)"
	}
	name := strings.TrimSpace(in.Name)
	if utf8.RuneCountInString(name) > 80 || strings.ContainsAny(name, "\r\n") {
		return nil, "repo.name is at most 80 characters, one line"
	}
	return &store.RoomRepo{Remote: remote, Branch: branch, Name: name}, ""
}

// GitStatusView is the answer of GET /api/v1/rooms/{room}/git.
type GitStatusView struct {
	Repo       *store.RoomRepo     `json:"repo"`
	Snapshots  []store.GitSnapshot `json:"snapshots"`
	Branches   []GitBranch         `json:"branches"`
	StaleAfter int                 `json:"stale_after_seconds"`
	Unpushed   int                 `json:"unpushed"`
	Requested  *int                `json:"requested,omitempty"`
}

// GitBranch is one branch across the room's checkouts: who is on it, and
// how far it is from its upstream and from origin/<default>.
type GitBranch struct {
	Branch         string   `json:"branch"`
	Members        []string `json:"members"`
	Ahead          int      `json:"ahead"`
	Behind         int      `json:"behind"`
	AheadOfDefault int      `json:"ahead_of_default"`
	Upstream       string   `json:"upstream,omitempty"`
	Unpushed       bool     `json:"unpushed"`
	Uncommitted    bool     `json:"uncommitted"`
}

// GitStatus builds what a room's Git tab and GET .../git show: the stored
// snapshots marked stale, and the branches across them.
func GitStatus(snaps []store.GitSnapshot, repo *store.RoomRepo, now time.Time) GitStatusView {
	out := GitStatusView{Repo: repo, Snapshots: snaps, Branches: []GitBranch{}, StaleAfter: int(GitStaleAfter.Seconds())}
	index := map[string]int{}
	if out.Snapshots == nil {
		out.Snapshots = []store.GitSnapshot{}
	}
	for i := range out.Snapshots {
		g := &out.Snapshots[i]
		g.Stale = now.Sub(g.ReportedAt) > GitStaleAfter || (g.Source == "runner" && g.RunnerOnline != nil && !*g.RunnerOnline)
		s := g.Summary
		if s.Unavailable != "" {
			continue
		}
		name := s.Branch
		if s.Detached || name == "" {
			name = "(detached)"
		}
		k, seen := index[name]
		if !seen {
			k = len(out.Branches)
			index[name] = k
			out.Branches = append(out.Branches, GitBranch{Branch: name, Members: []string{}, AheadOfDefault: -1})
		}
		b := &out.Branches[k]
		b.Members = append(b.Members, "@"+g.Member.Handle)
		b.Ahead, b.Behind = max(b.Ahead, s.Ahead), max(b.Behind, s.Behind)
		b.AheadOfDefault = max(b.AheadOfDefault, s.AheadOfDefault)
		if b.Upstream == "" {
			b.Upstream = s.Upstream
		}
		if s.Unpushed() {
			if !b.Unpushed {
				out.Unpushed++
			}
			b.Unpushed = true
		}
		if !s.Clean() {
			b.Uncommitted = true
		}
	}
	return out
}

func (a *API) getRoomGit(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	a.writeRoomGit(w, r, rm, nil)
}

func (a *API) writeRoomGit(w http.ResponseWriter, r *http.Request, rm store.Room, requested *int) {
	var snaps []store.GitSnapshot
	if rm.Repo != nil {
		var err error
		if snaps, err = a.st.GitSnapshots(r.Context(), rm.ID, rm.Repo.Remote); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	out := GitStatus(snaps, rm.Repo, time.Now())
	out.Requested = requested
	writeJSON(w, http.StatusOK, out)
}

// refreshRoomGit asks the room's agents' runners for fresh snapshots; it
// answers with what is stored now and how many owners' runners were
// asked.
func (a *API) refreshRoomGit(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	if rm.Repo == nil {
		writeErr(w, http.StatusConflict, "no_repo", "room #"+rm.Slug+" is not linked to a git repository (PATCH /api/v1/rooms/"+rm.Slug+" {repo})")
		return
	}
	n := 0
	if !rm.Retired() {
		var err error
		if n, err = a.st.RequestGitRefresh(r.Context(), rm.ID, principal(r).MemberID); err != nil {
			a.fail(w, r, err)
			return
		}
	}
	a.writeRoomGit(w, r, rm, &n)
}

var checkoutRE = regexp.MustCompile(`^[a-f0-9]{8,64}$`)

// gitReportIn is a report of one checkout.
type gitReportIn struct {
	// Room and Agent are for the runner's report only.
	Room     string            `json:"room"`
	Agent    string            `json:"agent"`
	Checkout string            `json:"checkout"`
	Source   string            `json:"source"`
	Summary  gitstatus.Summary `json:"summary"`
}

// checkReport checks a report against the room's repo and returns the
// error to answer with (status 0 when it is fine).
func checkReport(in *gitReportIn, repo *store.RoomRepo, slug string) (int, string, string) {
	if repo == nil {
		return http.StatusConflict, "no_repo", "room #" + slug + " is not linked to a git repository"
	}
	if !checkoutRE.MatchString(in.Checkout) {
		return http.StatusBadRequest, "invalid", "checkout is an opaque id: 8 to 64 lower-case hex digits (never a path)"
	}
	remote, err := gitstatus.NormalizeRemote(in.Summary.Remote)
	if err != nil || remote != repo.Remote {
		return http.StatusConflict, "repo_mismatch", "the summary's remote is not this room's repository, " + repo.Remote
	}
	in.Summary.Remote = remote
	return 0, "", ""
}

// reportRoomGit stores the caller's own checkout's summary (kolo CLI, or
// kolo mcp for 0035).
func (a *API) reportRoomGit(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.writableRoom(w, r)
	if !ok {
		return
	}
	var in gitReportIn
	if !decode(w, r, &in) {
		return
	}
	if in.Room != "" || in.Agent != "" {
		bad(w, "room and agent are for runners (POST /api/v1/runner/git); this reports your own checkout")
		return
	}
	switch in.Source {
	case "":
		in.Source = "cli"
	case "cli", "mcp":
	default:
		bad(w, "source is cli or mcp")
		return
	}
	if st, code, msg := checkReport(&in, rm.Repo, rm.Slug); st != 0 {
		writeErr(w, st, code, msg)
		return
	}
	changed, err := a.st.ReportGit(r.Context(), store.GitReport{RoomID: rm.ID, MemberID: principal(r).MemberID, Checkout: in.Checkout, Source: in.Source, Summary: in.Summary})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed})
}

// runnerGit stores the summary of an agent's checkout, sent by its
// owner's runner. The agent must be the owner's, active and in the room.
func (a *API) runnerGit(w http.ResponseWriter, r *http.Request) {
	var in gitReportIn
	if !decode(w, r, &in) {
		return
	}
	if in.Room == "" || in.Agent == "" {
		bad(w, "room and agent are required")
		return
	}
	if in.Source != "" && in.Source != "runner" {
		bad(w, "source is runner")
		return
	}
	in.Source = "runner"
	roomID, agentID, repo, retired, err := a.st.OwnAgentInRoom(r.Context(), in.Room, strings.TrimPrefix(in.Agent, "@"), principal(r).MemberID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !principal(r).AllowsRoom(roomID)) {
		notFound(w)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if retired {
		writeErr(w, http.StatusConflict, "room_retired", "the room is retired")
		return
	}
	if st, code, msg := checkReport(&in, repo, in.Room); st != 0 {
		writeErr(w, st, code, msg)
		return
	}
	changed, err := a.st.ReportGit(r.Context(), store.GitReport{RoomID: roomID, MemberID: agentID, Checkout: in.Checkout, Source: "runner", Summary: in.Summary})
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed})
}

// claimGitRequest hands a runner that understands git_status claims an
// open refresh request, as a claim that starts no model.
func (a *API) claimGitRequest(w http.ResponseWriter, r *http.Request, ownerID string) bool {
	q, err := a.st.ClaimGitRequest(r.Context(), ownerID)
	if err != nil {
		a.log.Warn("git request", "err", err)
		return false
	}
	if q == nil {
		return false
	}
	agents := make([]map[string]string, 0, len(q.Agents))
	for _, ag := range q.Agents {
		agents = append(agents, map[string]string{"id": ag.ID, "handle": ag.Handle, "name": ag.Name})
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": map[string]any{
		"id": "git-" + q.ID, "kind": "git_status",
		"room":   map[string]any{"id": q.RoomID, "slug": q.RoomSlug, "name": q.RoomName},
		"repo":   q.Repo,
		"agents": agents,
	}})
	return true
}
