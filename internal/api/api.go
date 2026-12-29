// Package api is Agora's REST API under /api/v1. The MCP server and the web UI
// both go through it, so scope checks, validation and auditing live here only.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/openrouter"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
	"github.com/Kolonnade/Agora/internal/wholebody"
)

// SessionResolver returns the principal for a browser session, or nil when
// the request carries no valid session.
type SessionResolver func(r *http.Request) *authz.Principal

// Config holds the API's limits and wiring.
type Config struct {
	Store    *store.Store
	Assets   *assets.Service
	Sessions SessionResolver
	Log      *slog.Logger
	// BaseURL is the public origin, e.g. https://agora.sstools.co.
	BaseURL string
	// MaxFileBytes bounds one upload; RoomBudget bounds a room's total bytes.
	MaxFileBytes int64
	RoomBudget   int64
	// DailyUpload bounds the bytes uploaded to one room in any 24 hours, so a
	// runaway agent cannot fill storage; 0 turns it off.
	DailyUpload int64
	// InlineMax bounds text returned inline by the MCP get_asset tool and
	// accepted inline by upload_asset.
	InlineMax int64
	Limits    store.Limits
	// RatePerMinute bounds requests per API key.
	RatePerMinute int
	// PublicRatePerMinute bounds public API requests (0019) per client
	// address; 0 means DefaultPublicRate.
	PublicRatePerMinute int
	// TrustedProxies are the reverse proxies whose X-Forwarded-For the
	// public rate limit believes; nil means loopback only.
	TrustedProxies []netip.Prefix
	// OnRoomDeleted wakes the room deletion worker.
	OnRoomDeleted func()
	// RoomDeleteAfter is how long a deleted room waits, hidden and
	// restorable by its owner, before it is removed (0032;
	// ROOM_DELETE_AFTER_DAYS). 0 means DefaultRoomDeleteAfter.
	RoomDeleteAfter time.Duration
	// OnArchive wakes the room archive builder (0033).
	OnArchive func()
	// Wait blocks until an inbox item for p arrives (long-poll inbox).
	Wait func(ctx context.Context, p *authz.Principal) bool
	// ClaimWake, when set, returns a channel that closes when claimable
	// work for the owner may have arrived (0118). A waiting runner claim
	// sleeps on it instead of querying every second. Nil polls every
	// second, as before.
	ClaimWake func(ownerID string) <-chan struct{}
	// AllowSharedAgents lets owners mark agents shared, so other rooms'
	// owners can add them (ALLOW_SHARED_AGENTS). When false, shared agents
	// behave as private ones.
	AllowSharedAgents bool
	// Transcriber, if set, turns voice messages into text (EARSHOT_URL,
	// 0120); TranscribeTimeout bounds one transcription.
	Transcriber       Transcriber
	TranscribeTimeout time.Duration
	// Speaker, if set, reads messages aloud (MOUTHPIECE_URL, 0272).
	Speaker Speaker
	// Posted, if set, is told about every message posted through the API
	// after it is stored (System 1 routing). It must not block.
	Posted func(store.Message)
	// Guard, if set, checks a post before it is stored and may hold some of
	// its agent wakes (System 1's guard on agents waking agents).
	Guard func(context.Context, store.Post) store.Post
	// Routes, if set, reports whether Posted will route a post once it is
	// stored (a person's unmentioned thread reply, 0104): the store then
	// leaves the thread's agents for System 1 to pick from.
	Routes func(context.Context, store.Post) bool
	// SelectContext, if set, picks which of the messages before a run's
	// trigger its agent needs (System 1's context selection): before is
	// oldest first (in a thread, the root first), and keep says which to
	// send. An error, or nil SelectContext, sends the plain recent window.
	SelectContext func(ctx context.Context, trigger store.Message, before []store.Message, thread bool) (keep []bool, err error)
	// RunEndAsk is Laya, asked what should happen when a task run ends
	// with no clear next step (0060). Nil (System 1 off) wakes the lead.
	RunEndAsk system1.Asker
	// ContextWindow is how many messages selection reads (CONTEXT_WINDOW,
	// default 100); ContextRecent is the plain window sent without
	// selection, or when it fails (CONTEXT_RECENT, default 40).
	ContextWindow, ContextRecent int
	// ContextDays: a run's context reads only messages newer than this many
	// days before its trigger (CONTEXT_DAYS; 0 is no age limit). A team's
	// context_days and context_messages override it and ContextWindow.
	ContextDays int
	// Invites bounds who may create sign-up invites.
	Invites InviteSettings
	// PushKey is the VAPID public key when Web Push is configured (0028);
	// empty turns the push subscription endpoints off.
	PushKey string
	// PushHosts are the push services a subscription endpoint may name
	// (host suffixes); nil means DefaultPushHosts.
	PushHosts []string
	// ArtifactMaxFiles and ArtifactMaxBytes bound one version of an
	// artifact (0075; ARTIFACT_MAX_FILES, ARTIFACT_MAX_BYTES); 0 is the
	// default. ArtifactKey signs artifact content links
	// (ArtifactContentKey); nil picks a random key, so links end with the
	// process. ArtifactTokenTTL is how long a link works (0: an hour).
	ArtifactMaxFiles int
	ArtifactMaxBytes int64
	ArtifactKey      []byte
	ArtifactTokenTTL time.Duration
	// ArtifactDeleteAfter is how long a deleted artifact waits, hidden and
	// restorable by its owner, before it is removed (0077;
	// ARTIFACT_DELETE_AFTER_DAYS). 0 means RoomDeleteAfter.
	ArtifactDeleteAfter time.Duration
	// OnArtifactDeleted wakes the deletion worker.
	OnArtifactDeleted func()
	// OnCleared, if set, is told when Clear cleared items that had been
	// pushed, so Web Push can close the notification on the person's
	// devices. It must not block.
	OnCleared func(memberID string)
	// OpenRouterURL is OpenRouter's API, read for model details (0094;
	// OPENROUTER_URL); empty is openrouter.DefaultBaseURL. Tests point it
	// at a fake server.
	OpenRouterURL string
}

