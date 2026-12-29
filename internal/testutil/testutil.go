// Package testutil is the integration test harness: a private, migrated
// Postgres database per test binary, the API wired to a storage provider
// (Poikile's in-memory store by default, MinIO when asked), a session
// resolver driven by a test header, and small HTTP helpers.
//
// Postgres defaults to postgres:///agora_test?host=/tmp; override with
// AGORA_TEST_DATABASE_URL (URL form). Each test binary run gets its own
// database, agora_test_<binary>_<pid>_<unix>_<random> (see Krepis's testdb package),
// so packages and overlapping runs can go in parallel. A package that uses
// it must have a TestMain that calls Main, which drops the database when the
// run ends. Tests within a binary share it and each NewEnv truncates every
// table, so tests in one package must not use t.Parallel with separate Envs.
package testutil

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	krepisdb "github.com/Kolonnade/Krepis/testdb"
	"github.com/Kolonnade/Poikile/bucket"
	pstore "github.com/Kolonnade/Poikile/store"
	"github.com/Kolonnade/Poikile/store/memory"
	s3store "github.com/Kolonnade/Poikile/store/s3"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/db"
	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/imagework"
	"github.com/Kolonnade/Agora/internal/mcp"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/stream"
	"github.com/Kolonnade/Agora/internal/system1"
	"github.com/Kolonnade/Agora/internal/testdb"
	"github.com/Kolonnade/Agora/internal/wholebody/wholebodytest"
)

// SessionHeader carries a member id, standing in for a signed-in browser.
const SessionHeader = "X-Test-Member"

// BucketPrefix starts every bucket the tests create.
const BucketPrefix = "agora-test-"

var (
	dbOnce sync.Once
	testDB *krepisdb.DB
	dbErr  error
	inMain bool
)

// Main runs a package's tests and drops its test database afterwards. Call
// it from the package's TestMain:
//
//	func TestMain(m *testing.M) { testutil.Main(m) }
func Main(m *testing.M) {
	inMain = true
	code := m.Run()
	if testDB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := testDB.Drop(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "testutil: dropping %s: %v\n", testDB.Name, err)
		}
		cancel()
	}
	os.Exit(code)
}

func setupDB() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bin := strings.TrimSuffix(filepath.Base(os.Args[0]), ".test")
	d, err := testdb.Config.Create(ctx, bin)
	if err != nil {
		dbErr = err
		return
	}
	testDB = d
	pool, err := db.Open(ctx, d.URL)
	if err != nil {
		dbErr = err
		return
	}
	defer pool.Close()
	dbErr = db.Migrate(ctx, pool)
}

