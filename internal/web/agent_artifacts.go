package web

// "Enable artifacts for all my agents" on the Agents page (0090): agents
// made before artifacts (0075) lack their scopes, and their owner decides
// whether to give them.

import (
	"net/http"
	"slices"
	"strconv"
)

// lacksArtifacts reports whether one of the viewer's agents could be given
// artifact scopes by the Agents page's button: active, not deleted, and
// missing artifacts:read or artifacts:write.
func lacksArtifacts(a apiAgent, row agentRow) bool {
	return row.Mine && !row.Disabled && a.DeletedAt == nil &&
		(!slices.Contains(a.Scopes, "artifacts:read") || !slices.Contains(a.Scopes, "artifacts:write"))
}

func (u *UI) enableAgentArtifacts(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "POST", "/api/v1/agents/enable-artifacts", nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	var out struct {
		Enabled []string `json:"enabled"`
	}
	_ = res.Decode(&out)
	http.Redirect(w, r, "/agents?done=artifacts&n="+strconv.Itoa(len(out.Enabled)), http.StatusSeeOther)
}

// artifactsNotice is the notice after the button.
func artifactsNotice(r *http.Request) *notice {
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	switch n {
	case 0:
		return &notice{Kind: "success", Title: "Your agents already had artifacts.", Text: "Nothing changed."}
	case 1:
		return &notice{Kind: "success", Title: "Artifacts enabled for 1 agent.", Text: "It can publish web pages (artifacts:read and artifacts:write) from its next run."}
	}
	return &notice{Kind: "success", Title: "Artifacts enabled for " + strconv.Itoa(n) + " agents.", Text: "They can publish web pages (artifacts:read and artifacts:write) from their next runs."}
}
