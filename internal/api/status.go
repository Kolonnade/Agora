package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// roomStatus serves GET /api/v1/rooms/{room}/status (0101): the room's
// current and recently settled system status entries, tailored for the
// caller (steps stripped unless the caller owns the agent or share_steps
// is enabled; can_stop set for permitted stoppers).
func (a *API) roomStatus(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	p := principal(r)
	entries, err := a.st.ListRoomStatus(r.Context(), rm.ID, p.Person(), !p.IsAgent())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

const maxStepsBatch = 30

// runnerRunSteps serves POST /api/v1/runner/runs/{id}/steps (0101): the
// runner sends a batch of short, redacted steps from the CLI's stream (or
// an empty batch as a fast cancellation check). If the run was cancelled,
// the server answers {"ok": false, "stop": true} so the runner stops the
// CLI within seconds.
func (a *API) runnerRunSteps(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Steps []struct {
			Text string     `json:"text"`
			Tool string     `json:"tool"`
			At   *time.Time `json:"at"`
		} `json:"steps"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	if len(in.Steps) > maxStepsBatch {
		bad(w, "at most 30 steps per batch")
		return
	}
	steps := make([]store.StatusStep, 0, len(in.Steps))
	for _, s := range in.Steps {
		st := store.StatusStep{Text: s.Text, Tool: s.Tool}
		if s.At != nil {
			st.At = *s.At
		}
		steps = append(steps, st)
	}
	stop, err := a.st.AppendRunSteps(r.Context(), r.PathValue("id"), p.KeyID, steps)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w)
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if stop {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "stop": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stop": false})
}
