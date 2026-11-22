package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A deleted agent (0081) leaves "Your agents" for a collapsed Deleted
// section, is left out of the API's list unless asked for, says so on its
// page, and can be restored. Disabling is not deleting: a disabled agent
// stays in the main list.
func TestDeletedAgentsAreListedApart(t *testing.T) {
	e := newEnv(t)
	for _, h := range []string{"elliot", "fizz"} {
		if w := e.post("/agents", e.alex, url.Values{"name": {strings.ToUpper(h[:1]) + h[1:]}, "handle": {h}, "runtime": {"claude"}}); w.Code != http.StatusSeeOther {
			t.Fatalf("create %s: %d %s", h, w.Code, clip(w.Body.String()))
		}
	}
	e.post("/agents/fizz/status", e.alex, url.Values{"status": {"disabled"}})
	if w := e.post("/agents/elliot/delete", e.alex, url.Values{}); w.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", w.Code)
	}

	body := expect(t, e.get("/agents?done=deleted", e.alex), 200, "Your agents · 1", "Deleted · 1", "listed under Deleted")
	mine, deleted, _ := strings.Cut(body, "data-agents-deleted")
	if !strings.Contains(mine, `href="/agents/fizz"`) || strings.Contains(mine, `href="/agents/elliot"`) || !strings.Contains(deleted, `href="/agents/elliot"`) {
		t.Fatalf("lists: %s", clip(body))
	}

	var list struct {
		Agents []struct {
			Handle    string  `json:"handle"`
			DeletedAt *string `json:"deleted_at"`
		} `json:"agents"`
	}
	e.apiJSON("GET", "/api/v1/agents", e.alex, nil, &list)
	if len(list.Agents) != 1 || list.Agents[0].Handle != "fizz" {
		t.Fatalf("API list: %+v", list.Agents)
	}
	e.apiJSON("GET", "/api/v1/agents?deleted=1", e.alex, nil, &list)
	if len(list.Agents) != 2 {
		t.Fatalf("API list with deleted: %+v", list.Agents)
	}

	page := expect(t, e.get("/agents/elliot", e.alex), 200, "This agent was deleted on", "Restore agent")
	if strings.Contains(page, "Delete agent</summary>") {
		t.Fatal("a deleted agent offers Delete again")
	}
	e.post("/agents/elliot/status", e.alex, url.Values{"status": {"active"}})
	expect(t, e.get("/agents", e.alex), 200, "Your agents · 2")
	if strings.Contains(e.get("/agents", e.alex).Body.String(), "data-agents-deleted") {
		t.Fatal("a restored agent is still under Deleted")
	}
}