// Pool returns a pool on this binary's test database with every table empty.
// It skips the test if Postgres is unreachable.
func Pool(t testing.TB) *pgxpool.Pool {
	t.Helper()
	if !inMain {
		t.Fatal("testutil: this package needs func TestMain(m *testing.M) { testutil.Main(m) } so its test database is dropped")
	}
	dbOnce.Do(setupDB)
	if dbErr != nil {
		t.Skipf("Postgres unavailable (%v); set AGORA_TEST_DATABASE_URL", dbErr)
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(testDB.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 20
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `TRUNCATE members, api_keys, rooms, room_members, invites, messages, assets,
		message_assets, tasks, events, inbox, audit_log, update_check RESTART IDENTITY CASCADE`); err != nil {
		t.Fatal(err)
	}
	return pool
}

// MinIO returns a provider on the local MinIO, or skips the test if it is
// not reachable. Override with AGORA_TEST_S3_ENDPOINT, AGORA_TEST_S3_ACCESS_KEY
// and AGORA_TEST_S3_SECRET_KEY.
func MinIO(t testing.TB) *s3store.Provider {
	t.Helper()
	ep := envOr("AGORA_TEST_S3_ENDPOINT", "http://127.0.0.1:9000")
	cl := &http.Client{Timeout: 2 * time.Second}
	resp, err := cl.Get(strings.TrimSuffix(ep, "/") + "/minio/health/live")
	if err != nil {
		t.Skipf("MinIO unavailable at %s: %v", ep, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Skipf("MinIO at %s not healthy: %s", ep, resp.Status)
	}
	p, err := s3store.FromStatic(ep, envOr("AGORA_TEST_S3_ACCESS_KEY", "agoradev"),
		envOr("AGORA_TEST_S3_SECRET_KEY", "agoradev-local-only-secret"),
		s3store.Options{Region: "us-east-1", AllowUnsupported: true})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// Options adjust NewEnv.
type Options struct {
	Provider      pstore.Provider // default: Poikile's in-memory store
	Limits        store.Limits
	MaxFileBytes  int64
	RoomBudget    int64
	DailyUpload   int64
	RatePerMinute int
	// PublicRatePerMinute bounds public API requests per client address
	// (0019); 0 is the server default.
	PublicRatePerMinute int
	// Recheck and RecheckEvery configure the stream hub.
	Recheck      func(ctx context.Context, p *authz.Principal) bool
	RecheckEvery time.Duration
	// Posted is told about every message posted through the API.
	Posted func(store.Message)
	// Transcriber turns voice messages into text (0120).
	Transcriber api.Transcriber
	// Speaker reads messages aloud (0272).
	Speaker api.Speaker
	// Guard checks posts before they are stored.
	Guard func(context.Context, store.Post) store.Post
	// Routes reports whether Posted routes a post (System 1, 0104).
	Routes func(context.Context, store.Post) bool
	// AllowSharedAgents turns on ALLOW_SHARED_AGENTS.
	AllowSharedAgents bool
	// SelectContext, ContextWindow and ContextRecent configure a run's
	// context (System 1's selection).
	SelectContext                func(context.Context, store.Message, []store.Message, bool) ([]bool, error)
	ContextWindow, ContextRecent int
	// ContextDays: the server's default age limit on a run's context (0:
	// none).
	ContextDays int
	// PushKey turns the Web Push subscription endpoints on (0028);
	// OnCleared hears Clear of pushed items.
	PushKey   string
	OnCleared func(memberID string)
	// RunEndAsk is Laya for run ends (0060); nil wakes the lead.
	RunEndAsk system1.Asker
	// ArtifactMaxFiles and ArtifactMaxBytes bound an artifact version
	// (0075); 0 is the server default.
	ArtifactMaxFiles int
	ArtifactMaxBytes int64
	// OpenRouterURL is the fake OpenRouter model lookups read (0094).
	// Empty points at a closed port, so tests never reach the network.
	OpenRouterURL string
}

// Env is one wired-up Agora API over a fresh database.
type Env struct {
	T        testing.TB
	Pool     *pgxpool.Pool
	Store    *store.Store
	Provider pstore.Provider
	Assets   *assets.Service
	API      *api.API
	Hub      *stream.Hub
	Server   *httptest.Server
	URL      string
	// RoomDeletions counts OnRoomDeleted calls.
	RoomDeletions atomic.Int32

	subjects atomic.Int32
}

// NewEnv builds the API, the stream hub (running) and the MCP endpoint over a
// fresh database, served by an httptest server.
func NewEnv(t testing.TB, o Options) *Env {
	t.Helper()
	pool := Pool(t)
	e := &Env{T: t, Pool: pool, Store: store.New(pool), Provider: o.Provider}
	if e.Provider == nil {
		e.Provider = memory.New()
	}
	var h http.Handler
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(e.Server.Close)
	e.URL = e.Server.URL

	e.Assets = &assets.Service{Provider: e.Provider, Template: bucket.Baseline(e.URL), Prefix: BucketPrefix,
		Images: imagework.Variants(), TempDir: t.TempDir()}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}
	hub, err := stream.New(e.Store, log)
	if err != nil {
		t.Fatal(err)
	}
	e.Hub = hub
	e.Hub.Origins = []string{strings.TrimPrefix(e.URL, "http://")}
	e.Hub.Recheck = o.Recheck
	e.Hub.RecheckEvery = o.RecheckEvery
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	listening := e.Hub.Claims.Chan("testutil") // every claim is woken when listening starts
	go e.Hub.Run(ctx)

	e.API = api.New(api.Config{
		Store: e.Store, Assets: e.Assets, Log: log, BaseURL: e.URL,
		MaxFileBytes: o.MaxFileBytes, RoomBudget: o.RoomBudget, DailyUpload: o.DailyUpload, Limits: o.Limits, RatePerMinute: o.RatePerMinute, PublicRatePerMinute: o.PublicRatePerMinute,
		Sessions:      e.session,
		OnRoomDeleted: func() { e.RoomDeletions.Add(1) },
		Wait:          e.Hub.Wait,
		ClaimWake:     e.Hub.Claims.Chan,
		Posted:        o.Posted,
		Transcriber:   o.Transcriber,
		Speaker:       o.Speaker,
		Guard:         o.Guard,
		Routes:        o.Routes,
		SelectContext: o.SelectContext,
		RunEndAsk:     o.RunEndAsk,
		ContextWindow: o.ContextWindow,
		ContextRecent: o.ContextRecent,
		ContextDays:   o.ContextDays,

		AllowSharedAgents: o.AllowSharedAgents,
		PushKey:           o.PushKey,
		OnCleared:         o.OnCleared,
		ArtifactMaxFiles:  o.ArtifactMaxFiles,
		ArtifactMaxBytes:  o.ArtifactMaxBytes,
		OpenRouterURL:     closedIfEmpty(o.OpenRouterURL),
	})
	e.API.SetStream(e.Hub.Handler())
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", e.API.Handler())
	mux.Handle("/mcp", mcp.New(e.API, "test").Handler())
	mux.Handle("/mcp/public", mcp.NewPublic(e.API, "test").Handler())
	mux.HandleFunc(api.ArtifactContentPrefix, e.API.ArtifactContent)
	mux.HandleFunc("/a/{id}/c/", e.API.ArtifactContent)
	h = mux
	// The hub must be listening before events are emitted, or live delivery
	// in the first moments of a test is lost and its connections are closed.
	select {
	case <-listening:
	case <-time.After(5 * time.Second):
		t.Fatal("stream hub never started listening")
	}
	return e
}

// closedIfEmpty is u, or a closed local port: tests never reach OpenRouter.
func closedIfEmpty(u string) string {
	if u == "" {
		return "http://127.0.0.1:1/api/v1"
	}
	return u
}

// session mirrors server.sessionPrincipal: the member named by the test
// header, refused when disabled.
func (e *Env) session(r *http.Request) *authz.Principal {
	id := r.Header.Get(SessionHeader)
	if id == "" {
		return nil
	}
	m, err := e.Store.MemberByID(r.Context(), id)
	if err != nil || m.Status != "active" {
		return nil
	}
	return &authz.Principal{MemberID: m.ID, Handle: m.Handle, Name: m.Name, IsAdmin: m.IsAdmin}
}

// Member creates (or updates) a member whose handle is derived from handle.
func (e *Env) Member(handle string) store.Member {
	e.T.Helper()
	m, err := e.Store.UpsertMember(context.Background(), "sub-"+handle, handle+"@example.test", strings.ToUpper(handle[:1])+handle[1:], "")
	if err != nil {
		e.T.Fatal(err)
	}
	// An established member, past the Welcome step (0046).
	if err := e.Store.MarkOnboarded(context.Background(), m.ID); err != nil {
		e.T.Fatal(err)
	}
	m.Onboarded = true
	return m
}

// Client makes requests as one caller.
type Client struct {
	e      *Env
	Auth   string // Authorization header, for keys
	Member string // member id, for sessions
	// Origin is sent on session requests; empty means the site's own.
	Origin   string
	NoOrigin bool
}

// As is a signed-in browser session for m.
func (e *Env) As(m store.Member) *Client { return &Client{e: e, Member: m.ID} }

// Bearer is a client using an API key secret.
func (e *Env) Bearer(secret string) *Client { return &Client{e: e, Auth: "Bearer " + secret} }

// Anon is a client with no credentials.
func (e *Env) Anon() *Client { return &Client{e: e} }

// Resp is a buffered response.
type Resp struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON decodes the body into v.
func (r *Resp) JSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode %d response %q: %v", r.Status, r.Body, err)
	}
}

