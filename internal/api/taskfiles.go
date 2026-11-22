package api

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/Kolonnade/Agora/internal/store"
)

// runnerTaskState tells a runner where the tasks stand whose files folders
// it keeps (0053): POST /api/v1/runner/tasks/state {tasks: [{id, agent}]}.
// A task is answered only when the agent is one of the key owner's agents
// and is on the task's team; one left out is gone (or no longer the
// agent's), and the runner removes its folder.
func (a *API) runnerTaskState(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Tasks []struct {
			ID    string `json:"id"`
			Agent string `json:"agent"`
		} `json:"tasks"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Tasks) > 200 {
		bad(w, "at most 200 tasks")
		return
	}
	type state struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		RoomID string `json:"room_id"`
		TeamID string `json:"team_id"`
	}
	ctx := r.Context()
	own := map[string]bool{}
	out := []state{}
	for _, t := range in.Tasks {
		if !idRE.MatchString(t.ID) || !idRE.MatchString(t.Agent) {
			continue
		}
		mine, seen := own[t.Agent]
		if !seen {
			ag, err := a.st.AgentByRef(ctx, t.Agent)
			mine = err == nil && ag.Owner.ID == p.MemberID
			own[t.Agent] = mine
		}
		if !mine {
			continue
		}
		task, err := a.st.Task(ctx, t.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			a.fail(w, r, err)
			return
		}
		on, err := a.st.IsTeamMember(ctx, task.TeamID, t.Agent)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return
		}
		if !on {
			continue
		}
		out = append(out, state{ID: task.ID, Status: task.Status, RoomID: task.RoomID, TeamID: task.TeamID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out})
}

// idRE is a UUID, as tasks and members have.
var idRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