// API is the REST handler.
type API struct {
	cfg  Config
	st   *store.Store
	log  *slog.Logger
	mux  *http.ServeMux
	rate *limiter
	// pub serves the public API (0019); pubRate limits it per address.
	pub     *http.ServeMux
	pubRate *limiter
	// clock is the time team instructions are judged by (0048); nil is
	// time.Now. Tests move it with SetNow.
	clock atomic.Pointer[func() time.Time]
	// tickets are the one-time passes that let an artifact's frame load its
	// page (0091).
	tickets frameTickets
	// storing are the assets (ids) whose bytes are being written now.
	storing sync.Map
	// openRouter reads OpenRouter's model catalogue (0094).
	openRouter *openrouter.Client
	// clips are messages read aloud lately (0272).
	clips clipCache
}

// SetNow replaces the clock team instructions and their pause are judged
// by (expiry, pause times); nil puts back time.Now. For tests.
func (a *API) SetNow(now func() time.Time) {
	if now == nil {
		a.clock.Store(nil)
		return
	}
	a.clock.Store(&now)
}

func (a *API) now() time.Time {
	if f := a.clock.Load(); f != nil {
		return (*f)()
	}
	return time.Now()
}

// New returns the API. Mount Handler() at /api/v1/.
func New(cfg Config) *API {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.MaxFileBytes == 0 {
		cfg.MaxFileBytes = 10 << 20
	}
	if cfg.RoomBudget == 0 {
		cfg.RoomBudget = 10 << 30
	}
	if cfg.InlineMax == 0 {
		cfg.InlineMax = 10 << 20
	}
	if cfg.Limits == (store.Limits{}) {
		cfg.Limits = store.DefaultLimits
	}
	if cfg.RatePerMinute == 0 {
		cfg.RatePerMinute = 600
	}
	if cfg.RoomDeleteAfter <= 0 {
		cfg.RoomDeleteAfter = DefaultRoomDeleteAfter
	}
	if cfg.ArtifactDeleteAfter <= 0 {
		cfg.ArtifactDeleteAfter = cfg.RoomDeleteAfter
	}
	if cfg.PublicRatePerMinute == 0 {
		cfg.PublicRatePerMinute = DefaultPublicRate
	}
	if cfg.ArtifactMaxFiles <= 0 {
		cfg.ArtifactMaxFiles = DefaultArtifactMaxFiles
	}
	if cfg.ArtifactMaxBytes <= 0 {
		cfg.ArtifactMaxBytes = DefaultArtifactMaxBytes
	}
	if len(cfg.ArtifactKey) == 0 {
		cfg.ArtifactKey = randomKey()
	}
	if cfg.ArtifactTokenTTL <= 0 {
		cfg.ArtifactTokenTTL = DefaultArtifactTokenTTL
	}
	a := &API{cfg: cfg, st: cfg.Store, log: cfg.Log, mux: http.NewServeMux(), rate: newLimiter(cfg.RatePerMinute), pubRate: newLimiter(cfg.PublicRatePerMinute),
		openRouter: openrouter.New(cfg.OpenRouterURL)}
	a.routes()
	a.publicRoutes()
	return a
}