// Map decodes the body as a JSON object.
func (r *Resp) Map(t testing.TB) map[string]any {
	t.Helper()
	var m map[string]any
	r.JSON(t, &m)
	return m
}

// ErrCode is error.code from an error body, or "".
func (r *Resp) ErrCode() string {
	var b struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &b)
	return b.Error.Code
}

// Expect fails the test unless the status is want.
func (r *Resp) Expect(t testing.TB, want int) *Resp {
	t.Helper()
	if r.Status != want {
		t.Fatalf("status %d, want %d; body: %s", r.Status, want, r.Body)
	}
	return r
}

// Do sends a request. A non-nil body that is not []byte or io.Reader is
// sent as JSON.
func (c *Client) Do(method, path string, body any) *Resp {
	c.e.T.Helper()
	return c.DoHeader(method, path, body, nil)
}

// DoHeader is Do with extra headers.
func (c *Client) DoHeader(method, path string, body any, h http.Header) *Resp {
	c.e.T.Helper()
	var rd io.Reader
	ct := ""
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case io.Reader:
		rd = b
	default:
		j, err := json.Marshal(b)
		if err != nil {
			c.e.T.Fatal(err)
		}
		rd = bytes.NewReader(j)
		ct = "application/json"
	}
	req, err := http.NewRequest(method, c.e.URL+path, rd)
	if err != nil {
		c.e.T.Fatal(err)
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	c.decorate(req.Header)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.e.T.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		c.e.T.Fatal(err)
	}
	return &Resp{Status: resp.StatusCode, Header: resp.Header, Body: b}
}

