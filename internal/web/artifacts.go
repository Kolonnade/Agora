package web

// Artifacts (0075, 0092): /a/{id} is a viewer. A slim bar (title, who and
// when, Share, Open in a new tab, a menu with versions, files and Delete)
// and the artifact filling the rest of the window in a sandboxed frame.
// The web app only views and shares artifacts: agents (and anyone's key)
// publish them through the API and MCP. Sharing goes through the REST API
// like every other change. A public artifact ("anyone with the link")
// opens for anyone, signed in or not. Links name an artifact by its short
// id (internal/shortid); the UUID works too and moves to the short link.
// The list of artifacts (/a) and the cards in rooms are in artifact_list.go
// (0078).

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Portiko/rp"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// sideCookie remembers that the viewer hid the sidebar on artifact pages
// (0092), so the page is drawn that way from the start. agora.js sets it.
const sideCookie = "agora_side"

// artifactShareView is the Share panel's controls on /a/{id} (0076,
// 0092), for those who can share the artifact.
type artifactShareView struct {
	Action          string // the artifact's page, /a/{short id}
	Grants          []store.ArtifactGrant
	Rooms           []store.Room
	Teams           []store.Team
	IsOwner         bool // may change editors_can_share
	EditorsCanShare bool
	Error           string
	Member          string // the handle typed, kept on an error
}

// artifactVersionView is one row of the versions list.
type artifactVersionView struct {
	N     int
	By    store.ArtifactMember
	At    string
	Files int
	Size  int64
	Shown bool
}

// artifactData is the /a/{id} page.
type artifactData struct {
	A       store.Artifact
	ID      string // the short id, for links
	Link    string // the page's full link, to copy
	Version int    // the version shown
	Current bool
	Frame   string // the content link for the frame
	// Open is "Open in a new tab": /a/{id}/full, which sends the tab on to
	// a fresh content link.
	Open     string
	Files    []store.ArtifactFile
	Versions []artifactVersionView
	Updated  string
	Role     string // owner, editor, viewer, or "" (public, no grant)
	// Signed is a signed-in viewer; Anon a signed-out visitor of a public
	// artifact, who gets no app around it (0092). SignIn brings them back.
	Signed bool
	Anon   bool
	SignIn string
	// Share is the Share panel's controls; nil: the viewer cannot share it.
	Share     *artifactShareView
	ShareOpen bool   // the panel starts open (after a change, or an error)
	Notice    string // a refused share, for one who cannot share
	// SideHidden: the viewer hid the sidebar here.
	SideHidden bool
	// CanDelete offers Delete (the owner); DeleteAfter says when a
	// deletion now would be final (0077).
	CanDelete   bool
	DeleteAfter string
	// Pending, when set, is the whole page: the owner's artifact pending
	// deletion, with Restore (0077). Nothing else is set then.
	Pending *pendingArtifactView
}

// artifactID is the artifact in the path as a UUID: a short id or a UUID.
// Anything else is returned as it is, and found nowhere.
func artifactID(r *http.Request) string {
	if id, _, ok := shortid.Resolve(r.PathValue("id")); ok {
		return id
	}
	return r.PathValue("id")
}

// artifactPath is the artifact's page.
func artifactPath(id string) string { return "/a/" + shortid.Of(id) }

// withSession attaches the viewer's session to the request when there is a
// valid one (rp.OptionalUser), and never requires one: for pages anyone may
// open (a public artifact, its content, a frame that sends no cookies),
// where a missing or stale session must not send the visitor to sign in.
func (u *UI) withSession(h http.Handler) http.Handler {
	if u.cfg.RP == nil {
		return h
	}
	return u.cfg.RP.OptionalUser(h)
}

// hasViewer reports whether the request is a signed-in member's.
func (u *UI) hasViewer(r *http.Request) bool {
	if u.member != nil {
		_, ok := u.member(r)
		return ok
	}
	_, ok := rp.SessionFrom(r.Context())
	return ok
}

// signInURL sends a visitor to sign in and back to r's page.
func signInURL(r *http.Request) string {
	return "/auth/login?return_to=" + url.QueryEscape(r.URL.RequestURI())
}

