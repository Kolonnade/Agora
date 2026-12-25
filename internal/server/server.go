// Package server assembles Agora: storage, sign-in, the API, the stream, MCP,
// the web UI and the background workers.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Kolonnade/Poikile/bucket"
	pstore "github.com/Kolonnade/Poikile/store"
	"github.com/Kolonnade/Poikile/store/fs"
	s3store "github.com/Kolonnade/Poikile/store/s3"
	"github.com/Kolonnade/Portiko/provider"
	"github.com/Kolonnade/Portiko/rp"
	"github.com/Kolonnade/Portiko/rp/session/pgstore"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/archive"
	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/config"
	"github.com/Kolonnade/Agora/internal/digest"
	"github.com/Kolonnade/Agora/internal/discovery"
	"github.com/Kolonnade/Agora/internal/earshot"
	"github.com/Kolonnade/Agora/internal/idp"
	"github.com/Kolonnade/Agora/internal/imagework"
	"github.com/Kolonnade/Agora/internal/mail"
	"github.com/Kolonnade/Agora/internal/mcp"
	"github.com/Kolonnade/Agora/internal/mouthpiece"
	"github.com/Kolonnade/Agora/internal/push"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/stream"
	"github.com/Kolonnade/Agora/internal/system1"
	"github.com/Kolonnade/Agora/internal/updates"
	"github.com/Kolonnade/Agora/internal/web"
	"github.com/Kolonnade/Agora/skills"
)

// Version is set at build time with -ldflags "-X .../server.Version=...".
var Version = "dev"

// Server is a running Agora.
type Server struct {
	Cfg    *config.Config
	Log    *slog.Logger
	Store  *store.Store
	Assets *assets.Service
	API    *api.API
	Hub    *stream.Hub
	RP     *rp.Client
	// IdP is the embedded identity provider (PORTIKO_EMBEDDED=1), else nil.
	IdP     *provider.Provider
	Handler http.Handler
	// System1 routes unmentioned messages to agents; nil when SYSTEM1_URL
	// is unset.
	System1 *system1.Service
	// Lulls wakes teams' lead agents when their rooms go quiet with tasks
	// waiting (System 1 decides when it is on).
	Lulls *system1.Lulls
	// Archives builds rooms' zip archives and deletes them when they
	// expire (0033).
	Archives *archive.Builder
	// Push sends Web Push notifications; nil when VAPID keys are unset.
	Push *push.Service
	// Digest sends the evening email (0029); nil without SMTP.
	Digest *digest.Service
	// Updates checks daily for a newer release (0204); nil when off.
	Updates *updates.Checker

	wake        chan struct{}
	archiveWake chan struct{}
}

// Provider builds the storage provider from config: the filesystem store for
// development, an S3-compatible endpoint with static keys (MinIO), or AWS
// with the default credential chain (or AWS_PROFILE).
func Provider(ctx context.Context, c *config.Config) (pstore.Provider, error) {
	switch {
	case c.StorageDir != "":
		// The fs store signs upload URLs, which Agora does not use, but it
		// requires a secret; derive one from the cookie key.
		return fs.New(c.StorageDir, fs.Options{Secret: c.CookieKey})
	case c.S3Endpoint != "":
		// A local S3-compatible server (MinIO) cannot apply every bucket
		// baseline step; Poikile skips only those it knows are unsupported.
		return s3store.FromStatic(c.S3Endpoint, c.S3AccessKey, c.S3SecretKey, s3store.Options{Region: c.S3Region, AllowUnsupported: true})
	default:
		opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(c.S3Region)}
		if c.AWSProfile != "" {
			opts = append(opts, awsconfig.WithSharedConfigProfile(c.AWSProfile))
		}
		cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
		if err != nil {
			return nil, fmt.Errorf("aws config: %w", err)
		}
		return s3store.New(awss3.NewFromConfig(cfg), s3store.Options{Region: aws.ToString(&cfg.Region)}), nil
	}
}

