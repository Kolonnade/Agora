package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// TestAgentProfilesPage: the agent page lists its profiles with a radio
// button for the active one, adds, edits, switches and removes them, and
// shows errors in place (0037).
func TestAgentProfilesPage(t *testing.T) {
	e := newEnvWith(t, envOpts{AllowShared: true})
	ctx := context.Background()
	w := e.post("/agents", e.alex, url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "model": {"opus"}, "effort": {"high"},
		"shared": {"1"}, "scopes": {"rooms:read", "messages:write"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	agent := func() store.Agent {
		t.Helper()
		a, err := e.st.AgentByRef(ctx, "elliot")
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	body := expect(t, e.get("/agents/elliot", e.alex), 200, `id="profiles"`, "Profiles · 1", `name="profile" value="`+agent().Profiles[0].ID+`" checked`,
		`<span class="tag">active</span>`, `unavailable</span>`, "Add a profile", `id="profile-new-name" name="name" type="text" value="B"`,
		`<option value="opus" selected>`, "Runtime, model and effort belong to its", `action="/agents/elliot/profiles"`)
	if strings.Contains(body, `id="agent-runtime"`) {
		t.Error("an existing agent's settings form still has a runtime field")
	}
	if strings.Contains(body, "Use this profile") {
		t.Error("a switch button with one profile")
	}
	noInline(t, body)

	// Add B.
	expect(t, e.post("/agents/elliot/profiles", e.alex, url.Values{"name": {""}, "runtime": {"codex"}}), 422, "Enter a name for the profile.",
		`<details class="card-foot profile-edit" open>`, `id="profile-new-name-error"`)
	w = e.post("/agents/elliot/profiles", e.alex, url.Values{"name": {"B"}, "runtime": {"codex"}, "model": {"gpt-5.5"}, "effort": {"xhigh"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/elliot?done=profile-added#profiles" {
		t.Fatalf("add: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	expect(t, e.post("/agents/elliot/profiles", e.alex, url.Values{"name": {"b"}, "runtime": {"claude"}}), 422, "already has a profile named b")
	a := agent()
	pa, pb := a.Profiles[0], a.Profiles[1]
	body = expect(t, e.get("/agents/elliot?done=profile-added", e.alex), 200, "Profile added.", "Profiles · 2", "Use this profile",
		`<option value="gpt-5.5" selected data-custom>gpt-5.5 (custom)</option>`, `action="/agents/elliot/profiles/`+pb.ID+`/delete"`, "Remove profile B?")
	if strings.Contains(body, `/profiles/`+pa.ID+`/delete`) {
		t.Error("the active profile offers Remove")
	}
	noInline(t, body)

	// Switch to B.
	w = e.post("/agents/elliot/profile", e.alex, url.Values{"profile": {pb.ID}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/elliot?done=profile#profiles" {
		t.Fatalf("switch: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	if a = agent(); a.ActiveProfile != "B" || a.Runtime != "codex" || a.Model != "gpt-5.5" || a.Effort != "xhigh" {
		t.Fatalf("after switch %+v", a)
	}
	expect(t, e.get("/agents/elliot?done=profile", e.alex), 200, "Profile switched.", `name="profile" value="`+pb.ID+`" checked`,
		"profile <strong>B</strong> is active", `action="/agents/elliot/profiles/`+pa.ID+`/delete"`)
	expect(t, e.get("/agents", e.alex), 200, `profile <span class="mono">B</span> · <span class="mono">codex</span>`)
	expect(t, e.post("/agents/elliot/profile", e.alex, url.Values{}), 422, "Choose a profile.")

	// Edit A (not active) and B (active).
	w = e.post("/agents/elliot/profiles/"+pa.ID+"/edit", e.alex, url.Values{"name": {"Claude"}, "runtime": {"claude"}, "model": {"sonnet"}, "effort": {"low"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("edit A: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.post("/agents/elliot/profiles/"+pb.ID+"/edit", e.alex, url.Values{"name": {"B"}, "runtime": {"codex"}, "effort": {"bogus"}}), 422,
		"Effort for codex must be", `<details class="profile-edit" open>`, `id="`+profilePrefix(pb.ID)+`-effort-error"`)
	if a = agent(); a.Profiles[0].Name != "Claude" || a.Profiles[0].Model != "sonnet" || a.Runtime != "codex" || a.Effort != "xhigh" {
		t.Fatalf("after edits %+v", a)
	}

	// The active profile can't be removed; another can.
	expect(t, e.post("/agents/elliot/profiles/"+pb.ID+"/delete", e.alex, url.Values{}), 422, "is active; switch @elliot to another profile first")
	w = e.post("/agents/elliot/profiles/"+pa.ID+"/delete", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d %s", w.Code, clip(w.Body.String()))
	}
	if a = agent(); len(a.Profiles) != 1 {
		t.Fatalf("after delete %+v", a.Profiles)
	}

	// Someone else sees a shared agent's active profile but no Profiles card,
	// and cannot switch.
	body = expect(t, e.get("/agents/elliot", e.mina), 200, "Only its owner can change these.")
	if strings.Contains(body, `id="profiles"`) {
		t.Error("non-owner sees the Profiles card")
	}
	if w := e.post("/agents/elliot/profile", e.mina, url.Values{"profile": {pb.ID}}); w.Code < 400 {
		t.Fatalf("non-owner switched: %d", w.Code)
	}
}

var idAttr = regexp.MustCompile(`\sid="([^"]+)"`)

// noInline checks the page keeps the CSP (no inline scripts, handlers or
// styles) and that the profile forms' element ids are unique.
func noInline(t *testing.T, body string) {
	t.Helper()
	if m := regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=|\sstyle=|javascript:`).FindString(body); m != "" {
		t.Errorf("page contains %q", m)
	}
	seen := map[string]bool{}
	for _, m := range idAttr.FindAllStringSubmatch(body, -1) {
		if seen[m[1]] && strings.HasPrefix(m[1], "profile-") {
			t.Errorf("duplicate id %q", m[1])
		}
		seen[m[1]] = true
	}
}
