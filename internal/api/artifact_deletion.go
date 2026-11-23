package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// --- deleting artifacts (0077) ---
//
// Deleting an artifact schedules it, as deleting a room does: it is gone at
// once from lists, search, cards and its content links, and removed (every
// object of every version, the bucket, then the rows) ArtifactDeleteAfter
// later by the server's deletion worker. Until then its owner can restore
// it (POST …/restore), with its versions and grants as they were. Only the
// owner deletes and restores: the person, through their session or keys,
// or one of their hosted agents. Editors and viewers get 403; anyone else,
// and anyone but the owner once it is pending, 404.

// deletableArtifact finds the artifact a deletion endpoint acts on, active
// or pending, if the caller owns it.
func (a *API) deletableArtifact(w http.ResponseWriter, r *http.Request) (store.ArtifactRef, bool) {
	p := principal(r)
	if refuseRoomKey(w, p) {
		return store.ArtifactRef{}, false
	}
	ref, err := a.st.ArtifactToDelete(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			notFound(w)
		} else {
			a.fail(w, r, err)
		}
		return ref, false
	}
	if ref.OwnerID == p.Person() {
		return ref, true
	}
	if ref.Status == "active" {
		if art, err := a.st.GetArtifact(r.Context(), ref.ID); err == nil {
			if acc, err := a.ArtifactAccessFor(r.Context(), p, art); err == nil && acc.View {
				writeErr(w, http.StatusForbidden, "owner_only", "only the artifact's owner (or their agents) can delete or restore it")
				return ref, false
			}
		}
	}
	notFound(w)
	return ref, false
}

// auditArtifactRef logs action on ref for the caller, and for the owner
// too when the caller is one of the owner's agents.
func (a *API) auditArtifactRef(r *http.Request, p *authz.Principal, ref store.ArtifactRef, action, what string) {
	a.audit(r, action, "", ref.ID+" "+what)
	if p.MemberID != ref.OwnerID {
		a.st.Audit(r.Context(), ref.OwnerID, p.KeyID, p.KeyLabel, action, "", ref.ID+" "+what+" by @"+p.Handle)
	}
}

// deleteArtifact: DELETE /api/v1/artifacts/{id}.
func (a *API) deleteArtifact(w http.ResponseWriter, r *http.Request) {
	ref, ok := a.deletableArtifact(w, r)
	if !ok {
		return
	}
	if ref.Status != "active" {
		writeErr(w, http.StatusConflict, "pending_deletion", "this artifact is already pending deletion on "+ref.DeleteAt.UTC().Format(time.DateOnly)+
			"; its owner can restore it (POST /api/v1/artifacts/"+ref.ID+"/restore)")
		return
	}
	p := principal(r)
	out, err := a.st.ScheduleArtifactDeletion(r.Context(), ref.ID, p.MemberID, a.now().Add(a.cfg.ArtifactDeleteAfter))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	on := out.DeleteAt.UTC().Format(time.DateOnly)
	a.auditArtifactRef(r, p, out, "artifact.delete_scheduled", "("+out.Title+", deleted on "+on+")")
	if a.cfg.OnArtifactDeleted != nil {
		a.cfg.OnArtifactDeleted()
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"artifact": out, "status": out.Status, "delete_at": out.DeleteAt,
		"note": "gone from lists, search and its links now; its owner can restore it until then (POST /api/v1/artifacts/" + out.ID + "/restore)"})
}

// restoreArtifact: POST /api/v1/artifacts/{id}/restore cancels a pending
// deletion.
func (a *API) restoreArtifact(w http.ResponseWriter, r *http.Request) {
	ref, ok := a.deletableArtifact(w, r)
	if !ok {
		return
	}
	err := a.st.RestoreArtifact(r.Context(), ref.ID)
	switch {
	case errors.Is(err, store.ErrArtifactNotPending):
		writeErr(w, http.StatusConflict, "not_pending", "this artifact is not pending deletion")
		return
	case errors.Is(err, store.ErrNotFound):
		notFound(w)
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	p := principal(r)
	a.auditArtifactRef(r, p, ref, "artifact.delete_cancelled", "("+ref.Title+")")
	art, err := a.st.GetArtifact(r.Context(), ref.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifact": art, "url": a.ArtifactURL(art.ID)})
}

// pendingArtifactDeletions: GET /api/v1/me/artifacts/pending-deletion lists
// the caller's (its person's) artifacts that are pending deletion.
func (a *API) pendingArtifactDeletions(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if refuseRoomKey(w, p) {
		return
	}
	list, err := a.st.PendingArtifactDeletions(r.Context(), p.Person())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, pa := range list {
		out = append(out, map[string]any{"artifact": pa, "url": a.ArtifactURL(pa.ID)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifacts": out})
}