// New wires everything. pool must already be migrated.
func New(ctx context.Context, c *config.Config, pool *pgxpool.Pool, log *slog.Logger) (*Server, error) {
	st := store.New(pool)
	st.PushDelay, st.PushCooldown = c.Push.BatchDelay, c.Push.Cooldown
	st.FeedReadTTL = c.FeedReadTTL
	prov, err := Provider(ctx, c)
	if err != nil {
		return nil, err
	}
	tmpl := bucket.Baseline(c.BaseURL)
	tmpl.LogBucket = c.LogBucket
	as := &assets.Service{Provider: prov, Template: tmpl, Prefix: c.BucketPrefix, Images: imagework.Variants(), TempDir: os.TempDir()}

	sessions, err := pgstore.New(pgstore.Config{Pool: pool, Key: c.SessionKey})
	if err != nil {
		return nil, err
	}
	if err := sessions.Migrate(ctx); err != nil {
		return nil, fmt.Errorf("session store: %w", err)
	}

	s := &Server{Cfg: c, Log: log, Store: st, Assets: as, wake: make(chan struct{}, 1), archiveWake: make(chan struct{}, 1)}
	s.Archives = &archive.Builder{Store: st, Assets: as, Log: log, BaseURL: c.BaseURL,
		Retention: c.RoomArchiveKeep, MaxBytes: c.RoomArchiveMaxBytes, TempDir: os.TempDir()}

	// An embedded provider is reached in-process, so sign-in works before (and
	// without) the public URL routing back to this process.
	var rpHTTP *http.Client
	if c.Embedded != nil {
		if s.IdP, err = idp.Start(ctx, c, pool, log, s.registrationPolicy()); err != nil {
			return nil, err
		}
		rpHTTP = idp.Loopback(c.Issuer, s.IdP.Handler())
	}

	rpc, err := rp.New(ctx, rp.Config{
		Issuer: c.Issuer, ClientID: c.ClientID, ClientSecret: c.ClientSecret,
		HTTPClient:  rpHTTP,
		RedirectURL: c.BaseURL + "/auth/callback",
		Sessions:    sessions,
		Scopes:      []string{"profile", "email"},
		Insecure:    c.Insecure,
		CookieKey:   c.CookieKey,
		// Records the member, admitting a new one only through an invite
		// when sign-up is invite-only (signup.go).
		OnSignIn: s.onSignIn,
	})
	if err != nil {
		return nil, err
	}
	s.RP = rpc

	hub, err := stream.New(st, log)
	if err != nil {
		return nil, err
	}
	hub.Origins = []string{hostOf(c.BaseURL)}
	hub.Recheck = s.recheck
	hub.Build = Version
	s.Hub = hub

	if c.System1URL != "" {
		cl := system1.NewFailover(system1.SplitList(c.System1URL), system1.SplitKeys(c.System1Key), c.System1InFlight)
		for _, one := range cl {
			one.Timeout = c.System1Timeout
		}
		s.System1 = &system1.Service{
			Store: st, Log: log, Limits: store.DefaultLimits, Burst: c.System1Burst,
			Router: &system1.Router{Ask: cl, Settings: system1.Settings{
				Threshold: c.System1Threshold, FollowThreshold: c.System1FollowThresh, FitMin: c.System1FitMin,
				Margin: c.System1Margin, FanMin: c.System1FanMin, GroupMin: c.System1GroupMin, MaxResponders: c.System1MaxResponders, FollowMargin: c.System1FollowMargin,
			}},
		}
		for _, one := range cl {
			hctx, cancel := context.WithTimeout(ctx, c.System1Timeout)
			if err := one.Health(hctx); err != nil {
				log.Warn("system1: laya-server not reachable yet; it is skipped until it is", "url", one.URL, "err", err)
			} else {
				log.Info("system1 routing on", "url", one.URL)
			}
			cancel()
		}
	}

	// Context selection asks one question per earlier message, so it has
	// its own clients: a longer timeout, and a slow selection never puts
	// routing's clients into their back-off.
	var selectContext func(context.Context, store.Message, []store.Message, bool) ([]bool, error)
	if c.System1URL != "" && c.System1Context {
		cl := system1.NewFailover(system1.SplitList(c.System1URL), system1.SplitKeys(c.System1Key), 2)
		for _, one := range cl {
			one.Timeout = c.System1CtxLimit
		}
		sel := &system1.ContextSelector{Ask: cl, Timeout: c.System1CtxLimit, Log: log}
		selectContext = sel.Select
		log.Info("system1 context selection on", "window", c.ContextWindow, "fallback", c.ContextRecent)
	}

	s.Lulls = &system1.Lulls{Store: st, Log: log, Limits: store.DefaultLimits}
	// Laya decides unclear run ends (0060); nil (System 1 off) wakes the lead.
	var runEndAsk system1.Asker
	if s.System1 != nil {
		s.Lulls.Ask, s.Lulls.Guard = s.System1.Router.Ask, s.System1.GuardPost
		runEndAsk = s.System1.Router.Ask
	}

	var onCleared func(string)
	if c.Push.On() {
		st.PushKick = make(chan struct{}, 1)
		s.Push = &push.Service{Store: st, Log: log, BaseURL: c.BaseURL, Kick: st.PushKick, Keys: c.Push.Keys}
		onCleared = func(memberID string) {
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				s.Push.Cleared(ctx, memberID)
			}()
		}
		log.Info("web push on", "batch_delay", c.Push.BatchDelay, "cooldown", c.Push.Cooldown)
	}

	// The evening email (0029) uses the built-in sign-in's SMTP server. The
	// unsubscribe key is always set, so links in mail already sent keep
	// working if SMTP is later turned off.
	digestKey := digest.UnsubscribeKey(c.CookieKey)
	if e := c.Embedded; e != nil && e.SMTPHost != "" {
		s.Digest = &digest.Service{Store: st, Log: log, BaseURL: c.BaseURL, Key: digestKey,
			Mailer: &mail.SMTP{Host: e.SMTPHost, Port: e.SMTPPort, Username: e.SMTPUsername, Password: e.SMTPPassword,
				From: e.EmailFrom, SkipDomains: e.TestMailDomains, Log: log}}
		log.Info("evening email on", "smtp", e.SMTPHost)
	}

	var transcriber api.Transcriber
	if c.EarshotURL != "" {
		transcriber = earshot.New(system1.SplitList(c.EarshotURL), system1.SplitKeys(c.EarshotKey))
		log.Info("voice messages on", "earshot", len(system1.SplitList(c.EarshotURL)))
	}
	var speaker api.Speaker
	if c.MouthpieceURL != "" {
		speaker = mouthpiece.New(system1.SplitList(c.MouthpieceURL), system1.SplitKeys(c.MouthpieceKey))
		log.Info("reading aloud on", "mouthpiece", len(system1.SplitList(c.MouthpieceURL)))
	}
	s.API = api.New(api.Config{
		Store: st, Assets: as, Log: log, BaseURL: c.BaseURL,
		Transcriber: transcriber, TranscribeTimeout: c.EarshotTimeout, Speaker: speaker,
		MaxFileBytes: c.MaxFileBytes, RoomBudget: c.RoomBudget, DailyUpload: c.DailyUpload,
		Sessions:        s.sessionPrincipal,
		OnRoomDeleted:   s.Wake,
		OnArchive:       s.WakeArchives,
		RoomDeleteAfter: c.RoomDeleteAfter,
		Wait:            hub.Wait,
		ClaimWake:       hub.Claims.Chan,
		Posted:          s.System1.Posted,
		Guard:           s.System1.GuardPost,
		Routes:          s.System1.Routes,
		SelectContext:   selectContext,
		RunEndAsk:       runEndAsk,
		ContextWindow:   c.ContextWindow,
		ContextRecent:   c.ContextRecent,
		ContextDays:     c.ContextDays,

		AllowSharedAgents: c.AllowSharedAgents,
		Invites:           s.inviteSettings(),
		PushKey:           c.Push.PublicKey,
		OnCleared:         onCleared,
		TrustedProxies:    trustedProxies(c),
		ArtifactMaxFiles:  c.ArtifactMaxFiles,
		ArtifactMaxBytes:  c.ArtifactMaxBytes,
		ArtifactKey:       api.ArtifactContentKey(c.CookieKey),

		ArtifactDeleteAfter: c.ArtifactDeleteAfter,
		OnArtifactDeleted:   s.Wake,
		OpenRouterURL:       c.OpenRouterURL,
	})
	s.API.SetStream(hub.Handler())

	mcp.GuideBaseURL = c.BaseURL
	mcpSrv := mcp.New(s.API, Version)
	disc := &discovery.Handler{BaseURL: c.BaseURL}
	for _, r := range api.Routes {
		disc.Routes = append(disc.Routes, discovery.Route{Method: r.Method, Path: r.Path, Scope: string(r.Scope), Summary: r.Summary, Session: r.Session})
	}
	for _, t := range mcp.Tools() {
		disc.Tools = append(disc.Tools, discovery.Tool{Name: t.Name, Description: t.Summary})
	}
	for _, r := range api.PublicRoutes {
		disc.PublicRoutes = append(disc.PublicRoutes, discovery.Route{Method: r.Method, Path: r.Path, Summary: r.Summary})
	}
	for _, t := range mcp.PublicTools() {
		disc.PublicTools = append(disc.PublicTools, discovery.Tool{Name: t.Name, Description: t.Summary})
	}

	if c.UpdateCheck {
		s.Updates = &updates.Checker{Store: st, Log: log, Version: Version}
		log.Info("update check on: asks once a day, sending this version; UPDATE_CHECK=off stops it", "url", updates.DefaultURL)
	}

	home, _ := os.UserHomeDir()
	setupCmd := setupCommand(os.Args[0], home, runtime.GOOS)
	var links web.SignUp
	if c.NoMail() {
		links = s.IdP
		if has, err := st.HasMembers(ctx); err != nil {
			return nil, err
		} else if !has {
			log.Warn("no accounts yet: run this command on this computer for the link that creates the first one, the admin", "command", setupCmd)
		}
	}
	if waiting, err := s.waitingForAdmin(ctx); err != nil {
		return nil, err
	} else if waiting && c.InviteOnly() {
		log.Warn("no accounts yet: only the addresses in ADMIN_EMAILS can create the first one", "addresses", len(c.Invites.AdminEmails))
	}
	ui, err := web.New(web.Config{SignUp: links, SetupCommand: setupCmd, Store: st, API: s.API, RP: rpc, BaseURL: c.BaseURL, Log: log, Version: Version, Insecure: c.Insecure,
		AllowSharedAgents: c.AllowSharedAgents, DownloadsDir: c.DownloadsDir, RunQueueTTL: c.RunQueueTTL, ArchiveKeep: c.RoomArchiveKeep,
		Invites: s.inviteSettings(), InviteOnly: c.InviteOnly(), PushKey: c.Push.PublicKey,
		EmailOn: s.Digest != nil, DigestKey: digestKey, Voice: transcriber != nil, Speech: speaker != nil, Update: s.Updates.Available})
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	apiH := s.API.Handler()
	sessionAPI := rpc.RequireUserAPI(apiH)
	mux.Handle("/api/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A bearer key, the public OpenAPI document or the public API
		// (0019, which never looks at credentials) skips the session
		// middleware; everything else needs a signed-in browser.
		if r.Header.Get("Authorization") != "" || r.URL.Path == "/api/v1/openapi.json" || api.IsPublicPath(r.URL.Path) {
			apiH.ServeHTTP(w, r)
			return
		}
		sessionAPI.ServeHTTP(w, r)
	}))
	mux.Handle("/mcp", mcpSrv.Handler())
	mux.Handle("/mcp/public", mcp.NewPublic(s.API, Version).Handler())
	if s.IdP != nil {
		// Mounted unmodified: the provider strips its own prefix and 404s
		// anything outside it (Portiko docs/path-prefix.md).
		mux.Handle(config.IssuerPath+"/", s.IdP.Handler())
	}
	mux.Handle("GET /auth/login", rpc.LoginHandler())
	mux.Handle("GET /auth/callback", rpc.CallbackHandler())
	mux.Handle("POST /auth/logout", rpc.EndSessionHandler("/"))
	mux.Handle("POST /auth/backchannel-logout", rpc.BackchannelLogoutHandler())
	mux.Handle("POST /auth/events", rpc.EventsHandler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok " + Version + "\n"))
	})
	disc.Register(mux)
	// The Agora skill (0056), public and embedded, so it matches this build.
	mux.Handle("GET /skills/", skills.Handler(Version))
	ui.Register(mux)

	s.Handler = securityHeaders(c.Insecure, originOf(c.Issuer), wsOrigin(c.BaseURL), s.IdP != nil, mux)
	return s, nil
}

