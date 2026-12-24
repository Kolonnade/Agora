package server

import (
	"context"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/config"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// embedded starts Agora with its own provider over the test database, with
// extra settings, and returns its base URL and server.
func embedded(t *testing.T, extra map[string]string) (string, *Server, *codeLog) {
	t.Helper()
	pool := tu.Pool(t)
	// The provider's accounts outlive the members the pool clears.
	if _, err := pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS portiko CASCADE`); err != nil {
		t.Fatal(err)
	}
	codes := &codeLog{codes: map[string]string{}}
	prev := slog.Default()
	slog.SetDefault(slog.New(codes))
	t.Cleanup(func() { slog.SetDefault(prev) })

	var h http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	base := strings.Replace(ts.URL, "127.0.0.1", "localhost", 1)
	env := map[string]string{
		"BASE_URL": base, "DATABASE_URL": pool.Config().ConnString(), "INSECURE": "1",
		"COOKIE_KEY": hexKey(t), "SESSION_KEY": hexKey(t), "STORAGE_DIR": t.TempDir(),
		"PORTIKO_EMBEDDED": "1", "PORTIKO_CRYPTO_KEY": testCryptoKey, "PORTIKO_REGISTRATION": "",
		"PORTIKO_TEST_MAIL_DOMAINS": "example.test", "PORTIKO_RATE_LIMIT_EXEMPT": "127.0.0.1,::1",
		"PORTIKO_NO_MAIL": "", "PORTIKO_ISSUER": "", "PORTIKO_CLIENT_ID": "", "PORTIKO_CLIENT_SECRET": "", "SYSTEM1_URL": "",
		"SIGNUP": "", "ADMIN_EMAILS": "", "MEMBERS_CAN_INVITE": "", "INVITES_PER_MEMBER": "",
	}
	for k, v := range extra {
		env[k] = v
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	srv, err := New(ctx, cfg, pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h = srv.Handler
	return base, srv, codes
}

// form posts a form from this site's origin, following redirects.
func (b *browser) form(path string, v url.Values) (*http.Response, string) {
	b.t.Helper()
	req, _ := http.NewRequest("POST", b.base+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.base)
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, string(out)
}

// startRegistration asks the provider to mail a code for a new account,
// in the sign-in that rid names, and returns the status and body.
func (b *browser) startRegistration(rid, email string) (int, string) {
	b.t.Helper()
	resp, out := b.do("POST", "/id/accounts/v1/register/start?authRequestID="+url.QueryEscape(rid), map[string]string{"email": email})
	return resp.StatusCode, string(out)
}

// finishRegistration completes a registration started with startRegistration:
// the emailed code, a password, and the way back to Agora.
func (b *browser) finishRegistration(codes *codeLog, rid, email string) {
	b.t.Helper()
	q := "?authRequestID=" + url.QueryEscape(rid)
	v := b.json("POST", "/id/accounts/v1/register/verify"+q, map[string]string{"email": email, "code": codes.code(b.t, email)}, http.StatusOK)
	tok, _ := v["password_token"].(string)
	v = b.json("POST", "/id/accounts/v1/register/password"+q, map[string]string{"token": tok, "password": "plum-violin-orbit-47-quietly"}, http.StatusOK)
	redirect, _ := v["redirect"].(string)
	resp, out := b.do("GET", redirect, nil)
	if resp.StatusCode != http.StatusOK {
		b.t.Fatalf("after sign-up of %s: %d at %s: %.300s", email, resp.StatusCode, resp.Request.URL, out)
	}
	b.welcome(resp, out)
}

var (
	reWelcomeHandle = regexp.MustCompile(`id="welcome-handle" name="handle" type="text" value="([^"]*)"`)
	reWelcomeReturn = regexp.MustCompile(`name="return_to" value="([^"]*)"`)
)

// welcome finishes the Welcome step (0046) a new account lands on, keeping
// the suggested handle, and checks it goes on to where the sign-in was
// heading and is not shown again.
func (b *browser) welcome(resp *http.Response, page []byte) {
	b.t.Helper()
	if resp.Request.URL.Path != "/welcome" {
		b.t.Fatalf("a new account landed on %s, not Welcome", resp.Request.URL)
	}
	h := reWelcomeHandle.FindSubmatch(page)
	if h == nil {
		b.t.Fatalf("Welcome has no handle field: %.600s", page)
	}
	ret := ""
	if m := reWelcomeReturn.FindSubmatch(page); m != nil {
		ret = html.UnescapeString(string(m[1]))
	}
	want := ret
	if want == "" {
		want = "/"
	}
	r2, out := b.form("/welcome", url.Values{"name": {"  New Person "}, "handle": {string(h[1])}, "return_to": {ret}})
	if r2.StatusCode != http.StatusOK || r2.Request.URL.Path == "/welcome" {
		b.t.Fatalf("Welcome did not go on: %d at %s: %.300s", r2.StatusCode, r2.Request.URL, out)
	}
	if want != "/" && r2.Request.URL.RequestURI() != want && !strings.HasPrefix(r2.Request.URL.Path, "/r/") {
		b.t.Fatalf("Welcome went to %s, want %s", r2.Request.URL, want)
	}
	if m := b.me(); m["name"] != "New Person" || m["handle"] != string(h[1]) {
		b.t.Fatalf("after Welcome: %v", m)
	}
	if r3, _ := b.do("GET", "/welcome", nil); r3.Request.URL.Path == "/welcome" {
		b.t.Fatal("Welcome is shown again to an onboarded member")
	}
}

