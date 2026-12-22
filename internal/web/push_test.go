package web

// Web Push in the web app (issue 0028): the service worker and manifest at
// the root, the Push notifications card on the profile page, and the CSP.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	webroot "github.com/Kolonnade/Agora/web"
)

func TestServiceWorkerAndManifest(t *testing.T) {
	e := newEnv(t)
	// Both are public: browsers fetch the manifest without cookies.
	w := e.get("/sw.js", store.Member{})
	body := expect(t, w, 200, "addEventListener('push'", "showNotification", "notificationclick", "'clear'", "getNotifications",
		`"title":"Agora","icon":"/static/app-icon-192.png","badgeIcon":"/static/app-icon-192.png","tag":"agora","home":"/","appBadge":true`)
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("sw.js Content-Type %q", ct)
	}
	if w.Header().Get("Cache-Control") != "no-cache" || w.Header().Get("Service-Worker-Allowed") != "/" {
		t.Errorf("sw.js headers %v", w.Header())
	}
	if regexp.MustCompile(`=>|\blet |\bconst |\beval\(|importScripts`).MatchString(body) {
		t.Error("sw.js should stay plain ES5 and load nothing else")
	}

	// The page's script half, from the same package.
	w = e.get("/kampanile/subscribe.js", store.Member{})
	expect(t, w, 200, "export async function subscribe(")
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") || w.Header().Get("Cache-Control") != "no-cache" || w.Header().Get("ETag") == "" {
		t.Errorf("subscribe.js headers %v", w.Header())
	}

	w = e.get("/manifest.webmanifest", store.Member{})
	expect(t, w, 200)
	if ct := w.Header().Get("Content-Type"); ct != "application/manifest+json" {
		t.Errorf("manifest Content-Type %q", ct)
	}
	var m struct {
		Name, StartURL, Display, Scope string
		Icons                          []struct{ Src, Sizes, Type, Purpose string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &struct {
		Name     *string `json:"name"`
		StartURL *string `json:"start_url"`
		Display  *string `json:"display"`
		Scope    *string `json:"scope"`
		Icons    *[]struct{ Src, Sizes, Type, Purpose string }
	}{&m.Name, &m.StartURL, &m.Display, &m.Scope, &m.Icons}); err != nil {
		t.Fatal(err)
	}
	if m.Name != "Agora" || m.StartURL != "/" || m.Display != "standalone" || m.Scope != "/" || len(m.Icons) < 2 {
		t.Fatalf("manifest %+v", m)
	}
	for _, ic := range m.Icons {
		path := strings.SplitN(ic.Src, "?", 2)[0]
		if w := e.get(path, store.Member{}); w.Code != 200 {
			t.Errorf("icon %s: %d", ic.Src, w.Code)
		}
	}

	// Every page links the manifest and the Home Screen icon, with no
	// inline code (the CSP's default-src 'self' covers both and the worker).
	page := expect(t, e.get("/", store.Member{}), 200, `<link rel="manifest" href="/manifest.webmanifest">`, `rel="apple-touch-icon"`)
	if strings.Contains(page, "serviceWorker") {
		t.Error("the page itself registers nothing: agora.js does, from the button")
	}
}