// trustedProxies are the reverse proxies whose X-Forwarded-For the public
// API's per-address rate limit believes: the identity provider's
// (PORTIKO_TRUSTED_PROXIES), else loopback.
func trustedProxies(c *config.Config) []netip.Prefix {
	if c.Embedded != nil && len(c.Embedded.TrustedProxies) > 0 {
		return c.Embedded.TrustedProxies
	}
	return nil
}

func originOf(u string) string {
	if p, err := url.Parse(u); err == nil && p.Host != "" {
		return p.Scheme + "://" + p.Host
	}
	return ""
}

func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return u
}

// sessionPrincipal turns the rp session on the request into a principal.
// Disabled members are refused here, so disabling someone ends their browser
// access at the next request as well as their keys'.
func (s *Server) sessionPrincipal(r *http.Request) *authz.Principal {
	sess, ok := rp.SessionFrom(r.Context())
	if !ok {
		return nil
	}
	m, err := s.Store.MemberBySubject(r.Context(), sess.Subject)
	if err != nil || m.Status != "active" {
		return nil
	}
	return &authz.Principal{MemberID: m.ID, Handle: m.Handle, Name: m.Name, IsAdmin: m.IsAdmin}
}

func (s *Server) recheck(ctx context.Context, p *authz.Principal) bool {
	m, err := s.Store.MemberByID(ctx, p.MemberID)
	if err != nil || m.Status != "active" {
		return false
	}
	if m.OwnerID != "" {
		// An agent stops with its owner, as for every request (0227).
		if o, err := s.Store.MemberByID(ctx, m.OwnerID); err != nil || o.Status != "active" {
			return false
		}
	}
	if !p.IsKey() {
		return true
	}
	ks, err := s.Store.ListKeys(ctx, p.MemberID)
	if err != nil {
		return true // fail open on a transient error; the next check catches it
	}
	for _, k := range ks {
		if k.ID == p.KeyID {
			return k.RevokedAt == nil && (k.ExpiresAt == nil || k.ExpiresAt.After(time.Now()))
		}
	}
	return false
}

