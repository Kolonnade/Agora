package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

const (
	linkPassword  = "plum-violin-orbit-47-quietly"
	linkPassword2 = "copper-lantern-drift-82-softly"
)

func setupCode(t *testing.T, srv *Server, memberID, code string) string {
	t.Helper()
	if err := srv.Store.CreateSetupLink(context.Background(), memberID, api.SetupHash(code), time.Hour); err != nil {
		t.Fatal(err)
	}
	return "/setup/" + code
}

// post is a same-origin JSON post, as the provider's page makes it.
func (b *browser) post(path string, body any) (int, map[string]any) {
	b.t.Helper()
	blob, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", b.base+path, strings.NewReader(string(blob)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", b.base)
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// finishLink is the provider's page after a link's form: a password, then the
// way back to Agora. resp is what the form led to.
func (b *browser) finishLink(resp *http.Response, page, password string) (*http.Response, []byte) {
	b.t.Helper()
	rid := resp.Request.URL.Query().Get("authRequestID")
	if rid == "" || !strings.Contains(page, `id="approvedStep"`) {
		b.t.Fatalf("the form did not lead to the approved step: %d %s", resp.StatusCode, resp.Request.URL)
	}
	q := "?authRequestID=" + url.QueryEscape(rid)
	code, v := b.post("/id/accounts/v1/register/approved"+q, map[string]any{})
	if code != http.StatusOK {
		b.t.Fatalf("approved: %d %v", code, v)
	}
	code, v = b.post("/id/accounts/v1/register/password"+q, map[string]any{"token": v["password_token"], "password": password})
	redirect, _ := v["redirect"].(string)
	if code != http.StatusOK || redirect == "" {
		b.t.Fatalf("password: %d %v", code, v)
	}
	return b.do("GET", redirect, nil)
}

func (b *browser) viaLink(link, post, email string) {
	b.t.Helper()
	if resp, out := b.do("GET", link, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(out), "Nothing is sent to it") {
		b.t.Fatalf("%s: %d %.300s", link, resp.StatusCode, out)
	}
	resp, page := b.form(post, url.Values{"email": {email}})
	resp, out := b.finishLink(resp, page, linkPassword)
	b.welcome(resp, out)
}

