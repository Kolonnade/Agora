package web

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

// Agent settings form persists share_steps (0101), default false, and room
// templates expose the system status containers.
func TestAgentFormShareStepsAndRoomStatusContainers(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// Create an agent without checking share_steps -> defaults to false.
	form := url.Values{
		"name":           {"Watch Bot"},
		"handle":         {"watchbot"},
		"runtime":        {"claude"},
		"access":         {"workspace"},
		"mention_policy": {"owner"},
		"scopes":         {"rooms:read", "messages:write"},
	}
	res := e.post("/agents", e.alex, form)
	if res.Code != 303 {
		t.Fatalf("create status = %d", res.Code)
	}
	a, err := e.st.AgentByRef(ctx, "watchbot")
	if err != nil {
		t.Fatal(err)
	}
	if a.ShareSteps {
		t.Fatalf("expected share_steps default false, got true")
	}

	// Edit page shows the unchecked share_steps option.
	body := expect(t, e.get("/agents/watchbot", e.alex), 200, `name="share_steps"`, "Share live steps with room members")
	if strings.Contains(body, `name="share_steps" value="1" checked`) {
		t.Fatalf("share_steps checkbox should not be checked by default")
	}

	// Turn share_steps on via the form.
	form.Set("share_steps", "1")
	res = e.post("/agents/watchbot", e.alex, form)
	if res.Code != 303 {
		t.Fatalf("update status = %d", res.Code)
	}
	a, err = e.st.AgentByRef(ctx, "watchbot")
	if err != nil {
		t.Fatal(err)
	}
	if !a.ShareSteps {
		t.Fatalf("expected share_steps true after save")
	}
	expect(t, e.get("/agents/watchbot", e.alex), 200, `name="share_steps" value="1" checked`)

	// Turn share_steps back off.
	form.Del("share_steps")
	res = e.post("/agents/watchbot", e.alex, form)
	if res.Code != 303 {
		t.Fatalf("update off status = %d", res.Code)
	}
	a, err = e.st.AgentByRef(ctx, "watchbot")
	if err != nil {
		t.Fatal(err)
	}
	if a.ShareSteps {
		t.Fatalf("expected share_steps false after clearing")
	}

	// Room page renders the system status container (keeping data-agent-work).
	res = e.post("/rooms", e.alex, url.Values{"name": {"Watch Room"}})
	if res.Code != 303 {
		t.Fatalf("create room status = %d", res.Code)
	}
	expect(t, e.get(res.Header().Get("Location"), e.alex), 200, "data-agent-work", "data-status-list", `aria-label="System status"`)
}