// Header returns the credential headers this client sends.
func (c *Client) Header() http.Header {
	h := http.Header{}
	c.decorate(h)
	return h
}

// Hold sends a request with the first part of its body, and the rest when the
// function it returns is called.
func (c *Client) Hold(method, path, contentType, first string) func(rest string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Content-Type", contentType)
	c.decorate(r.Header)
	return wholebodytest.Hold(c.e.Server.Config.Handler, r, first)
}

func (c *Client) decorate(h http.Header) {
	if c.Auth != "" {
		h.Set("Authorization", c.Auth)
	}
	if c.Member != "" {
		h.Set(SessionHeader, c.Member)
		if !c.NoOrigin {
			o := c.Origin
			if o == "" {
				o = c.e.URL
			}
			h.Set("Origin", o)
		}
	}
}

// Key creates an API key for m through the session-only route and returns
// its id and secret.
func (e *Env) Key(m store.Member, req api.KeyRequest) (id, secret string) {
	e.T.Helper()
	var out struct {
		Key    store.APIKey `json:"key"`
		Secret string       `json:"secret"`
	}
	e.As(m).Do("POST", "/api/v1/keys", req).Expect(e.T, http.StatusCreated).JSON(e.T, &out)
	return out.Key.ID, out.Secret
}

// AgentKey creates a key with the agent preset.
func (e *Env) AgentKey(m store.Member, label string) (id, secret string) {
	return e.Key(m, api.KeyRequest{Label: label, Preset: "agent"})
}

// Room creates a room owned by m (as a session) and adds the others.
func (e *Env) Room(owner store.Member, name string, others ...store.Member) store.Room {
	e.T.Helper()
	var out struct {
		Room store.Room `json:"room"`
	}
	c := e.As(owner)
	c.Do("POST", "/api/v1/rooms", map[string]string{"name": name}).Expect(e.T, http.StatusCreated).JSON(e.T, &out)
	for _, o := range others {
		c.Do("POST", "/api/v1/rooms/"+out.Room.Slug+"/members", map[string]string{"member": o.Handle}).Expect(e.T, http.StatusOK)
	}
	return out.Room
}

// Team creates a team from a room its owner owns: the room's members join
// and the room is linked, so tasks can be created in it.
func (e *Env) Team(owner store.Member, room store.Room) store.Team {
	e.T.Helper()
	var out struct {
		Team store.Team `json:"team"`
	}
	e.As(owner).Do("POST", "/api/v1/teams", map[string]string{"room": room.Slug}).Expect(e.T, http.StatusCreated).JSON(e.T, &out)
	return out.Team
}

