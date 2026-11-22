package web

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/store"
)

// The Git tab (0034): the room's repository and the latest git status of
// each member's checkout, as kolo reported it.

type gitPageData struct {
	Repo          *store.RoomRepo
	RefreshAction string
	SettingsURL   string
	IsOwner       bool
	Cards         []gitCard
	Branches      []api.GitBranch
	Unpushed      int
	StaleAfter    string
}

type gitCard struct {
	ID, Name, Handle, Initials, AvatarURL string
	Agent                                 bool
	Source, Checkout                      string
	S                                     gitstatus.Summary
	Head                                  string
	Clean                                 bool
	Unpushed                              bool
	Commits                               []gitCommitRow
	// Worktrees are "branch @ head" for each worktree (no paths).
	Worktrees           []string
	Updated, UpdatedISO string
	Stale               bool
	StaleWhy            string
	// Changes says what changed since the snapshot before (the branch, the
	// HEAD, the counts), or "".
	Changes string
}

type gitCommitRow struct {
	Hash, Subject, Author, When, ISO string
}

func (u *UI) gitPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	ctx := r.Context()
	rc, err := u.loadRoom(ctx, v, r.PathValue("room"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	base := roomURL(rc.Room.Slug)
	d := &gitPageData{Repo: rc.Room.Repo, RefreshAction: base + "/git/refresh", SettingsURL: base + "/settings#s-repo", IsOwner: rc.View.IsOwner,
		StaleAfter: plural(int64(api.GitStaleAfter/time.Minute), "minute", "minutes")}
	if rc.Room.Repo != nil {
		snaps, err := u.st.GitSnapshots(ctx, rc.Room.ID, rc.Room.Repo.Remote)
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		now := time.Now()
		gs := api.GitStatus(snaps, rc.Room.Repo, now)
		d.Branches, d.Unpushed = gs.Branches, gs.Unpushed
		for _, g := range gs.Snapshots {
			d.Cards = append(d.Cards, gitCardOf(g, v, now))
		}
	}
	p := &page{Title: "Git · " + rc.Room.Slug + " · Agora", Me: &v.M, Room: rc.View, Tab: "git", Data: d}
	if p.Side, _, err = u.sidebar(ctx, v, rc.Room.Slug, ""); err != nil {
		u.serverError(w, r, err)
		return
	}
	cursor, _ := u.st.LatestEventID(ctx)
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, RoomID: rc.Room.ID, Room: rc.Room.Slug, Page: "git"}
	p.Notice = gitNotice(r)
	u.render(w, r, http.StatusOK, "git", p)
}

func gitCardOf(g store.GitSnapshot, v *viewer, now time.Time) gitCard {
	c := gitCard{ID: g.Member.ID, Name: g.Member.Name, Handle: g.Member.Handle, Initials: initials(g.Member.Name, g.Member.Handle),
		AvatarURL: localAvatar(g.Member.Avatar), Agent: g.Member.Kind == "agent", Source: g.Source, S: g.Summary,
		Clean: g.Summary.Clean(), Unpushed: g.Summary.Unpushed(), Stale: g.Stale,
		Updated: strings.ToLower(ago(g.ReportedAt, now)), UpdatedISO: g.ReportedAt.UTC().Format(time.RFC3339)}
	if c.Name == "" {
		c.Name = "@" + c.Handle
	}
	if len(g.Checkout) >= 6 {
		c.Checkout = g.Checkout[:6]
	}
	c.Head = shortHash(g.Summary.Head)
	if g.Stale {
		c.StaleWhy = "Not updated for a while."
		if g.Source == "runner" && g.RunnerOnline != nil && !*g.RunnerOnline {
			c.StaleWhy = "Its runner is offline."
		}
	}
	for _, cm := range g.Summary.Commits {
		row := gitCommitRow{Hash: shortHash(cm.Hash), Subject: cm.Subject, Author: cm.Author}
		if !cm.Time.IsZero() {
			row.When = strings.ToLower(ago(cm.Time, now))
			row.ISO = cm.Time.UTC().Format(time.RFC3339)
		}
		c.Commits = append(c.Commits, row)
	}
	for _, wt := range g.Summary.Worktrees {
		s := wt.Branch
		if wt.Detached || s == "" {
			s = "(detached)"
		}
		if h := shortHash(wt.Head); h != "" {
			s += " @ " + h
		}
		c.Worktrees = append(c.Worktrees, s)
	}
	if p := g.Prev; p != nil {
		var ch []string
		if p.Branch != g.Summary.Branch {
			ch = append(ch, "branch "+orDash(p.Branch)+" → "+orDash(g.Summary.Branch))
		} else if p.Head != g.Summary.Head && g.Summary.Head != "" {
			ch = append(ch, "HEAD "+orDash(shortHash(p.Head))+" → "+shortHash(g.Summary.Head))
		}
		if p.Ahead != g.Summary.Ahead {
			ch = append(ch, "ahead "+strconv.Itoa(p.Ahead)+" → "+strconv.Itoa(g.Summary.Ahead))
		}
		if p.Clean() != g.Summary.Clean() {
			if g.Summary.Clean() {
				ch = append(ch, "now clean")
			} else {
				ch = append(ch, "now has uncommitted changes")
			}
		}
		c.Changes = strings.Join(ch, ", ")
	}
	return c
}

