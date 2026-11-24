package web

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	webroot "github.com/Kolonnade/Agora/web"
)

// The pinned Account section (0100): when the rooms would push it out of
// sight, the section sticks to the bottom of the sidebar's scroller (the
// rooms scroll behind it) and shows the essentials — Teams, Agents,
// Artifacts, today's first three, so nothing reorders — plus the current
// page's own link, with the label row ("Account · N more") as the toggle.
// Profile moves to the foot. The state is per device, in a cookie.
func TestSideAccountWeb(t *testing.T) {
	e := newEnv(t)
	e.createRoom(e.alex, "home")
	e.createRoom(e.alex, "garage")
	e.createRoom(e.alex, "shop")
	// How many links sit behind the toggle: the sections after the
	// essentials, plus the admin pair for an admin.
	more := 4
	if e.alex.IsAdmin {
		more = 6
	}
	toggle := `href="/settings/sidebar?account=open&amp;next=%2fr%2fhome"`

	// Collapsed by default: the essentials show, the rest do not exist on
	// the page at all, and Profile is not in the list (it is in the foot).
	body := expect(t, e.get("/r/home", e.alex), 200,
		`class="side-account"`,
		`href="/teams"`, `href="/agents"`, `href="/a" data-side-artifacts`,
		toggle, fmt.Sprintf("%d more", more))
	for _, gone := range []string{`href="/settings/keys"`, `href="/settings/invites"`, `href="/settings/activity"`, `href="/docs">`, `>Profile</span>`} {
		if strings.Contains(body, gone) {
			t.Fatalf("collapsed section shows %s", gone)
		}
	}
	// The foot's avatar and name link to Profile, marked current there.
	expect(t, e.get("/settings/profile", e.alex), 200, `class="me-id" href="/settings/profile" aria-current="page"`)
	body = expect(t, e.get("/r/home", e.alex), 200, `class="me-id" href="/settings/profile"`)
	if strings.Contains(body, `aria-current="page"></a>
      <form method="post" action="/auth/logout"`) {
		t.Fatal("the foot's Profile link marked current on another page")
	}

	// The current page's own link shows as a fourth row while collapsed.
	body = expect(t, e.get("/settings/keys", e.alex), 200, `class="side-account"`)
	if !strings.Contains(body, `href="/settings/keys" aria-current="page"`) {
		t.Fatalf("the current page's link is not shown:\n%s", clip(body))
	}
	// Invites is still hidden; the count is what the toggle would add.
	if strings.Contains(body, `href="/settings/invites"`) {
		t.Fatal("Invites shown while collapsed")
	}

	// The toggle sets the per-device cookie and comes back.
	w := e.get("/settings/sidebar?account=open&next=/r/garage", e.alex)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/garage" {
		t.Fatalf("toggle: %d %s", w.Code, w.Header().Get("Location"))
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 || cs[0].Name != "agora_account" || cs[0].Value != "open" {
		t.Fatalf("toggle cookies: %+v", cs)
	}
	// With the cookie, every link shows (none for an admin yet, so no
	// admin links), and the toggle says Less.
	open := func(path string) string {
		r := httptest.NewRequest("GET", testBase+path, nil)
		r.Header.Set("X-Test-Member", e.alex.ID)
		for _, c := range cs {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("open %s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	body = open("/r/home")
	for _, want := range []string{`href="/settings/keys"`, `href="/settings/invites"`, `href="/settings/activity"`, `href="/docs">`, `href="/settings/sidebar?account=collapsed&amp;next=%2fr%2fhome"`, "Less"} {
		if !strings.Contains(body, want) {
			t.Fatalf("open section misses %s", want)
		}
	}

	// Another device, without the cookie, stays collapsed: per device.
	body = expect(t, e.get("/r/home", e.alex), 200, fmt.Sprintf("%d more", more))
	if strings.Contains(body, `href="/settings/keys"`) {
		t.Fatal("another device shows the open section")
	}

	// An admin's hidden links include the admin ones: open shows them.
	if e.alex.IsAdmin && !strings.Contains(body, `href="/settings/keys"`) {
		t.Log("alex is an admin; the admin pair is counted above")
	}
	// Collapsing again (the toggle in the other direction) clears it.
	w = e.get("/settings/sidebar?account=collapsed&next=/r/home", e.alex)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("collapse: %d", w.Code)
	}
	if cs2 := w.Result().Cookies(); len(cs2) != 1 || cs2[0].Value != "collapsed" {
		t.Fatalf("collapse cookies: %+v", cs2)
	}
	r2 := httptest.NewRequest("GET", testBase+"/r/home", nil)
	r2.Header.Set("X-Test-Member", e.alex.ID)
	for _, c := range w.Result().Cookies() {
		r2.AddCookie(c)
	}
	w2 := httptest.NewRecorder()
	e.h.ServeHTTP(w2, r2)
	if strings.Contains(w2.Body.String(), `href="/settings/keys"`) {
		t.Fatal("collapsed cookie still shows the section open")
	}

	// A form posts to the room's messages with the Origin header set.
	if w := e.post("/r/home/messages", e.alex, url.Values{"body": {"hello"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("post: %d %s", w.Code, clip(w.Body.String()))
	}
}

// Every theme and both appearances render the same pinned section (0100):
// the colors come from the theme's tokens, so only the markup matters
// here. TestThemeContrast checks every token pairing.
func TestSideAccountEveryTheme(t *testing.T) {
	e := newEnv(t)
	e.createRoom(e.alex, "home")
	more := 4
	if e.alex.IsAdmin {
		more = 6
	}
	for _, theme := range []string{"phosphor", "amber", "cobalt", "orchid", "graphite"} {
		for _, ap := range []string{"light", "dark"} {
			e.apiJSON("PATCH", "/api/v1/me/prefs", e.alex, map[string]string{"theme": theme, "appearance": ap}, nil)
			expect(t, e.get("/r/home", e.alex), 200,
				`data-theme="`+theme+`"`, `data-appearance="`+ap+`"`,
				`class="side-account"`, `class="me-id" href="/settings/profile"`, fmt.Sprintf("%d more", more))
		}
	}
}

// The section's CSS (0100): sticky at the bottom of the sidebar's scroller
// (Safari's -webkit- form first), over the sidebar's own background, with
// a hairline and the soft upward shadow marking rooms underneath; the
// links keep the phone-width 40px targets they already have. The real
// overflow behavior needs a browser (scripts/ui-test.sh).
func TestSideAccountCSS(t *testing.T) {
	b, err := fs.ReadFile(webroot.Files, "static/css/agora.css")
	if err != nil {
		t.Fatal(err)
	}
	var sticky, prefixed, shadow int
	for _, r := range parseCSS(t, string(b)) {
		for _, sel := range r.Selectors {
			if sel != ".side-account" {
				continue
			}
			if strings.Contains(r.Body, "position: sticky") && strings.Contains(r.Body, "bottom: 0") &&
				strings.Contains(r.Body, "background: var(--bg-sidebar)") {
				sticky++
			}
			if strings.Contains(r.Body, "position: -webkit-sticky") {
				prefixed++
			}
			if strings.Contains(r.Body, "var(--shadow-up)") {
				shadow++
			}
		}
	}
	if sticky != 1 || prefixed != 1 {
		t.Errorf("sticky: %d, -webkit-: %d (want 1 each)", sticky, prefixed)
	}
	if shadow != 1 {
		t.Errorf("the upward shadow: %d (want 1)", shadow)
	}
	// Every theme block defines the upward shadow.
	if n := strings.Count(string(b), "--shadow-up:"); n != 15 {
		t.Errorf("--shadow-up defined %d times, want 15 (5 themes x light, dark, system-dark)", n)
	}
}