// artifactRoute is GET /a/{id}: the UUID form moves to the short link;
// a signed-in member gets the viewer in the app; anyone else gets a public
// artifact on its own, or is asked to sign in.
func (u *UI) artifactRoute(w http.ResponseWriter, r *http.Request) {
	id, wasUUID, ok := shortid.Resolve(r.PathValue("id"))
	if !ok {
		u.notFound(w, r)
		return
	}
	if wasUUID {
		to := artifactPath(id)
		if r.URL.RawQuery != "" {
			to += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, to, http.StatusMovedPermanently)
		return
	}
	if u.hasViewer(r) {
		u.signedIn(u.artifactPage).ServeHTTP(w, r)
		return
	}
	art, err := u.st.GetArtifact(r.Context(), id)
	if err != nil || !art.Public {
		// Missing, private or deleted: the same answer, sign in. A member
		// with access comes back to it.
		http.Redirect(w, r, signInURL(r), http.StatusFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	u.renderArtifact(w, r, nil, http.StatusOK, art, api.ArtifactAccess{}, artifactShareForm{})
}

// artifactFull is GET /a/{id}/full, "Open in a new tab": it checks who is
// asking and sends the tab to a fresh content link for them. A member with
// access gets a link with a one-time ticket for its first load (0091),
// anyone else a public artifact's link for anyone.
func (u *UI) artifactFull(w http.ResponseWriter, r *http.Request) {
	if u.hasViewer(r) {
		u.signedIn(func(w http.ResponseWriter, r *http.Request, v *viewer) { u.artifactFullFor(w, r, v) }).ServeHTTP(w, r)
		return
	}
	u.artifactFullFor(w, r, nil)
}

func (u *UI) artifactFullFor(w http.ResponseWriter, r *http.Request, v *viewer) {
	w.Header().Set("Cache-Control", "no-store")
	art, err := u.st.GetArtifact(r.Context(), artifactID(r))
	var acc api.ArtifactAccess
	if err == nil && v != nil {
		acc, err = u.cfg.API.ArtifactAccessFor(r.Context(), v.principal(), art)
	}
	if err != nil || (!acc.View && !art.Public) {
		if v == nil {
			http.Redirect(w, r, signInURL(r), http.StatusFound)
			return
		}
		u.notFound(w, r)
		return
	}
	if !acc.View {
		http.Redirect(w, r, u.cfg.API.ArtifactContentURL(art.ID, art.Version, api.ArtifactPublicViewer), http.StatusFound)
		return
	}
	ver := art.Version
	if s := r.URL.Query().Get("version"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > art.Version {
			u.notFound(w, r)
			return
		}
		ver = n
	}
	http.Redirect(w, r, u.cfg.API.ArtifactFrameURL(art.ID, ver, v.M.ID), http.StatusFound)
}

// artifactFor loads the artifact in the path if v may see it (through a
// grant: a public artifact's page opens for anyone, but nothing else about
// it does).
func (u *UI) artifactFor(r *http.Request, v *viewer) (store.Artifact, api.ArtifactAccess, error) {
	art, err := u.st.GetArtifact(r.Context(), artifactID(r))
	if err != nil {
		return art, api.ArtifactAccess{}, err
	}
	acc, err := u.cfg.API.ArtifactAccessFor(r.Context(), v.principal(), art)
	if err == nil && !acc.View {
		err = store.ErrNotFound
	}
	return art, acc, err
}

func (u *UI) artifactPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	art, err := u.st.GetArtifact(r.Context(), artifactID(r))
	if isNotFound(err) && u.pendingArtifactPage(w, r, v) {
		return
	}
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	acc, err := u.cfg.API.ArtifactAccessFor(r.Context(), v.principal(), art)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	if !acc.View && !art.Public {
		u.notFound(w, r)
		return
	}
	u.renderArtifact(w, r, v, http.StatusOK, art, acc, artifactShareForm{Open: r.URL.Query().Has("share")})
}

// artifactShareForm is what a Share form sent, kept when it fails.
type artifactShareForm struct {
	Error  string
	Member string
	Open   bool
}

// renderArtifact draws the viewer for v, or for a signed-out visitor
// (v nil) of a public artifact. Without a grant (acc.View false: public)
// only the current version shows, and none of its versions or files.
func (u *UI) renderArtifact(w http.ResponseWriter, r *http.Request, v *viewer, status int, art store.Artifact, acc api.ArtifactAccess, sf artifactShareForm) {
	ctx := r.Context()
	ver := art.Version
	if s := r.URL.Query().Get("version"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > art.Version || (!acc.View && n != art.Version) {
			u.notFound(w, r)
			return
		}
		ver = n
	}
	tv := v
	if tv == nil {
		tv = &viewer{Loc: viewerLocation(r), Now: time.Now()}
	}
	short := shortid.Of(art.ID)
	d := artifactData{A: art, ID: short, Link: strings.TrimSuffix(u.cfg.BaseURL, "/") + "/a/" + short,
		Version: ver, Current: ver == art.Version, Updated: instructionTime(art.UpdatedAt, tv), Role: acc.Role,
		Signed: v != nil, Anon: v == nil, SignIn: signInURL(r), ShareOpen: sf.Open || sf.Error != "",
		CanDelete: acc.Owner}
	d.Open = "/a/" + short + "/full"
	if !d.Current {
		d.Open += "?version=" + strconv.Itoa(ver)
	}
	if acc.View {
		d.Frame = u.cfg.API.ArtifactFrameURL(art.ID, ver, v.M.ID)
		var err error
		if d.Files, err = u.st.ArtifactFiles(ctx, art.ID, ver); err != nil {
			u.serverError(w, r, err)
			return
		}
		versions, err := u.st.ArtifactVersions(ctx, art.ID)
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		for _, x := range versions {
			d.Versions = append(d.Versions, artifactVersionView{N: x.Version, By: x.CreatedBy, At: instructionTime(x.CreatedAt, v), Files: x.Files, Size: x.Size, Shown: x.Version == ver})
		}
	} else {
		// Public, and no grant: a link for anyone, cut off the moment it
		// stops being public.
		d.Frame = u.cfg.API.ArtifactContentURL(art.ID, ver, api.ArtifactPublicViewer)
	}
	if acc.Owner {
		d.DeleteAfter = u.artifactDeleteAfter(v)
	}
	if v == nil {
		u.render(w, r, status, "artifact", &page{Title: art.Title, Frame: "bare", Data: d})
		return
	}
	if c, err := r.Cookie(sideCookie); err == nil && c.Value == "hidden" {
		d.SideHidden = true
	}
	if acc.Share {
		sv := &artifactShareView{Action: "/a/" + short, IsOwner: acc.Owner, EditorsCanShare: art.EditorsCanShare, Error: sf.Error, Member: sf.Member}
		var err error
		if sv.Grants, err = u.st.ArtifactGrants(ctx, art.ID); err == nil {
			if sv.Rooms, err = u.st.RoomsFor(ctx, v.M.ID); err == nil {
				sv.Teams, err = u.st.TeamsFor(ctx, v.M.ID)
			}
		}
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		d.Share = sv
	} else {
		d.Notice = sf.Error
	}
	side, _, err := u.sidebar(ctx, v, "", "artifacts")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	u.render(w, r, status, "artifact", &page{Title: art.Title + " · Agora", Me: &v.M, Side: side, Heading: art.Title, SideHidden: d.SideHidden, Data: d})
}

// afterShare goes back to the artifact with the Share panel open.
func afterShare(w http.ResponseWriter, r *http.Request, art store.Artifact) {
	http.Redirect(w, r, artifactPath(art.ID)+"?share", http.StatusSeeOther)
}

// shareArtifact is the Share panel's add forms (0076): {member | room |
// team, role}, through the API, which checks who may share.
func (u *UI) shareArtifact(w http.ResponseWriter, r *http.Request, v *viewer) {
	art, acc, err := u.artifactFor(r, v)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	body := map[string]any{"role": r.FormValue("role")}
	member := strings.TrimSpace(r.FormValue("member"))
	for _, k := range []string{"member", "room", "team"} {
		if s := strings.TrimSpace(r.FormValue(k)); s != "" {
			body[k] = s
		}
	}
	if len(body) == 1 {
		u.renderShareError(w, r, v, art, acc, "Choose a person or agent, a room or a team to share with.", member)
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/artifacts/"+url.PathEscape(art.ID)+"/access", body)
	if !res.OK() {
		u.renderShareError(w, r, v, art, acc, res.Message(), member)
		return
	}
	afterShare(w, r, art)
}

// unshareArtifact is a grant's Remove button.
func (u *UI) unshareArtifact(w http.ResponseWriter, r *http.Request, v *viewer) {
	art, acc, err := u.artifactFor(r, v)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	res := u.apiCall(r, "DELETE", "/api/v1/artifacts/"+url.PathEscape(art.ID)+"/access/"+url.PathEscape(r.PathValue("grant")), nil)
	if !res.OK() {
		u.renderShareError(w, r, v, art, acc, res.Message(), "")
		return
	}
	afterShare(w, r, art)
}

// artifactSettings is the owner's "editors can share" switch.
func (u *UI) artifactSettings(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.patchArtifactForm(w, r, v, map[string]any{"editors_can_share": r.FormValue("editors_can_share") == "on"})
}

// artifactPublic is General access (0092): "Only people with access"
// (public=0) or "Anyone with the link" (public=1).
func (u *UI) artifactPublic(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.patchArtifactForm(w, r, v, map[string]any{"public": r.FormValue("public") == "1"})
}

func (u *UI) patchArtifactForm(w http.ResponseWriter, r *http.Request, v *viewer, body map[string]any) {
	art, acc, err := u.artifactFor(r, v)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	res := u.apiCall(r, "PATCH", "/api/v1/artifacts/"+url.PathEscape(art.ID), body)
	if !res.OK() {
		u.renderShareError(w, r, v, art, acc, res.Message(), "")
		return
	}
	afterShare(w, r, art)
}

func (u *UI) renderShareError(w http.ResponseWriter, r *http.Request, v *viewer, art store.Artifact, acc api.ArtifactAccess, msg, member string) {
	u.renderArtifact(w, r, v, http.StatusUnprocessableEntity, art, acc, artifactShareForm{Error: msg, Member: member, Open: true})
}