func shortHash(h string) string {
	if len(h) > 7 {
		return h[:7]
	}
	return h
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

func gitNotice(r *http.Request) *notice {
	switch r.URL.Query().Get("done") {
	case "refresh":
		n := r.URL.Query().Get("asked")
		if n == "0" {
			return &notice{Kind: "success", Title: "Refresh asked.", Text: "No runner needed asking just now (one was asked within the last minute, or no agent here has a runner). The cards update as reports arrive."}
		}
		return &notice{Kind: "success", Title: "Refresh asked.", Text: "The runners of this room's agents report within seconds, without starting a model. The cards update as reports arrive."}
	case "repo":
		return &notice{Kind: "success", Title: "Repository saved."}
	}
	return nil
}

// refreshGit asks the room's agents' runners for fresh snapshots.
func (u *UI) refreshGit(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", u.roomPath(r)+"/git/refresh", map[string]any{})
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	var out struct {
		Requested int `json:"requested"`
	}
	_ = res.Decode(&out)
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/git?done=refresh&asked="+strconv.Itoa(out.Requested), http.StatusSeeOther)
}

// updateRoomRepo saves the Repository card of the room's settings: a
// remote (blank unlinks), a default branch and a display name.
func (u *UI) updateRoomRepo(w http.ResponseWriter, r *http.Request, v *viewer) {
	remote := strings.TrimSpace(r.PostFormValue("remote"))
	branch := strings.TrimSpace(r.PostFormValue("branch"))
	name := strings.TrimSpace(r.PostFormValue("repo_name"))
	var repo any
	if remote != "" && r.PostFormValue("action") != "unlink" {
		repo = map[string]string{"remote": remote, "branch": branch, "name": name}
	}
	res := u.apiCall(r, "PATCH", u.roomPath(r), map[string]any{"repo": repo})
	if !res.OK() {
		if res.Status == http.StatusNotFound || res.Status == http.StatusForbidden {
			u.apiFailure(w, r, res)
			return
		}
		u.renderSettings(w, r, v, http.StatusUnprocessableEntity, &settingsData{RepoRemote: remote, RepoBranch: branch, RepoName: name,
			RepoError: strings.TrimPrefix(res.Message(), "repo.")})
		return
	}
	dest := roomURL(r.PathValue("room")) + "/settings?done=saved#s-repo"
	if repo != nil {
		dest = roomURL(r.PathValue("room")) + "/git?done=repo"
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// repoSettings fills the Repository card from the room, unless the form is
// being shown again with an error.
func repoSettings(d *settingsData, rm store.Room) {
	if d.RepoError != "" || rm.Repo == nil {
		return
	}
	d.RepoRemote, d.RepoBranch, d.RepoName, d.RepoURL = rm.Repo.Remote, rm.Repo.Branch, rm.Repo.Name, rm.Repo.URL
	d.HasRepo = true
	d.GitURL = roomURL(rm.Slug) + "/git"
}
