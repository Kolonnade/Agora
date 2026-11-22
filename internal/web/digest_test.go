package web

// The evening email's web side (issue 0029): the settings card's email
// controls and the unsubscribe link, including a mail client's RFC 8058
// one-click POST.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/digest"
	"github.com/Kolonnade/Agora/internal/store"
)

func emailOn(t *testing.T, e *env, id string) bool {
	t.Helper()
	n, err := e.st.NotifySettingsFor(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return n.EmailEnabled
}

func TestEmailDigestSettingsWeb(t *testing.T) {
	e := newEnvWith(t, envOpts{EmailOn: true})
	body := expect(t, e.get("/settings/profile", e.mina), 200, `name="email_form" value="1"`, `name="email_enabled" value="1" checked`)
	if strings.Contains(body, "no email set up") || strings.Contains(body, "coming soon") {
		t.Fatal("email shown as unavailable while it is on")
	}
	// Unchecking the box turns it off; the other settings save as before.
	w := e.post("/settings/profile/notifications", e.mina, url.Values{"notify_level": {"mentions_and_dms"}, "email_hour": {"20"}, "email_form": {"1"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", w.Code, clip(w.Body.String()))
	}
	if emailOn(t, e, e.mina.ID) {
		t.Fatal("email still on after unchecking it")
	}
	expect(t, e.get("/settings/profile", e.mina), 200, `<option value="20" selected>20:00</option>`)
	e.post("/settings/profile/notifications", e.mina, url.Values{"notify_level": {"mentions_and_dms"}, "email_hour": {"20"}, "email_form": {"1"}, "email_enabled": {"1"}})
	if !emailOn(t, e, e.mina.ID) {
		t.Fatal("email not turned back on")
	}

	// Without SMTP the card says so, and saving leaves the stored value.
	off := newEnv(t)
	expect(t, off.get("/settings/profile", off.mina), 200, "This server has no email set up")
	off.post("/settings/profile/notifications", off.mina, url.Values{"notify_level": {"all"}, "email_hour": {"18"}})
	if !emailOn(t, off, off.mina.ID) {
		t.Fatal("saving without the email controls turned email off")
	}
}

func TestUnsubscribeLink(t *testing.T) {
	e := newEnvWith(t, envOpts{EmailOn: true})
	tok := digest.Token(testDigestKey, e.mina.ID)
	path := digest.UnsubscribePath(tok)

	// GET only shows the button (mail scanners open links), with no inline
	// code, no session needed.
	w := e.get(path, e.mina)
	body := expect(t, w, 200, "Turn off the evening email", `action="`+path+`"`)
	if w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers: %v", w.Header())
	}
	if m := regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=|\sstyle=|javascript:`).FindString(body); m != "" {
		t.Fatalf("unsubscribe page contains %q", m)
	}
	expect(t, e.get(path, e.mina), 200)
	if !emailOn(t, e, e.mina.ID) {
		t.Fatal("GET turned the email off")
	}

	// A tampered token does nothing.
	bad := tok[:len(tok)-3] + "AAA"
	if bad == tok {
		bad = tok[:len(tok)-3] + "BBB"
	}
	expect(t, e.get(digest.UnsubscribePath(bad), e.mina), 404, "This unsubscribe link does not work.")
	r := httptest.NewRequest(http.MethodPost, testBase+digest.UnsubscribePath(bad), strings.NewReader("List-Unsubscribe=One-Click"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	if rec.Code != http.StatusNotFound || !emailOn(t, e, e.mina.ID) {
		t.Fatalf("tampered one-click: %d, email on %v", rec.Code, emailOn(t, e, e.mina.ID))
	}
	// A token for mina names only mina.
	expect(t, e.get(digest.UnsubscribePath(digest.Token([]byte("another key"), e.mina.ID)), store.Member{}), 404)

	// RFC 8058 one-click: a POST from the mail provider, no cookies, no
	// Origin, body "List-Unsubscribe=One-Click".
	r = httptest.NewRequest(http.MethodPost, testBase+path, strings.NewReader("List-Unsubscribe=One-Click"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || emailOn(t, e, e.mina.ID) {
		t.Fatalf("one-click: %d %s, email on %v", rec.Code, rec.Body.String(), emailOn(t, e, e.mina.ID))
	}
	if emailOn(t, e, e.alex.ID) == false {
		t.Fatal("someone else's email changed")
	}

	// The page's button (signed out) turns it off too and says so.
	tok2 := digest.Token(testDigestKey, e.alex.ID)
	expect(t, e.req(http.MethodPost, digest.UnsubscribePath(tok2), store.Member{}, url.Values{}, ""), 200, "The evening email is off.", "/settings/profile#p-notify")
	if emailOn(t, e, e.alex.ID) {
		t.Fatal("button did not turn the email off")
	}
}
