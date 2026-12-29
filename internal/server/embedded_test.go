package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/config"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
	"github.com/Kolonnade/Agora/internal/wholebody/wholebodytest"
)

// codeLog captures the sign-in codes the provider logs for a test mail domain.
type codeLog struct {
	mu    sync.Mutex
	codes map[string]string
	next  slog.Handler
}

func (c *codeLog) Enabled(context.Context, slog.Level) bool { return true }
func (c *codeLog) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *codeLog) WithGroup(string) slog.Handler            { return c }
func (c *codeLog) Handle(_ context.Context, r slog.Record) error {
	var to, code string
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "to":
			to = a.Value.String()
		case "code":
			code = a.Value.String()
		}
		return true
	})
	if to != "" && code != "" {
		c.mu.Lock()
		c.codes[to] = code
		c.mu.Unlock()
	}
	return nil
}

func (c *codeLog) code(t *testing.T, email string) string {
	t.Helper()
	var got string
	tu.Eventually(t, 5*time.Second, "sign-in code for "+email, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		got = c.codes[email]
		return got != ""
	})
	return got
}

// testCryptoKey is the same for every test in the binary: the provider's
// schema, and its sealed signing key, outlive one test.
const testCryptoKey = "6167f2c1d5e0b8a94c3f7e2d1a0b9c8d7e6f5a4b3c2d1e0f9a8b7c6d5e4f3a2b"