func TestPushProfileCard(t *testing.T) {
	// Off: the card says so, and the form keeps push_enabled out.
	e := newEnv(t)
	body := expect(t, e.get("/settings/profile", e.mina), 200, `id="p-push"`, "isn't set up on this server", `data-push=""`)
	if strings.Contains(body, `name="push_enabled"`) || strings.Contains(body, "data-push-subscribe") {
		t.Error("push controls shown without VAPID keys")
	}

	e = newEnvWith(t, envOpts{PushKey: "BTESTKEY"})
	ctx := context.Background()
	body = expect(t, e.get("/settings/profile", e.mina), 200, `data-push="1"`, `data-push-key="BTESTKEY"`, "data-push-subscribe", "Turn on notifications",
		"Add Agora to your Home Screen", `name="push_enabled" value="1" checked`, "No devices have notifications on yet.")
	if strings.Contains(body, "Browser push <span") {
		t.Error("push still marked coming soon")
	}
	if regexp.MustCompile(`(?i)<script>|\son[a-z]+=|\sstyle=`).MatchString(body) {
		t.Error("profile page has inline code")
	}

	// Turning push off in the form is saved; leaving the form without the
	// push field (no VAPID keys) doesn't touch it.
	w := e.post("/settings/profile/notifications", e.mina, url.Values{"notify_level": {"mentions_and_dms"}, "email_hour": {"18"}, "push_form": {"1"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", w.Code, clip(w.Body.String()))
	}
	if s, _ := e.st.NotifySettingsFor(ctx, e.mina.ID); s.PushEnabled {
		t.Fatal("push_enabled not turned off")
	}
	e.post("/settings/profile/notifications", e.mina, url.Values{"notify_level": {"mentions_and_dms"}, "email_hour": {"18"}, "push_form": {"1"}, "push_enabled": {"1"}})
	e.post("/settings/profile/notifications", e.mina, url.Values{"notify_level": {"mentions_and_dms"}, "email_hour": {"18"}})
	if s, _ := e.st.NotifySettingsFor(ctx, e.mina.ID); !s.PushEnabled {
		t.Fatal("a form without the push field changed push_enabled")
	}

	// Devices are listed by name, and each can be removed.
	sub, err := e.st.AddPushSubscription(ctx, e.mina.ID, store.PushSubscription{Endpoint: "https://fcm.googleapis.com/fcm/send/x1", P256dh: "k", Auth: "a",
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"})
	if err != nil {
		t.Fatal(err)
	}
	other, _ := e.st.AddPushSubscription(ctx, e.alex.ID, store.PushSubscription{Endpoint: "https://fcm.googleapis.com/fcm/send/x2", P256dh: "k", Auth: "a"})
	expect(t, e.get("/settings/profile", e.mina), 200, "Chrome on Mac", `data-push-endpoint="https://fcm.googleapis.com/fcm/send/x1"`,
		`action="/settings/profile/push/`+strconv.FormatInt(sub.ID, 10)+`/remove"`)
	expect(t, e.post("/settings/profile/push/"+strconv.FormatInt(other.ID, 10)+"/remove", e.mina, nil), 404)
	w = e.post("/settings/profile/push/"+strconv.FormatInt(sub.ID, 10)+"/remove", e.mina, nil)
	if w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "#p-push") {
		t.Fatalf("remove: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/settings/profile?done=push-removed", e.mina), 200, "Device removed.", "No devices have notifications on yet.")
}

// Permission is asked only from the button, never on load, and in the click
// itself: Safari refuses the prompt after anything asynchronous.
func TestPushPermissionOnlyFromClick(t *testing.T) {
	static := func(name string) string {
		b, err := webroot.Files.ReadFile("static/js/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	js, bridge := static("agora.js"), static("push.js")
	if strings.Contains(js+bridge, "requestPermission") || strings.Contains(bridge, "subscribe(") {
		t.Error("only Kampanile's subscribe() asks for permission")
	}
	i := strings.Index(js, "push.subscribe(")
	if i < 0 || strings.Count(js, "push.subscribe(") != 1 {
		t.Fatal("agora.js should call push.subscribe exactly once")
	}
	click := strings.LastIndex(js[:i], "on(onBtn, 'click', function () {")
	if click < 0 || strings.Count(js[click:i], "function") != 1 || strings.Contains(js[click:i], "});") {
		t.Error("push.subscribe must run directly in the Turn on button's click handler")
	}

	// In the module, requestPermission comes before the first await.
	mod := newEnv(t).get("/kampanile/subscribe.js", store.Member{}).Body.String()
	fn := mod[strings.Index(mod, "export async function subscribe("):]
	ask, await := strings.Index(fn, "Notification.requestPermission("), strings.Index(fn, "= await ")
	if ask < 0 || await < ask || strings.Count(mod, "requestPermission(") != 1 {
		t.Errorf("subscribe() asks at %d, first awaits at %d", ask, await)
	}
}
