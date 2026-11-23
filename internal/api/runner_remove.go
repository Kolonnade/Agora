package api

import (
	"net/http"

	"github.com/Kolonnade/Agora/internal/store"
)

// Disconnecting and removing a runner (0088): the runner itself with its own
// key (kolo runner disconnect), or its owner from another computer or the
// web (kolo runner remove, Remove on Run your agents). See
// store.RemoveRunner and store.RemoveRunnerByOwner.

// runnerSelf says what disconnecting the calling runner would do.
func (a *API) runnerSelf(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	out, err := a.st.RemoveRunner(r.Context(), p.MemberID, p.KeyID, true)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// removeRunnerSelf disconnects the calling runner: only the caller's own
// key, never another.
func (a *API) removeRunnerSelf(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	out, err := a.st.RemoveRunner(r.Context(), p.MemberID, p.KeyID, false)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.auditRemoval(r, out, "runner.disconnect")
	writeJSON(w, http.StatusOK, out)
}

// removeRunner removes one of the caller's runners by its key id.
func (a *API) removeRunner(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if p.IsAgent() {
		writeErr(w, http.StatusForbidden, "people_only", "only a runner's owner can remove it, not a hosted agent")
		return
	}
	out, err := a.st.RemoveRunnerByOwner(r.Context(), p.MemberID, r.PathValue("id"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	action := "runner.remove"
	if out.Pending {
		action = "runner.remove_requested"
	}
	a.auditRemoval(r, out, action)
	writeJSON(w, http.StatusOK, out)
}

func (a *API) auditRemoval(r *http.Request, out store.RemovedRunner, action string) {
	if !out.Changed {
		return
	}
	p := principal(r)
	target := out.KeyID
	if out.Name != "" {
		target += " " + out.Name
	}
	a.st.Audit(r.Context(), p.MemberID, p.KeyID, p.KeyLabel, action, "", target)
}
