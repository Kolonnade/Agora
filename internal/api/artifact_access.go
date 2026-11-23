package api

// Sharing artifacts (0076). A grant gives a member (person or agent), a room
// or a team the viewer or editor role on one artifact; ArtifactAccessFor
// follows grants by current membership, so leaving a room or team, or a
// revoke, takes effect on the next request, content links included.
//
// Who shares: the owner (their session, or their key with artifacts:share),
// the owner's hosted agents with artifacts:share (only artifacts the owner
// owns: anything else is the same 404 as a missing artifact), and editors
// if the owner allows it (editors_can_share). Every grant and revoke is
// audited.

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// shareable loads the artifact in the path for a sharing route: the caller
// must be able to share it. Someone who can see it but not share it gets
// 403; a hosted agent gets 404 for anything its owner does not own, so it
// learns nothing about other people's artifacts.
func (a *API) shareable(w http.ResponseWriter, r *http.Request) (store.Artifact, ArtifactAccess, bool) {
	art, acc, ok := a.artifact(w, r)
	if !ok {
		return art, acc, false
	}
	if acc.Share {
		return art, acc, true
	}
	if principal(r).IsAgent() {
		notFound(w)
		return art, acc, false
	}
	msg := "only this artifact's owner can share it"
	if acc.Edit {
		msg = "only this artifact's owner can share it; its owner has not let editors share"
	}
	writeErr(w, http.StatusForbidden, "forbidden", msg)
	return art, acc, false
}

// auditArtifact logs a change to an artifact's access for the caller, and,
// when the caller is not the owner (one of the owner's agents, or an
// editor), for the owner too, so the owner's log shows who changed it.
func (a *API) auditArtifact(r *http.Request, art store.Artifact, action, roomID, what string) {
	a.audit(r, action, roomID, art.ID+" "+what)
	if p := principal(r); p.MemberID != art.OwnerID() {
		a.st.Audit(r.Context(), art.OwnerID(), p.KeyID, p.KeyLabel, action, roomID, art.ID+" "+what+" by @"+p.Handle)
	}
}

// accessView is an artifact's access as the API answers with it.
func (a *API) accessView(r *http.Request, art store.Artifact) (map[string]any, error) {
	grants, err := a.st.ArtifactGrants(r.Context(), art.ID)
	if err != nil {
		return nil, err
	}
	if grants == nil {
		grants = []store.ArtifactGrant{}
	}
	return map[string]any{"artifact_id": art.ID, "owner": art.Owner, "editors_can_share": art.EditorsCanShare, "public": art.Public, "grants": grants}, nil
}

func (a *API) listArtifactAccess(w http.ResponseWriter, r *http.Request) {
	art, _, ok := a.shareable(w, r)
	if !ok {
		return
	}
	out, err := a.accessView(r, art)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// grantArtifact gives {member | room | team} a role (viewer, the default,
// or editor). A grantee that already has a grant gets the new role.
func (a *API) grantArtifact(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Member string `json:"member"`
		Room   string `json:"room"`
		Team   string `json:"team"`
		Role   string `json:"role"`
	}
	if !decode(w, r, &in) {
		return
	}
	art, _, ok := a.shareable(w, r)
	if !ok {
		return
	}
	in.Member, in.Room, in.Team = strings.TrimSpace(in.Member), strings.TrimSpace(in.Room), strings.TrimSpace(in.Team)
	n := 0
	for _, s := range []string{in.Member, in.Room, in.Team} {
		if s != "" {
			n++
		}
	}
	if n != 1 {
		bad(w, "send exactly one of member (a person's or agent's handle), room or team")
		return
	}
	if in.Role == "" {
		in.Role = store.ArtifactViewer
	}
	if in.Role != store.ArtifactViewer && in.Role != store.ArtifactEditor {
		bad(w, "role is viewer (see it) or editor (also publish new versions)")
		return
	}
	var to store.Grantee
	roomID := ""
	switch {
	case in.Member != "":
		m, err := a.st.MemberByHandleOrEmail(r.Context(), strings.TrimPrefix(in.Member, "@"))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("member: no one has the handle %q", in.Member))
				return
			}
			a.fail(w, r, err)
			return
		}
		if m.ID == art.OwnerID() {
			bad(w, "member: @"+m.Handle+" owns this artifact and can already do anything with it")
			return
		}
		to.MemberID = m.ID
	case in.Room != "":
		ref := strings.TrimPrefix(in.Room, "#")
		rm, err := a.st.RoomFor(r.Context(), ref, p.MemberID)
		if err != nil || !p.AllowsRoom(rm.ID) {
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				a.fail(w, r, err)
				return
			}
			writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("room: you are not in a room %q; you can share only with rooms you are in", in.Room))
			return
		}
		to.RoomID, roomID = rm.ID, rm.ID
	default:
		t, err := a.st.TeamFor(r.Context(), in.Team, p.MemberID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("team: you are not on a team %q; you can share only with teams you are on", in.Team))
				return
			}
			a.fail(w, r, err)
			return
		}
		to.TeamID = t.ID
	}
	g, changed, err := a.st.GrantArtifact(r.Context(), art.ID, to, in.Role, p.MemberID, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if changed {
		a.auditArtifact(r, art, "artifact.share", roomID, g.Describe())
	}
	writeJSON(w, http.StatusOK, map[string]any{"grant": g, "changed": changed})
}

func (a *API) revokeArtifactGrant(w http.ResponseWriter, r *http.Request) {
	art, _, ok := a.shareable(w, r)
	if !ok {
		return
	}
	g, err := a.st.RevokeArtifactGrant(r.Context(), art.ID, r.PathValue("grant"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "this artifact has no such grant; list_artifact_access lists them")
			return
		}
		a.fail(w, r, err)
		return
	}
	roomID := ""
	if g.Room != nil {
		roomID = g.Room.ID
	}
	a.auditArtifact(r, art, "artifact.unshare", roomID, g.Describe())
	writeJSON(w, http.StatusOK, map[string]any{"revoked": g})
}

// patchArtifact changes an artifact's settings:
//   - editors_can_share, which only its owner (the person, not their
//     agents) changes;
//   - public (0092): anyone with the link can open its page, signed in or
//     not. Whoever can share it changes it: the owner, their keys and
//     hosted agents with artifacts:share, and editors when the owner lets
//     editors share. A hosted agent reaches only its owner's artifacts.
func (a *API) patchArtifact(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		EditorsCanShare *bool `json:"editors_can_share"`
		Public          *bool `json:"public"`
	}
	if !decode(w, r, &in) {
		return
	}
	art, acc, ok := a.artifact(w, r)
	if !ok {
		return
	}
	if in.EditorsCanShare != nil {
		if !acc.Owner {
			if p.IsAgent() {
				notFound(w)
				return
			}
			writeErr(w, http.StatusForbidden, "forbidden", "only this artifact's owner can change its settings")
			return
		}
		if p.IsAgent() {
			writeErr(w, http.StatusForbidden, "forbidden", "editors_can_share is for the artifact's owner to change, not their agents")
			return
		}
	}
	if in.Public != nil && !acc.Share {
		if p.IsAgent() {
			notFound(w)
			return
		}
		msg := "only this artifact's owner can make it public or private"
		if acc.Edit {
			msg += "; its owner has not let editors share"
		}
		writeErr(w, http.StatusForbidden, "forbidden", msg)
		return
	}
	if in.EditorsCanShare == nil && in.Public == nil {
		bad(w, "nothing to change: send editors_can_share or public")
		return
	}
	if in.Public != nil && *in.Public != art.Public {
		if err := a.st.SetArtifactPublic(r.Context(), art.ID, *in.Public); err != nil {
			a.fail(w, r, err)
			return
		}
		what := "private: only people with access"
		if *in.Public {
			what = "public: anyone with the link"
		}
		a.auditArtifact(r, art, "artifact.public", "", what)
		art.Public = *in.Public
	}
	if in.EditorsCanShare != nil && *in.EditorsCanShare != art.EditorsCanShare {
		if err := a.st.SetArtifactEditorsCanShare(r.Context(), art.ID, *in.EditorsCanShare); err != nil {
			a.fail(w, r, err)
			return
		}
		a.auditArtifact(r, art, "artifact.settings", "", fmt.Sprintf("editors_can_share %t", *in.EditorsCanShare))
		art.EditorsCanShare = *in.EditorsCanShare
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifact": art, "url": a.ArtifactURL(art.ID)})
}