// signUpVia opens an invite page without an account, enters email there and
// creates the account, returning the browser signed in to Agora.
func signUpVia(t *testing.T, base string, codes *codeLog, page, post, email string) *browser {
	t.Helper()
	b := newBrowser(t, base)
	if resp, out := b.do("GET", page, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(out), `name="email"`) {
		t.Fatalf("invite page %s: %d %.300s", page, resp.StatusCode, out)
	}
	resp, _ := b.form(post, url.Values{"email": {email}})
	rid := resp.Request.URL.Query().Get("authRequestID")
	if rid == "" {
		t.Fatalf("the invite page did not lead to the provider: %s", resp.Request.URL)
	}
	if s, out := b.startRegistration(rid, email); s != http.StatusAccepted {
		t.Fatalf("invited %s refused: %d %s", email, s, out)
	}
	b.finishRegistration(codes, rid, email)
	return b
}

func inRoom(b *browser, slug string) bool {
	m := b.json("GET", "/api/v1/rooms", nil, http.StatusOK)
	rooms, _ := m["rooms"].([]any)
	for _, r := range rooms {
		if r.(map[string]any)["slug"] == slug {
			return true
		}
	}
	return false
}

// TestInviteOnlySignup runs the invite-only sign-up end to end through the
// embedded provider: the first account needs no invite, an uninvited address
// is refused with the message, an invited one signs up and joins the
// invite's room, and expired approvals, revoked and used-up invites, the
// per-member limit and room invite links all behave.
func TestInviteOnlySignup(t *testing.T) {
	base, srv, codes := embedded(t, map[string]string{"INVITES_PER_MEMBER": "2"})
	if !srv.Cfg.InviteOnly() {
		t.Fatal("SIGNUP should default to invite with the embedded provider")
	}

	// The first account on an empty instance needs no invite, and is the admin.
	owner := newBrowser(t, base)
	rid := owner.authRequest()
	if s, out := owner.startRegistration(rid, "owner@example.test"); s != http.StatusAccepted {
		t.Fatalf("first account refused: %d %s", s, out)
	}
	owner.finishRegistration(codes, rid, "owner@example.test")
	if m := owner.me(); m["is_admin"] != true {
		t.Fatalf("first member %v is not the admin", m)
	}

	// Anyone else needs an invite, and is told so.
	eve := newBrowser(t, base)
	s, out := eve.startRegistration(eve.authRequest(), "eve@example.test")
	if s != http.StatusForbidden || !strings.Contains(out, NeedInvite) {
		t.Fatalf("uninvited sign-up: %d %s", s, out)
	}

	// An invite with a room: the invitee signs up through /join and lands in it.
	owner.json("POST", "/api/v1/rooms", map[string]string{"name": "Hack"}, http.StatusCreated)
	inv := owner.json("POST", "/api/v1/signup-invites", map[string]any{"room": "hack", "note": "for Bo"}, http.StatusCreated)
	join := strings.TrimPrefix(inv["url"].(string), base)
	if !strings.HasPrefix(join, "/join/") {
		t.Fatalf("invite url %v", inv["url"])
	}
	if _, page := newBrowser(t, base).do("GET", join, nil); !strings.Contains(string(page), "for Bo") || !strings.Contains(string(page), "Hack") {
		t.Fatalf("join page lacks the note or room: %.500s", page)
	}
	bo := signUpVia(t, base, codes, join, join, "bo@example.test")
	if m := bo.me(); m["email"] != "bo@example.test" || m["is_admin"] == true {
		t.Fatalf("invited member %v", m)
	}
	if !inRoom(bo, "hack") {
		t.Fatal("the invitee did not join the invite's room")
	}
	list := owner.json("GET", "/api/v1/signup-invites", nil, http.StatusOK)["invites"].([]any)
	if u := list[0].(map[string]any)["uses"]; u != float64(1) {
		t.Fatalf("invite uses %v, want 1", u)
	}
	// It admitted one person; the link is now spent.
	if resp, _ := newBrowser(t, base).do("GET", join, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a used-up invite page: %d", resp.StatusCode)
	}

	// An approval that has expired no longer admits.
	inv = owner.json("POST", "/api/v1/signup-invites", map[string]any{"max_uses": 5}, http.StatusCreated)
	join = strings.TrimPrefix(inv["url"].(string), base)
	late := newBrowser(t, base)
	late.form(join, url.Values{"email": {"late@example.test"}})
	if _, err := srv.Store.Pool.Exec(context.Background(), `UPDATE signup_approvals SET expires_at = now() - interval '1 minute' WHERE email = 'late@example.test'`); err != nil {
		t.Fatal(err)
	}
	if s, out := late.startRegistration(late.authRequest(), "late@example.test"); s != http.StatusForbidden {
		t.Fatalf("expired approval: %d %s", s, out)
	}

	// Revoking an invite stops sign-ups already in flight.
	cy := newBrowser(t, base)
	resp, _ := cy.form(join, url.Values{"email": {"cy@example.test"}})
	cyRID := resp.Request.URL.Query().Get("authRequestID")
	owner.json("DELETE", "/api/v1/signup-invites/"+inv["invite"].(map[string]any)["id"].(string), nil, http.StatusNoContent)
	if s, out := cy.startRegistration(cyRID, "cy@example.test"); s != http.StatusForbidden {
		t.Fatalf("revoked invite: %d %s", s, out)
	}

	// A member may hold INVITES_PER_MEMBER usable invites, each for one person.
	bo.json("POST", "/api/v1/signup-invites", map[string]any{"max_uses": 2}, http.StatusBadRequest)
	bo.json("POST", "/api/v1/signup-invites", nil, http.StatusCreated)
	bo.json("POST", "/api/v1/signup-invites", nil, http.StatusCreated)
	if m := bo.json("POST", "/api/v1/signup-invites", nil, http.StatusConflict); m["error"].(map[string]any)["code"] != "invite_limit" {
		t.Fatalf("over the limit: %v", m)
	}
	bo.json("GET", "/api/v1/signup-invites?all=1", nil, http.StatusNotFound)
	all := owner.json("GET", "/api/v1/signup-invites?all=1", nil, http.StatusOK)["invites"].([]any)
	if len(all) != 4 {
		t.Fatalf("the admin sees %d invites, want 4", len(all))
	}

	// A room invite link works as a sign-up invite too.
	ri := owner.json("POST", "/api/v1/rooms/hack/invites", nil, http.StatusCreated)
	link := strings.TrimPrefix(ri["url"].(string), base)
	dee := signUpVia(t, base, codes, link, link+"/signup", "dee@example.test")
	if !inRoom(dee, "hack") {
		t.Fatal("the room invite did not add the new member to its room")
	}

	// The pages: a member's own invites, the admin's list, and the form.
	if resp, out := bo.do("GET", "/settings/invites", nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(out), "2 usable of 2") {
		t.Fatalf("invites page: %d %.400s", resp.StatusCode, out)
	}
	if resp, _ := bo.do("GET", "/admin/invites", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a member's /admin/invites: %d", resp.StatusCode)
	}
	if resp, out := owner.do("GET", "/admin/invites", nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(out), "@bo") {
		t.Fatalf("admin invites page: %d %.400s", resp.StatusCode, out)
	}
	resp, page := owner.form("/settings/invites", url.Values{"note": {"for Flo"}, "room": {""}, "max_uses": {"3"}, "days": {"2"}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, base+"/join/") {
		t.Fatalf("creating an invite in the page: %d %.400s", resp.StatusCode, page)
	}
	// A member who opens an invite with a room is asked, and then joins the room.
	inv = owner.json("POST", "/api/v1/signup-invites", map[string]any{"room": "hack"}, http.StatusCreated)
	owner.json("POST", "/api/v1/rooms", map[string]string{"name": "Other"}, http.StatusCreated)
	inv2 := owner.json("POST", "/api/v1/signup-invites", map[string]any{"room": "other"}, http.StatusCreated)
	join = strings.TrimPrefix(inv2["url"].(string), base)
	if resp, out := bo.do("GET", join, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(out), "Join room") || inRoom(bo, "other") {
		t.Fatalf("opening an invite while signed in: %d %.300s", resp.StatusCode, out)
	}
	if resp, _ := bo.form(join, url.Values{}); !strings.HasSuffix(resp.Request.URL.Path, "/r/other") || !inRoom(bo, "other") {
		t.Fatalf("signed-in join landed on %s", resp.Request.URL)
	}
}

// TestAdminEmails: with ADMIN_EMAILS set, the empty-instance rule is off and
// only those addresses get in without an invite.
func TestAdminEmails(t *testing.T) {
	base, _, codes := embedded(t, map[string]string{"ADMIN_EMAILS": "Boss@Example.test"})
	stranger := newBrowser(t, base)
	if s, out := stranger.startRegistration(stranger.authRequest(), "first@example.test"); s != http.StatusForbidden || !strings.Contains(out, "check ADMIN_EMAILS") || strings.Contains(out, "boss@") {
		t.Fatalf("a stranger on an empty instance: %d %s, want 403 naming the setting", s, out)
	}
	boss := newBrowser(t, base)
	rid := boss.authRequest()
	if s, out := boss.startRegistration(rid, "boss@example.test"); s != http.StatusAccepted {
		t.Fatalf("admin email refused: %d %s", s, out)
	}
	boss.finishRegistration(codes, rid, "boss@example.test")
	if m := boss.me(); m["is_admin"] != true {
		t.Fatalf("%v", m)
	}
	// Once there is someone to ask, a stranger is told to.
	if s, out := stranger.startRegistration(stranger.authRequest(), "first@example.test"); s != http.StatusForbidden || !strings.Contains(out, NeedInvite) {
		t.Fatalf("a stranger later: %d %s", s, out)
	}
}
