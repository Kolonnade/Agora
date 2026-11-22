package web

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// TestWelcome: a new person chooses their name and handle once, with the
// plain form (no script), then goes on to the page they asked for.
func TestWelcome(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "Studio")
	// Existing members never see it.
	if w := e.get("/welcome", e.alex); w.Code != 302 || w.Header().Get("Location") != "/" {
		t.Fatalf("onboarded member on /welcome: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := e.get("/r/"+slug, e.alex); w.Code != 200 {
		t.Fatalf("onboarded member: %d", w.Code)
	}

	nia, err := e.st.UpsertMember(ctx, "sub-nia", "nia.k@example.org", "Nia From Provider", "")
	if err != nil {
		t.Fatal(err)
	}
	e.addMember(slug, e.alex, nia)
	// Every page leads to Welcome first, remembering where they were going.
	for path, want := range map[string]string{"/r/" + slug: "/welcome?return_to=%2Fr%2F" + slug, "/settings/profile": "/welcome?return_to=%2Fsettings%2Fprofile", "/": "/welcome"} {
		if w := e.get(path, nia); w.Code != 302 || w.Header().Get("Location") != want {
			t.Fatalf("%s: %d %q, want %q", path, w.Code, w.Header().Get("Location"), want)
		}
	}
	expect(t, e.post("/r/"+slug+"/messages", nia, url.Values{"body": {"hi"}}), 302)
	body := expect(t, e.get("/welcome?return_to=/r/"+slug, nia), 200, "Welcome to Agora", `value="Nia From Provider"`, `value="nia-k"`,
		`name="return_to" value="/r/`+slug+`"`, `data-handle-check`, `<label class="label" for="welcome-name">`, `<label class="label" for="welcome-handle">`)
	bad := regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=|\sstyle=|javascript:`)
	if m := bad.FindString(body); m != "" {
		t.Errorf("welcome contains %q", m)
	}
	// Nia's theme applies on Welcome too (0031).
	if _, err := e.st.SetPrefs(ctx, nia.ID, store.Prefs{SendKey: "mod", SendKeyTouch: "button", Theme: "amber", Appearance: "dark", AgentsView: "list"}); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/welcome", nia), 200, `data-theme="amber" data-appearance="dark"`)

	// The live check is open to her before she finishes.
	w := e.get("/settings/profile/handle-check?handle=Alex", nia)
	var c store.HandleCheck
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil || c.Available || c.Code != "handle_taken" {
		t.Fatalf("handle check: %d %s", w.Code, w.Body)
	}

	// Refusals keep what she typed and say why.
	expect(t, e.post("/welcome", nia, url.Values{"name": {"Nia"}, "handle": {"admin"}, "return_to": {"/r/" + slug}}), 422, "is reserved", `value="admin"`, `aria-invalid="true"`)
	expect(t, e.post("/welcome", nia, url.Values{"name": {"Nia"}, "handle": {"Alex"}, "return_to": {"/r/" + slug}}), 422, "@alex is taken")
	expect(t, e.post("/welcome", nia, url.Values{"name": {"  "}, "handle": {"nia"}, "return_to": {"/r/" + slug}}), 422, "A name is required")
	// A foreign return_to is ignored.
	w = e.post("/welcome", nia, url.Values{"name": {"Nia Kowalski"}, "handle": {"Nia"}, "return_to": {"//evil.example/"}})
	if w.Code != 303 || w.Header().Get("Location") != "/" {
		t.Fatalf("welcome submit: %d %q", w.Code, w.Header().Get("Location"))
	}
	m, _ := e.st.MemberByID(ctx, nia.ID)
	if !m.Onboarded || m.Name != "Nia Kowalski" || m.Handle != "nia" {
		t.Fatalf("after welcome %+v", m)
	}
	expect(t, e.get("/r/"+slug, nia), 200)
	if w := e.get("/welcome?return_to=/r/"+slug, nia); w.Code != 302 || w.Header().Get("Location") != "/r/"+slug {
		t.Fatalf("welcome again: %d %q", w.Code, w.Header().Get("Location"))
	}
	// Signing in again keeps her name.
	if m, _ = e.st.UpsertMember(ctx, "sub-nia", "nia.k@example.org", "Nia From Provider", ""); m.Name != "Nia Kowalski" {
		t.Fatalf("name after sign-in %q", m.Name)
	}
}

// TestProfileNameAndHandle: the profile's form, without script, and the
// admin's rename.
func TestProfileNameAndHandle(t *testing.T) {
	e := newEnv(t)
	body := expect(t, e.get("/settings/profile", e.alex), 200, `action="/settings/profile/details"`, `value="Alex Rivera"`, `value="alex"`, "once a day")
	if strings.Contains(body, "Still reserved for you") {
		t.Fatal("reserved handles shown before any change")
	}
	w := e.post("/settings/profile/details", e.alex, url.Values{"name": {"Alex R."}, "handle": {"alexr"}})
	if w.Code != 303 || !strings.HasPrefix(w.Header().Get("Location"), "/settings/profile?done=details") {
		t.Fatalf("save: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/settings/profile?done=details", e.alex), 200, "Name and handle saved.", `value="Alex R."`, `value="alexr"`,
		"Still reserved for you", `<span class="mono">@alex</span> until`)
	// Taken, then too soon.
	expect(t, e.post("/settings/profile/details", e.alex, url.Values{"name": {"Alex R."}, "handle": {"mina"}}), 422, "@mina is taken", `value="mina"`, `role="alert"`)
	expect(t, e.post("/settings/profile/details", e.alex, url.Values{"name": {"Alex R."}, "handle": {"alex-two"}}), 422, "once a day")
	// The name alone still saves.
	if w := e.post("/settings/profile/details", e.alex, url.Values{"name": {"Alex Rivera"}, "handle": {"alexr"}}); w.Code != 303 {
		t.Fatalf("name only: %d %s", w.Code, clip(w.Body.String()))
	}
	// Mina can't take Alex's old handle.
	expect(t, e.post("/settings/profile/details", e.mina, url.Values{"name": {"Mina Okafor"}, "handle": {"alex"}}), 422, "@alex is taken")

	// The admin (Alex, the first member) renames Jonas; Mina can't.
	expect(t, e.get("/admin/members", e.alex), 200, `action="/admin/members/`+e.jonas.ID+`/handle"`, "Rename handle")
	expect(t, e.post("/admin/members/"+e.jonas.ID+"/handle", e.mina, url.Values{"handle": {"jw"}}), 404)
	if w := e.post("/admin/members/"+e.jonas.ID+"/handle", e.alex, url.Values{"handle": {"jw"}}); w.Code != 303 {
		t.Fatalf("admin rename: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/admin/members?done=renamed", e.alex), 200, "Handle renamed.", "@jw")
	if m, _ := e.st.MemberByID(context.Background(), e.jonas.ID); m.Handle != "jw" {
		t.Fatalf("jonas %+v", m)
	}
	expect(t, e.get("/settings/activity", e.jonas), 200, "member.handle_changed")
}
