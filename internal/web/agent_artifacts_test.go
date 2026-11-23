package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// "Enable artifacts for all my agents" (0090): the Agents page offers it
// while some of the viewer's active agents lack artifact scopes, asks to
// confirm, and gives them both scopes.
func TestEnableArtifactsForAllAgents(t *testing.T) {
	e := newEnv(t)
	old := []string{"rooms:read", "messages:write"}
	for _, h := range []string{"dade", "kate"} {
		if code := e.apiJSON("POST", "/api/v1/agents", e.alex, map[string]any{"handle": h, "runtime": "claude", "scopes": old}, nil); code != http.StatusCreated {
			t.Fatalf("create %s: %d", h, code)
		}
	}
	e.apiJSON("POST", "/api/v1/agents", e.alex, map[string]any{"handle": "fresh", "runtime": "claude"}, nil)

	body := expect(t, e.get("/agents", e.alex), 200, "data-enable-artifacts", "2 of your agents can't", "Enable artifacts for all my agents",
		`action="/agents/enable-artifacts"`, "Give those 2 agents artifacts:read and artifacts:write")
	if !strings.Contains(body, `<details class="confirm">`) {
		t.Fatalf("no confirmation: %s", clip(body))
	}

	w := e.post("/agents/enable-artifacts", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents?done=artifacts&n=2" {
		t.Fatalf("enable: %d %s", w.Code, w.Header().Get("Location"))
	}
	page := expect(t, e.get("/agents?done=artifacts&n=2", e.alex), 200, "Artifacts enabled for 2 agents.")
	if strings.Contains(page, "data-enable-artifacts") {
		t.Fatal("the offer stays after enabling")
	}
	var got struct {
		Agent struct {
			Scopes []string `json:"scopes"`
		} `json:"agent"`
	}
	e.apiJSON("GET", "/api/v1/agents/dade", e.alex, nil, &got)
	if !slices.Contains(got.Agent.Scopes, "artifacts:read") || !slices.Contains(got.Agent.Scopes, "artifacts:write") {
		t.Fatalf("dade %v", got.Agent.Scopes)
	}
}