// Config returns the API's configuration.
func (a *API) Config() Config { return a.cfg }

// MaxJSON is the most that a request's JSON may have.
const MaxJSON = 1 << 20

// Handler authenticates every request and routes it. One with a body is
// authenticated again when all of it is there; handlers that take more than
// MaxJSON ask again themselves (stillAllowed).
func (a *API) Handler() http.Handler {
	h := wholebody.Handler(func(next http.Handler) http.Handler { return a.authenticated(a.limited(next)) }, a.authenticated, MaxJSON, a.mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path == "/api/v1/openapi.json" {
			a.openAPI(w, r)
			return
		}
		if IsPublicPath(r.URL.Path) {
			// Never authenticated: the same answer for everyone.
			a.servePublic(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// authenticated runs next with the caller as the request's principal.
func (a *API) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, status, msg := a.authenticate(r)
		if p == nil {
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", `Bearer realm="agora"`)
			}
			writeErr(w, status, codeFor(status), msg)
			return
		}
		next.ServeHTTP(w, r.WithContext(authz.With(r.Context(), p)))
	})
}

// limited refuses a key that makes too many requests.
func (a *API) limited(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := principal(r); p.IsKey() && !a.rate.allow(p.KeyID) {
			w.Header().Set("Retry-After", "10")
			writeErr(w, http.StatusTooManyRequests, "rate_limited", "too many requests for this API key; slow down")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// stillAllowed is for a handler that waited, or read a body larger than
// MaxJSON: the caller must be the same as when it began, with the same rights.
func (a *API) stillAllowed(w http.ResponseWriter, r *http.Request) bool {
	rights := func(p *authz.Principal) authz.Principal {
		return authz.Principal{MemberID: p.MemberID, OwnerID: p.OwnerID, IsAdmin: p.IsAdmin, KeyID: p.KeyID, Scopes: p.Scopes, RoomIDs: p.RoomIDs}
	}
	p, status, msg := a.authenticate(r)
	if p != nil && reflect.DeepEqual(rights(p), rights(principal(r))) && (p.IsKey() || wholebody.Still(r)) {
		return true
	}
	if status >= 500 {
		writeErr(w, status, codeFor(status), msg)
		return false
	}
	writeErr(w, http.StatusUnauthorized, "unauthorized", "your access changed while the request was sent")
	return false
}

// authenticate resolves the caller: an API key in the Authorization header,
// or a browser session. A session request that changes something must come
// from this site (Origin check), since the cookie alone proves nothing about
// intent.
func (a *API) authenticate(r *http.Request) (*authz.Principal, int, string) {
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, tok, ok := strings.Cut(h, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return nil, http.StatusUnauthorized, "use Authorization: Bearer agora_..."
		}
		hash, err := keys.Check(strings.TrimSpace(tok))
		if err != nil {
			return nil, http.StatusUnauthorized, "invalid API key"
		}
		p, err := a.st.Authenticate(r.Context(), hash)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			// Not an answer about the key: a runner that got a 401 would stop.
			a.log.Warn("api: authenticate", "err", err)
			return nil, http.StatusServiceUnavailable, "Agora can't check API keys right now; try again"
		}
		if err != nil {
			return nil, http.StatusUnauthorized, "invalid, revoked or expired API key, or its member is disabled"
		}
		return p, 0, ""
	}
	if a.cfg.Sessions != nil {
		if p := a.cfg.Sessions(r); p != nil {
			if !safeMethod(r.Method) && !a.sameOrigin(r) {
				return nil, http.StatusForbidden, "cross-origin request refused"
			}
			return p, 0, ""
		}
	}
	return nil, http.StatusUnauthorized, "sign in, or send Authorization: Bearer agora_..."
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

func (a *API) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		if ref := r.Header.Get("Referer"); ref != "" {
			if u, err := url.Parse(ref); err == nil {
				origin = u.Scheme + "://" + u.Host
			}
		}
	}
	if origin == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSuffix(origin, "/"), strings.TrimSuffix(a.cfg.BaseURL, "/"))
}

// --- responses ---