// GrantLead gives the agents with these handles the scopes a team's lead
// needs (store.LeadScopes, 0063), as their owner would on the agent's page.
func (e *Env) GrantLead(handles ...string) {
	e.T.Helper()
	for _, h := range handles {
		tag, err := e.Pool.Exec(context.Background(), `UPDATE agents SET scopes = ARRAY(SELECT DISTINCT unnest(scopes || $2::text[]))
			WHERE member_id = (SELECT id FROM members WHERE handle = $1)`, h, store.LeadScopes)
		if err != nil {
			e.T.Fatal(err)
		}
		if tag.RowsAffected() != 1 {
			e.T.Fatalf("GrantLead: no agent @%s", h)
		}
	}
}

// TeamRoom is Room followed by Team: a room linked to a team of its members.
func (e *Env) TeamRoom(owner store.Member, name string, others ...store.Member) store.Room {
	e.T.Helper()
	rm := e.Room(owner, name, others...)
	t := e.Team(owner, rm)
	rm.TeamID, rm.Team = &t.ID, &t.Slug
	return rm
}

// Post posts a message and returns it.
func (c *Client) Post(room, body string, extra ...map[string]any) store.Message {
	c.e.T.Helper()
	in := map[string]any{"body": body}
	for _, x := range extra {
		for k, v := range x {
			in[k] = v
		}
	}
	var out struct {
		Message store.Message `json:"message"`
	}
	c.Do("POST", "/api/v1/rooms/"+room+"/messages", in).Expect(c.e.T, http.StatusCreated).JSON(c.e.T, &out)
	return out.Message
}

// Inbox lists the caller's inbox.
func (c *Client) Inbox() []store.InboxItem {
	c.e.T.Helper()
	var out struct {
		Items []store.InboxItem `json:"items"`
	}
	c.Do("GET", "/api/v1/inbox", nil).Expect(c.e.T, http.StatusOK).JSON(c.e.T, &out)
	return out.Items
}

// Upload runs the two-step upload and returns the finished asset.
func (c *Client) Upload(room, filename, contentType string, data []byte) store.Asset {
	c.e.T.Helper()
	id := c.StartUpload(room, filename, contentType, int64(len(data)))
	var out struct {
		Asset store.Asset `json:"asset"`
	}
	c.DoHeader("PUT", "/api/v1/assets/"+id+"/content", data, http.Header{"Content-Type": {contentType}}).
		Expect(c.e.T, http.StatusOK).JSON(c.e.T, &out)
	return out.Asset
}

// StartUpload begins an upload and returns the asset id.
func (c *Client) StartUpload(room, filename, contentType string, size int64) string {
	c.e.T.Helper()
	var out struct {
		Asset  store.Asset `json:"asset"`
		Upload struct {
			URL string `json:"url"`
		} `json:"upload"`
	}
	c.Do("POST", "/api/v1/rooms/"+room+"/assets", map[string]any{"filename": filename, "content_type": contentType, "size": size}).
		Expect(c.e.T, http.StatusCreated).JSON(c.e.T, &out)
	if !strings.HasSuffix(out.Upload.URL, "/api/v1/assets/"+out.Asset.ID+"/content") {
		c.e.T.Fatalf("upload url %q", out.Upload.URL)
	}
	return out.Asset.ID
}

// Eventually retries fn until it returns true or the timeout passes.
func Eventually(t testing.TB, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// LinkRepo records remote (any form git uses) as the repository of the
// room with slug, as a runner's report of its project folder does (0128).
func (e *Env) LinkRepo(slug, remote string, branch ...string) {
	e.T.Helper()
	r, err := gitstatus.NormalizeRemote(remote)
	if err != nil {
		e.T.Fatalf("LinkRepo %q: %v", remote, err)
	}
	b := "main"
	if len(branch) > 0 && branch[0] != "" {
		b = branch[0]
	}
	var id string
	if err := e.Pool.QueryRow(context.Background(), `SELECT id FROM rooms WHERE slug = $1`, slug).Scan(&id); err != nil {
		e.T.Fatalf("LinkRepo #%s: %v", slug, err)
	}
	if err := e.Store.SetRoomRepo(context.Background(), id, &store.RoomRepo{Remote: r, Branch: b}); err != nil {
		e.T.Fatalf("LinkRepo #%s: %v", slug, err)
	}
}