// TestNoMail is an Agora with no mail service from its first start: the setup
// link makes the admin, an invite brings in the next person, and a recovery
// link lets one back in. No code is ever made.
func TestNoMail(t *testing.T) {
	base, srv, codes := embedded(t, map[string]string{"PORTIKO_NO_MAIL": "1"})
	ctx := context.Background()

	_, page := newBrowser(t, base).do("GET", "/", nil)
	if s := string(page); !strings.Contains(s, "agora setup-link") || strings.Contains(s, "prompt=create") {
		t.Fatalf("landing page of an empty Agora: %.1500s", s)
	}
	// Without the link nobody gets in, though the instance is empty.
	eve := newBrowser(t, base)
	if s, _ := eve.startRegistration(eve.authRequest(), "eve@example.test"); s != http.StatusForbidden {
		t.Fatalf("a code for a stranger: %d", s)
	}
	if s, _ := eve.post("/id/accounts/v1/register/approved", map[string]any{}); s != http.StatusUnauthorized {
		t.Fatalf("no approval: %d", s)
	}

	// A new link replaces the last one, and opening one does not use it up.
	old := setupCode(t, srv, "", "old")
	link := setupCode(t, srv, "", "first")
	if resp, _ := eve.do("GET", old, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a replaced link: %d", resp.StatusCode)
	}
	for range 3 {
		if resp, _ := eve.do("GET", link, nil); resp.StatusCode != http.StatusOK || resp.Header.Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("the link: %d %v", resp.StatusCode, resp.Header)
		}
	}
	owner := newBrowser(t, base)
	if resp, out := owner.form(link, url.Values{"email": {"nonsense"}}); resp.StatusCode != http.StatusBadRequest || !strings.Contains(out, "Enter an email address") {
		t.Fatalf("a bad address: %d", resp.StatusCode)
	}
	owner.viaLink(link, link, "owner@example.test")
	if m := owner.me(); m["is_admin"] != true || m["email"] != "owner@example.test" {
		t.Fatalf("first member %v", m)
	}
	if resp, _ := eve.do("GET", link, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a used setup link: %d", resp.StatusCode)
	}
	if err := srv.Store.CreateSetupLink(ctx, "", []byte("x"), time.Hour); err != store.ErrHasMembers {
		t.Fatalf("a setup link with members: %v", err)
	}

	// An invite, sent however the admin likes.
	owner.json("POST", "/api/v1/rooms", map[string]string{"name": "Hack"}, http.StatusCreated)
	inv := owner.json("POST", "/api/v1/signup-invites", map[string]any{"room": "hack"}, http.StatusCreated)
	join := strings.TrimPrefix(inv["url"].(string), base)
	// An invite can't be turned into the admin's account.
	if resp, page := eve.form(join, url.Values{"email": {"owner@example.test"}}); strings.Contains(page, `id="approvedStep"`) {
		t.Fatalf("an invite approved an existing account at %s", resp.Request.URL)
	}
	if s, _ := eve.post("/id/accounts/v1/register/approved", map[string]any{}); s != http.StatusUnauthorized {
		t.Fatalf("approved for an existing account: %d", s)
	}
	bo := newBrowser(t, base)
	bo.viaLink(join, join, "bo@example.test")
	if m := bo.me(); m["is_admin"] == true || !inRoom(bo, "hack") {
		t.Fatalf("invited member %v", m)
	}
	ri := owner.json("POST", "/api/v1/rooms/hack/invites", nil, http.StatusCreated)
	rlink := strings.TrimPrefix(ri["url"].(string), base)
	dee := newBrowser(t, base)
	dee.viaLink(rlink, rlink+"/signup", "dee@example.test")
	if !inRoom(dee, "hack") {
		t.Fatal("the room invite did not add the new member")
	}

	// Bo loses their device.
	m, err := srv.Store.MemberByHandleOrEmail(ctx, "bo@example.test")
	if err != nil {
		t.Fatal(err)
	}
	rec := setupCode(t, srv, m.ID, "bo-back")
	phone := newBrowser(t, base)
	if resp, out := phone.do("GET", rec, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(out), "Continue as @bo") {
		t.Fatalf("recovery page: %d", resp.StatusCode)
	}
	resp, p := phone.form(rec, nil)
	phone.finishLink(resp, p, linkPassword2)
	if got := phone.me(); got["id"] != m.ID {
		t.Fatalf("recovered %v, want %s", got, m.ID)
	}
	if resp, _ := eve.do("GET", rec, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a used recovery link: %d", resp.StatusCode)
	}
	// Expired links, and posts from other sites.
	rec = setupCode(t, srv, m.ID, "bo-again")
	req, _ := http.NewRequest("POST", base+rec, nil)
	req.Header.Set("Origin", "https://evil.example")
	xr, err := eve.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, xr.Body)
	xr.Body.Close()
	if xr.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin: %d", xr.StatusCode)
	}
	if _, err := srv.Store.Pool.Exec(ctx, `UPDATE setup_links SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if resp, _ := eve.form(rec, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an expired link: %d", resp.StatusCode)
	}

	codes.mu.Lock()
	defer codes.mu.Unlock()
	if len(codes.codes) != 0 {
		t.Fatalf("codes were made: %v", codes.codes)
	}
}

// Someone who made their account and closed the page before coming back can
// open the link again and sign in.
func TestNoMailFinishLater(t *testing.T) {
	base, srv, _ := embedded(t, map[string]string{"PORTIKO_NO_MAIL": "1"})
	link := setupCode(t, srv, "", "first")
	b := newBrowser(t, base)
	resp, _ := b.form(link, url.Values{"email": {"owner@example.test"}})
	q := "?authRequestID=" + url.QueryEscape(resp.Request.URL.Query().Get("authRequestID"))
	_, v := b.post("/id/accounts/v1/register/approved"+q, map[string]any{})
	if s, v := b.post("/id/accounts/v1/register/password"+q, map[string]any{"token": v["password_token"], "password": linkPassword}); s != http.StatusOK {
		t.Fatalf("password: %d %v", s, v)
	}
	again := newBrowser(t, base)
	resp, page := again.form(link, url.Values{"email": {"owner@example.test"}})
	if resp.StatusCode != http.StatusOK || strings.Contains(page, `id="approvedStep"`) {
		t.Fatalf("the second visit: %d at %s", resp.StatusCode, resp.Request.URL)
	}
	q = "?authRequestID=" + url.QueryEscape(resp.Request.URL.Query().Get("authRequestID"))
	s, v := again.post("/id/accounts/v1/login/password"+q, map[string]any{"email": "owner@example.test", "password": linkPassword})
	redirect, _ := v["redirect"].(string)
	if s != http.StatusOK || redirect == "" {
		t.Fatalf("sign-in: %d %v", s, v)
	}
	r2, out := again.do("GET", redirect, nil)
	again.welcome(r2, out)
	if m := again.me(); m["is_admin"] != true {
		t.Fatalf("%v", m)
	}
}

// A link for one person admits one, even when several finish at once.
func TestClaimApprovalOnce(t *testing.T) {
	_, srv, _ := embedded(t, nil)
	ctx := context.Background()
	st := srv.Store
	m, err := st.UpsertMember(ctx, "sub", "owner@example.test", "", "")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := st.CreateSignupInvite(ctx, m.ID, "", []byte("h"), "", time.Hour, 1)
	if err != nil {
		t.Fatal(err)
	}
	emails := []string{"a@example.test", "b@example.test", "c@example.test", "d@example.test", "e@example.test", "f@example.test"}
	for _, e := range emails {
		if err := st.ApproveSignup(ctx, e, inv.ID, "", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	errs := make([]error, len(emails))
	for i, e := range emails {
		wg.Go(func() { _, errs[i] = st.ClaimApproval(ctx, e) })
	}
	wg.Wait()
	n := 0
	for _, err := range errs {
		if err == nil {
			n++
		} else if err != store.ErrNotFound {
			t.Error(err)
		}
	}
	if n != 1 {
		t.Fatalf("%d people used a link for one", n)
	}
}

func TestSetupCommand(t *testing.T) {
	for _, tc := range [][4]string{
		{"/opt/agora/current/agora", "", "linux", "sudo /opt/agora/current/agora setup-link"},
		{"/Users/ada/agora-server/current/agora", "/Users/ada", "darwin", "~/agora-server/current/agora setup-link"},
		{"/usr/local/bin/agora", "/Users/ada", "darwin", "/usr/local/bin/agora setup-link"},
		{"agora", "/home/ada", "linux", "agora setup-link"},
	} {
		if got := setupCommand(tc[0], tc[1], tc[2]); got != tc[3] {
			t.Errorf("%v: %q", tc[:3], got)
		}
	}
}