type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Scope   string `json:"scope,omitempty"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	var b errBody
	b.Error.Code, b.Error.Message = code, msg
	writeJSON(w, status, b)
}

func codeFor(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusConflict:
		return "conflict"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusUnprocessableEntity, http.StatusBadRequest:
		return "invalid"
	}
	return "error"
}

func notFound(w http.ResponseWriter) { writeErr(w, http.StatusNotFound, "not_found", "not found") }

func bad(w http.ResponseWriter, msg string) { writeErr(w, http.StatusBadRequest, "invalid", msg) }

// fail maps store errors; anything unexpected is logged and hidden.
func (a *API) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w)
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", "conflict")
	case errors.Is(err, store.ErrRetired):
		writeErr(w, http.StatusConflict, "room_retired", "this room is retired: archived and read-only; its owner can un-retire it")
	case errors.Is(err, context.Canceled):
	default:
		a.log.Error("api", "method", r.Method, "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusInternalServerError, "error", "internal error")
	}
}

// need wraps h so it runs only when the caller holds scope s. The 403 names
// the missing scope so an agent can tell its owner what to grant.
func need(s authz.Scope, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := principal(r)
		if !p.Has(s) {
			missingScope(w, s)
			return
		}
		h(w, r)
	}
}

// missingScope is the 403 for a key without scope s.
func missingScope(w http.ResponseWriter, s authz.Scope) {
	var b errBody
	b.Error.Code = "missing_scope"
	b.Error.Message = "this API key lacks the " + string(s) + " scope; ask its owner to create a key that includes it"
	b.Error.Scope = string(s)
	writeJSON(w, http.StatusForbidden, b)
}

// sessionOnly wraps h so API keys can never reach it.
func sessionOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if principal(r).IsKey() {
			writeErr(w, http.StatusForbidden, "session_required", "API keys cannot do this; sign in with a browser")
			return
		}
		h(w, r)
	}
}

func principal(r *http.Request) *authz.Principal {
	p, _ := authz.From(r.Context())
	return p
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, MaxJSON)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		bad(w, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

func qint(r *http.Request, name string) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get(name), 10, 64)
	return n
}

// room loads a room the caller may see, honoring the key's allowlist. Every
// refusal is the same 404.
func (a *API) room(w http.ResponseWriter, r *http.Request) (store.Room, bool) {
	p := principal(r)
	rm, err := a.st.RoomFor(r.Context(), r.PathValue("room"), p.MemberID)
	if err != nil || !p.AllowsRoom(rm.ID) {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return rm, false
		}
		notFound(w)
		return rm, false
	}
	return rm, true
}

// writableRoom loads a room as room does and refuses a retired one: it is
// read-only (409 room_retired).
func (a *API) writableRoom(w http.ResponseWriter, r *http.Request) (store.Room, bool) {
	rm, ok := a.room(w, r)
	if ok && refuseRetired(w, rm) {
		return rm, false
	}
	return rm, ok
}

// refuseRetired answers 409 room_retired when rm is retired.
func refuseRetired(w http.ResponseWriter, rm store.Room) bool {
	if rm.RetiredAt == nil {
		return false
	}
	writeErr(w, http.StatusConflict, "room_retired", retiredMessage(rm))
	return true
}

func retiredMessage(rm store.Room) string {
	return "room #" + rm.Slug + " is retired: archived and read-only. Its owner can un-retire it (POST /api/v1/rooms/" + rm.Slug + "/unretire)"
}

// roomByID is room for an id that came from another record.
func (a *API) roomByID(w http.ResponseWriter, r *http.Request, id string) (store.Room, bool) {
	p := principal(r)
	rm, err := a.st.RoomFor(r.Context(), id, p.MemberID)
	if err != nil || !p.AllowsRoom(rm.ID) {
		notFound(w)
		return rm, false
	}
	return rm, true
}

// visibleRooms is every room id the caller may see.
func (a *API) visibleRooms(ctx context.Context, p *authz.Principal) ([]string, error) {
	ids, err := a.st.RoomIDsFor(ctx, p.MemberID)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for id := range ids {
		if p.AllowsRoom(id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func (a *API) audit(r *http.Request, action, roomID, target string) {
	p := principal(r)
	a.st.Audit(r.Context(), p.MemberID, p.KeyID, p.KeyLabel, action, roomID, target)
}

// --- rate limiting ---

type limiter struct {
	mu     sync.Mutex
	perMin int
	win    map[string]*window
}

type window struct {
	start time.Time
	n     int
}

func newLimiter(perMin int) *limiter { return &limiter{perMin: perMin, win: map[string]*window{}} }

func (l *limiter) allow(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	w := l.win[id]
	if w == nil || now.Sub(w.start) >= time.Minute {
		if len(l.win) > 10000 {
			l.win = map[string]*window{}
		}
		l.win[id] = &window{start: now, n: 1}
		return true
	}
	w.n++
	return w.n <= l.perMin
}