// Wake nudges the room deletion worker.
func (s *Server) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// WakeArchives nudges the room archive builder.
func (s *Server) WakeArchives() {
	select {
	case s.archiveWake <- struct{}{}:
	default:
	}
}

// archiveWorker builds room archives as they are asked for (and any left
// part way by a restart), checking every minute too.
func (s *Server) archiveWorker(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		s.Archives.BuildPending(ctx, time.Now)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.archiveWake:
		}
	}
}

// Run starts the stream listener and the workers, until ctx ends.
func (s *Server) Run(ctx context.Context) {
	go s.Hub.Run(ctx)
	go s.deletionWorker(ctx)
	if s.Archives != nil {
		go s.archiveWorker(ctx)
	}
	if s.IdP != nil {
		go s.IdP.Sweep(ctx)
	}
	if s.Cfg != nil && s.Cfg.RunQueueTTL > 0 {
		go s.runExpiryWorker(ctx, s.Cfg.RunQueueTTL)
	}
	if s.Lulls != nil && s.Cfg != nil && s.Cfg.LullEvery > 0 {
		go s.Lulls.Run(ctx, s.Cfg.LullEvery)
	}
	if s.Push != nil {
		go s.Push.Run(ctx, s.Cfg.Push.PollEvery)
	}
	if s.Digest != nil {
		go s.Digest.Run(ctx, digest.DefaultEvery)
	}
	if s.Updates != nil {
		go s.Updates.Run(ctx)
	}
}

