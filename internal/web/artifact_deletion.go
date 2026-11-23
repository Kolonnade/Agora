package web

// Deleting artifacts (0077). The owner deletes an artifact from the danger
// zone on its page: it is gone at once for everyone else, and its page
// then shows the owner that it is deleted and restorable until the date
// the deletion worker removes it, with a Restore button. The Artifacts
// page (/a) lists the owner's artifacts pending deletion. Both go through
// the API, which decides who may.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// pendingArtifactView is an artifact pending deletion, as its owner sees
// it on its page and on /a.
type pendingArtifactView struct {
	ID, Title, Description    string
	DeleteOn, DeleteISO, Left string
	DeletedBy                 string // handle; empty when unknown
}

func pendingArtifactRow(p store.PendingArtifact, v *viewer) pendingArtifactView {
	out := pendingArtifactView{ID: p.ID, Title: p.Title, Description: p.Description,
		DeleteOn:  p.DeleteAt.In(v.Loc).Format("Mon 2 Jan 2006, 15:04"),
		DeleteISO: p.DeleteAt.UTC().Format(time.RFC3339),
		Left:      timeLeft(p.DeleteAt.Sub(v.Now))}
	if p.DeletedBy != nil {
		out.DeletedBy = *p.DeletedBy
	}
	return out
}

// pendingArtifacts lists the viewer's artifacts pending deletion.
func (u *UI) pendingArtifacts(ctx context.Context, v *viewer) ([]pendingArtifactView, error) {
	list, err := u.st.PendingArtifactDeletions(ctx, v.person())
	if err != nil {
		return nil, err
	}
	out := make([]pendingArtifactView, 0, len(list))
	for _, p := range list {
		out = append(out, pendingArtifactRow(p, v))
	}
	return out, nil
}

// artifactDeleteAfter says, on an artifact's page, when it would be
// removed if deleted now.
func (u *UI) artifactDeleteAfter(v *viewer) string {
	d := u.cfg.API.Config().ArtifactDeleteAfter
	days := int64(d / (24 * time.Hour))
	return plural(days, "day", "days") + ", on " + v.Now.Add(d).In(v.Loc).Format("Mon 2 Jan 2006")
}

// pendingArtifactPage shows the owner their artifact pending deletion, with
// Restore. It reports false (and writes nothing) for anyone else, or an
// artifact that isn't pending: they get the plain not-found page.
func (u *UI) pendingArtifactPage(w http.ResponseWriter, r *http.Request, v *viewer) bool {
	ctx := r.Context()
	ref, err := u.st.ArtifactToDelete(ctx, artifactID(r))
	if err != nil || ref.Status != "pending_delete" || ref.OwnerID != v.person() {
		return false
	}
	list, err := u.st.PendingArtifactDeletions(ctx, ref.OwnerID)
	if err != nil {
		return false
	}
	for _, p := range list {
		if p.ID != ref.ID {
			continue
		}
		side, _, err := u.sidebar(ctx, v, "", "artifacts")
		if err != nil {
			u.serverError(w, r, err)
			return true
		}
		row := pendingArtifactRow(p, v)
		u.render(w, r, http.StatusOK, "artifact", &page{Title: p.Title + " (deleted) · Agora", Me: &v.M, Side: side, Heading: p.Title,
			Data: artifactData{Pending: &row}})
		return true
	}
	return false
}

// deleteArtifact is the danger zone's Delete button: through the API,
// which lets only the owner. The page then shows it pending, with Restore.
func (u *UI) deleteArtifact(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/artifacts/"+url.PathEscape(artifactID(r)), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/a/"+shortid.Of(artifactID(r)), http.StatusSeeOther)
}

// restoreArtifact is the Restore button on a pending artifact's page and
// on /a.
func (u *UI) restoreArtifact(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", "/api/v1/artifacts/"+url.PathEscape(artifactID(r))+"/restore", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, "/a/"+shortid.Of(artifactID(r)), http.StatusSeeOther)
}

// isNotFound reports a missing (or hidden) artifact.
func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }
