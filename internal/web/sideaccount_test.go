package web

import (
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"testing"

	webroot "github.com/Kolonnade/Agora/web"
)

// The pinned Account section (0100): the server renders the full list as
// before, marks the links a collapsed compact section hides
// (data-account-more: past the essentials Teams, Agents and Artifacts, and
// not the current page's own), and renders the label row's "N more"
// toggle hidden. Script applies the compact layout only when the sidebar
// overflows (scripts/ui/chromium.mjs checks that in a browser). Profile
// moves to the foot. The state is per device, in a cookie.
func TestSideAccountWeb(t *testing.T) {
	e := newEnv(t)
	e.createRoom(e.alex, "home")
	e.createRoom(e.alex, "garage")
	e.createRoom(e.alex, "shop")
	// How many links sit behind the toggle: the sections after the
	// essentials, plus the admin pair for an admin.
	more := 5
	if e.alex.IsAdmin {
		more = 7
	}

	// Every link is on the page, so a short sidebar looks as before; the
	// toggle is there, hidden, for script to show when the sidebar overflows.
	body := expect(t, e.get("/r/home", e.alex), 200,
		`class="side-account" data-side-account`,
		`<li><a class="side-link" href="/teams"`, `<li><a class="side-link" href="/agents"`, `<li><a class="side-link" href="/a" data-side-artifacts`,
		`<li data-account-more><a class="side-link" href="/settings/keys"`,
		`<li data-account-more><a class="side-link" href="/settings/invites"`,
		`<li data-account-more><a class="side-link" href="/floors"`,
		`<li data-account-more><a class="side-link" href="/settings/activity"`,
		`<li data-account-more><a class="side-link" href="/docs">`,
		`href="/settings/sidebar?account=open&amp;next=%2fr%2fhome" hidden data-account-toggle="open"`,
		fmt.Sprintf(`data-more="%d more"`, more))
	if strings.Contains(body, `>Profile</span>`) {
		t.Fatal("Profile is still in the list (it moved to the foot)")
	}
	if strings.Contains(body, "is-compact") {
		t.Fatal("the server renders the compact layout; only script applies it, on overflow")
	}
	// The foot's avatar and name link to Profile, marked current there.
	expect(t, e.get("/settings/profile", e.alex), 200, `class="me-id" href="/settings/profile" aria-current="page"`)
	body = expect(t, e.get("/r/home", e.alex), 200, `class="me-id" href="/settings/profile"`)
	if strings.Contains(body, `aria-current="page"></a>
      <form method="post" action="/auth/logout"`) {
		t.Fatal("the foot's Profile link marked current on another page")
	}

	// The current page's own link is never hidden: it stays the fourth row
	// while collapsed, and the toggle counts one fewer.
	expect(t, e.get("/settings/keys", e.alex), 200,
		`<li><a class="side-link" href="/settings/keys" aria-current="page"`,
		`<li data-account-more><a class="side-link" href="/settings/invites"`,
		fmt.Sprintf(`data-more="%d more"`, more-1))

	// The toggle's link sets the per-device cookie and comes back.
	w := e.get("/settings/sidebar?account=open&next=/r/garage", e.alex)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/garage" {
		t.Fatalf("toggle: %d %s", w.Code, w.Header().Get("Location"))
	}
	cs := w.Result().Cookies()
	if len(cs) != 1 || cs[0].Name != "agora_account" || cs[0].Value != "open" || cs[0].HttpOnly {
		t.Fatalf("toggle cookies (script reads it, so not HttpOnly): %+v", cs)
	}
	w = e.get("/settings/sidebar?account=collapsed&next=/r/home", e.alex)
	if cs2 := w.Result().Cookies(); w.Code != http.StatusSeeOther || len(cs2) != 1 || cs2[0].Value != "collapsed" {
		t.Fatalf("collapse: %d %+v", w.Code, cs2)
	}
	// Anything else leaves the cookie alone.
	w = e.get("/settings/sidebar?account=wide&next=/r/home", e.alex)
	if len(w.Result().Cookies()) != 0 || w.Code != http.StatusSeeOther {
		t.Fatalf("bad toggle: %d %+v", w.Code, w.Result().Cookies())
	}
}

// Every theme and both appearances render the same section (0100): the
// colors come from the theme's tokens, so only the markup matters here.
// TestThemeContrast checks every token pairing.
func TestSideAccountEveryTheme(t *testing.T) {
	e := newEnv(t)
	e.createRoom(e.alex, "home")
	more := 5
	if e.alex.IsAdmin {
		more = 7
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

// The section's CSS (0100): only the compact layout (is-compact, which
// script adds on overflow) is sticky at the bottom of the sidebar's
// scroller (Safari's -webkit- form first), over the sidebar's own
// background, with a hairline and the soft upward shadow marking rooms
// underneath. The plain section has none of that, so a short sidebar looks
// as before. The real overflow behavior needs a browser
// (scripts/ui/chromium.mjs).
func TestSideAccountCSS(t *testing.T) {
	b, err := fs.ReadFile(webroot.Files, "static/css/agora.css")
	if err != nil {
		t.Fatal(err)
	}
	var sticky, prefixed, shadow int
	for _, r := range parseCSS(t, string(b)) {
		for _, sel := range r.Selectors {
			if sel == ".side-account" {
				for _, bad := range []string{"sticky", "border", "shadow", "background"} {
					if strings.Contains(r.Body, bad) {
						t.Errorf(".side-account (not compact) sets %s: a short sidebar must look as before", bad)
					}
				}
			}
			if sel != ".side-account.is-compact" {
				continue
			}
			if strings.Contains(r.Body, "position: sticky") && strings.Contains(r.Body, "bottom: calc(-1 * var(--space-3))") &&
				strings.Contains(r.Body, "background: var(--bg-sidebar)") {
				sticky++
			}
			if strings.Contains(r.Body, "position: -webkit-sticky") {
				prefixed++
			}
			if strings.Contains(r.Body, "box-shadow: var(--shadow-up)") {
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