// runExpiryWorker fails runs that have waited longer than ttl for a runner
// that is not online, so a mention of an offline agent does not stay
// "queued" forever.
func (s *Server) runExpiryWorker(ctx context.Context, ttl time.Duration) {
	every := min(time.Minute, max(ttl/4, 5*time.Second))
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s.ExpireRuns(ctx, ttl)
	}
}

// ExpireRuns runs one pass of run expiry and settled status entry cleanup.
func (s *Server) ExpireRuns(ctx context.Context, ttl time.Duration) {
	n, err := s.Store.ExpireQueuedRuns(ctx, ttl)
	if err != nil {
		s.Log.Error("expire queued runs", "err", err)
		return
	}
	if n > 0 {
		s.Log.Info("expired queued runs with no runner online", "runs", n, "ttl", ttl)
	}
	if _, err := s.Store.PruneStatusEntries(ctx); err != nil {
		s.Log.Warn("prune status entries", "err", err)
	}
}

// deletionWorker finishes room deletions: every object of every asset (cache
// evicted first), then the bucket, then the rows. It is idempotent, so a
// restart resumes where it left off. Each pass also retires finished work
// rooms (RetireRooms), reminds owners a day before their rooms are deleted
// (RemindDeletions) and begins the deletion of rooms past their delete_at
// (BeginDueDeletions, 0032), deletes artifacts past theirs (DeleteArtifacts,
// 0077), deletes room archives that have expired
// (0033), and clears team instructions past their expiry (0048).
func (s *Server) deletionWorker(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		s.RetireRooms(ctx, time.Now())
		s.RemindDeletions(ctx, time.Now())
		s.BeginDueDeletions(ctx, time.Now())
		s.DeleteRooms(ctx)
		s.DeleteArtifacts(ctx, time.Now())
		if s.Archives != nil {
			s.Archives.Expire(ctx, time.Now())
		}
		s.sweepPending(ctx)
		if s.API != nil {
			// Team instructions past their expiry (0048).
			s.API.ExpireTeamInstructions(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

// DeleteRooms runs one pass of room deletion.
func (s *Server) DeleteRooms(ctx context.Context) {
	rooms, err := s.Store.RoomsDeleting(ctx)
	if err != nil {
		s.Log.Error("rooms deleting", "err", err)
		return
	}
	for _, rm := range rooms {
		if err := s.deleteRoom(ctx, rm); err != nil {
			s.Log.Error("delete room", "room", rm.ID, "bucket", rm.Bucket, "err", err)
			continue
		}
		s.Store.Audit(ctx, rm.OwnerID, "", store.DeletionLabel, "room.deleted", rm.ID, rm.Slug)
		s.Log.Info("room deleted", "room", rm.Slug, "id", rm.ID, "bucket", rm.Bucket)
	}
}

func (s *Server) deleteRoom(ctx context.Context, rm store.DeletingRoom) error {
	list, err := s.Store.AllAssets(ctx, rm.ID)
	if err != nil {
		return err
	}
	for _, a := range list {
		if err := s.Assets.Delete(ctx, rm.Bucket, a); err != nil {
			return fmt.Errorf("asset %s: %w", a.ID, err)
		}
		if err := s.Store.DropAssetRow(ctx, a.ID); err != nil {
			return err
		}
	}
	if err := s.Assets.DeleteBucket(ctx, rm.Bucket); err != nil {
		return fmt.Errorf("bucket: %w", err)
	}
	return s.Store.FinishRoomDeletion(ctx, rm.ID)
}

// sweepPending removes uploads that were started and never finished.
func (s *Server) sweepPending(ctx context.Context) {
	list, err := s.Store.StalePending(ctx, 24*time.Hour)
	if err != nil {
		return
	}
	for _, a := range list {
		if rm, err := s.Store.RoomFor(ctx, a.RoomID, a.UploaderID); err == nil {
			_ = s.Assets.Delete(ctx, rm.Bucket, a)
		}
		_, _ = s.Store.DeleteAsset(ctx, a.ID)
	}
}

// wsOrigin is the WebSocket origin of the site. Safari before 15.4 does not
// count ws:/wss: as 'self' in connect-src, so the stream needs it named.
func wsOrigin(base string) string {
	o := originOf(base)
	if strings.HasPrefix(o, "https://") {
		return "wss://" + strings.TrimPrefix(o, "https://")
	}
	if strings.HasPrefix(o, "http://") {
		return "ws://" + strings.TrimPrefix(o, "http://")
	}
	return ""
}

// securityHeaders sets the headers every response gets.
//
// The embedded identity provider's pages under /id use inline scripts and
// styles, so they get only the framing and base restrictions; Portiko serves
// them without a policy of its own when it runs alone.
//
// Artifact content under /ac/ (0075) sets its own: a sandbox policy that
// lets Agora's /a/{id} page frame it, and no Referer. Its handler always
// sets them, so nothing here is applied that it would have to undo.
func securityHeaders(insecure bool, issuer, ws string, embedded bool, next http.Handler) http.Handler {
	// Sign-out may redirect a form post on to the identity provider.
	idCSP := "frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
	csp := "default-src 'self'; img-src 'self' data:; media-src 'self' blob:; style-src 'self'; script-src 'self'; connect-src 'self' " + ws + "; frame-ancestors 'none'; base-uri 'none'; form-action 'self' " + issuer
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if !insecure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if api.IsArtifactContentPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		switch {
		case h.Get("Content-Security-Policy") != "" || strings.HasPrefix(r.URL.Path, "/api/v1/assets/"):
		case embedded && (r.URL.Path == config.IssuerPath || strings.HasPrefix(r.URL.Path, config.IssuerPath+"/")):
			h.Set("Content-Security-Policy", idCSP)
		default:
			h.Set("Content-Security-Policy", csp)
		}
		next.ServeHTTP(w, r)
	})
}