func hexKey(t *testing.T) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newBrowser(t *testing.T, base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: base, c: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

func (b *browser) do(method, u string, body any) (*http.Response, []byte) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	if strings.HasPrefix(u, "/") {
		u = b.base + u
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		b.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != "GET" {
		req.Header.Set("Origin", b.base)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp, out
}

func (b *browser) json(method, u string, body any, want int) map[string]any {
	b.t.Helper()
	resp, out := b.do(method, u, body)
	if resp.StatusCode != want {
		b.t.Fatalf("%s %s: %d, want %d: %s", method, u, resp.StatusCode, want, out)
	}
	var m map[string]any
	if len(out) > 0 {
		if err := json.Unmarshal(out, &m); err != nil {
			b.t.Fatalf("%s %s: %v: %s", method, u, err, out)
		}
	}
	return m
}

// authRequest starts a sign-in at Agora and returns the provider's request ID.
func (b *browser) authRequest() string {
	b.t.Helper()
	resp, _ := b.do("GET", "/auth/login", nil)
	rid := resp.Request.URL.Query().Get("authRequestID")
	if rid == "" || !strings.HasPrefix(resp.Request.URL.Path, "/id/") {
		b.t.Fatalf("sign-in landed on %s, not the embedded provider", resp.Request.URL)
	}
	return rid
}

func (b *browser) me() map[string]any {
	b.t.Helper()
	m := b.json("GET", "/api/v1/me", nil, http.StatusOK)
	member, _ := m["member"].(map[string]any)
	return member
}

// TestEmbeddedProvider runs Portiko inside Agora at BASE_URL/id against the
// test database and signs a person up and in with a password, through the
// provider's /id/accounts/v1 API and Agora's callback, to an authenticated
// /api/v1/me.
func TestEmbeddedProvider(t *testing.T) {
	pool := tu.Pool(t)
	codes := &codeLog{codes: map[string]string{}}
	prev := slog.Default()
	slog.SetDefault(slog.New(codes))
	t.Cleanup(func() { slog.SetDefault(prev) })

	var h http.Handler
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	// localhost rather than 127.0.0.1: it is the WebAuthn relying party ID.
	base := strings.Replace(ts.URL, "127.0.0.1", "localhost", 1)

	for k, v := range map[string]string{
		"BASE_URL": base, "DATABASE_URL": pool.Config().ConnString(), "INSECURE": "1",
		"COOKIE_KEY": hexKey(t), "SESSION_KEY": hexKey(t), "STORAGE_DIR": t.TempDir(),
		"PORTIKO_EMBEDDED": "1", "PORTIKO_CRYPTO_KEY": testCryptoKey, "PORTIKO_REGISTRATION": "open",
		"PORTIKO_TEST_MAIL_DOMAINS": "example.test", "PORTIKO_RATE_LIMIT_EXEMPT": "127.0.0.1,::1",
		"PORTIKO_ISSUER": "", "PORTIKO_CLIENT_ID": "", "PORTIKO_CLIENT_SECRET": "", "SYSTEM1_URL": "",
	} {
		t.Setenv(k, v)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Issuer != base+"/id" || cfg.Embedded == nil || cfg.ClientSecret == "" {
		t.Fatalf("issuer %q, embedded %v, secret set %v", cfg.Issuer, cfg.Embedded != nil, cfg.ClientSecret != "")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// Startup is idempotent: a second start migrates and registers again.
	for i := 0; i < 2; i++ {
		srv, err := New(ctx, cfg, pool, log)
		if err != nil {
			t.Fatalf("start %d: %v", i+1, err)
		}
		t.Cleanup(srv.Close)
		h = srv.Handler
	}

	// The Agora skill is public and embedded (0056).
	for path, want := range map[string]string{"/skills/agora.json": `"tarball": "/skills/agora.tar.gz"`, "/skills/agora/SKILL.md": "name: agora"} {
		res, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || !strings.Contains(string(b), want) {
			t.Errorf("GET %s: %d %.200s", path, res.StatusCode, b)
		}
	}

	anon := newBrowser(t, base)
	disc := anon.json("GET", "/id/.well-known/openid-configuration", nil, http.StatusOK)
	if disc["issuer"] != base+"/id" {
		t.Fatalf("discovery issuer %v", disc["issuer"])
	}
	resp, _ := anon.do("GET", "/id/signin", nil)
	if csp := resp.Header.Get("Content-Security-Policy"); strings.Contains(csp, "script-src") {
		t.Fatalf("provider page got Agora's script policy: %q", csp)
	}
	resp, _ = anon.do("GET", "/healthz", nil)
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("Agora page lost its policy: %q", csp)
	}
	if resp, _ := anon.do("GET", "/api/v1/me", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous /api/v1/me: %d", resp.StatusCode)
	}

	const email, password = "ada@example.test", "plum-violin-orbit-47-quietly"
	b := newBrowser(t, base)
	rid := b.authRequest()
	q := "?authRequestID=" + url.QueryEscape(rid)
	b.json("POST", "/id/accounts/v1/register/start"+q, map[string]string{"email": email}, http.StatusAccepted)
	v := b.json("POST", "/id/accounts/v1/register/verify"+q, map[string]string{"email": email, "code": codes.code(t, email)}, http.StatusOK)
	tok, _ := v["password_token"].(string)
	if tok == "" {
		t.Fatalf("no password_token (PASSWORDS should default to allow): %v", v)
	}
	v = b.json("POST", "/id/accounts/v1/register/password"+q, map[string]string{"token": tok, "password": password}, http.StatusOK)
	redirect, _ := v["redirect"].(string)
	if resp, out := b.do("GET", redirect, nil); resp.StatusCode != http.StatusOK || resp.Request.URL.Host != strings.TrimPrefix(base, "http://") {
		t.Fatalf("after sign-up: %d at %s: %.300s", resp.StatusCode, resp.Request.URL, out)
	}
	m := b.me()
	if m["email"] != email || m["is_admin"] != true {
		t.Fatalf("signed-up member %v: want %s, the first member and so the admin", m, email)
	}
	id := m["id"]

	// A second browser signs in with the password.
	b2 := newBrowser(t, base)
	q = "?authRequestID=" + url.QueryEscape(b2.authRequest())
	v = b2.json("POST", "/id/accounts/v1/login/password"+q, map[string]string{"email": email, "password": password}, http.StatusOK)
	redirect, _ = v["redirect"].(string)
	b2.do("GET", redirect, nil)
	if m := b2.me(); m["id"] != id || m["email"] != email {
		t.Fatalf("signed-in member %v, want %v", m, id)
	}

	// The provider's cookie stays under /id; Agora's session cookie is Agora's.
	u, _ := url.Parse(base + "/")
	for _, c := range b2.c.Jar.Cookies(u) {
		if c.Name == "accounts_sso" {
			t.Fatal("the provider's cookie is sent to Agora's own paths")
		}
	}

	// What a browser began to send before its person signed out isn't done.
	hold := func(path, contentType, first string) func(string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", base+path, nil)
		for _, c := range b2.c.Jar.Cookies(u) {
			r.AddCookie(c)
		}
		r.Header.Set("Origin", base)
		r.Header.Set("Content-Type", contentType)
		return wholebodytest.Hold(h, r, first)
	}
	const form = "application/x-www-form-urlencoded"
	if w := hold("/api/v1/rooms", "application/json", `{"name": `)(`"In time"}`); w.Code != http.StatusCreated {
		t.Fatalf("a held request: %d %s", w.Code, w.Body)
	}
	if err := store.New(pool).MarkOnboarded(ctx, id.(string)); err != nil {
		t.Fatal(err)
	}
	viaAPI, viaPage := hold("/api/v1/rooms", "application/json", `{"name": `), hold("/rooms", form, "name=")
	b2.do("POST", "/auth/logout", nil)
	if w := viaAPI(`"Too late"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("API after signing out: %d %s", w.Code, w.Body)
	}
	if w := viaPage("Too+late"); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
		t.Errorf("page after signing out: %d %.200s", w.Code, w.Body)
	}
	var late int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM rooms WHERE name = 'Too late'`).Scan(&late); err != nil || late != 0 {
		t.Errorf("%d rooms, %v", late, err)
	}
}
