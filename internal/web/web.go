// Package web is the browser UI: server-rendered pages plus a little JS.
//
// Pages are html/template files from web/templates, rendered on the server so
// everything works without JavaScript and in Safari 12. web/static/js/agora.js
// adds live updates, the upload composer and small conveniences on top.
//
// Reads come straight from the store. Every change goes through the REST API
// in-process (see apiCall), so validation, events, mentions and auditing stay
// in one place: the web UI is just another client of /api/v1.
package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	_ "time/tzdata" // viewers' time zones, on hosts without zoneinfo

	"github.com/Kolonnade/Portiko/rp"
	"github.com/Kolonnade/Portiko/rp/session"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/docsite"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/wholebody"
	webroot "github.com/Kolonnade/Agora/web"
	kampanile "github.com/Kolonnade/Kampanile/web"
)

// Config wires the UI.
type Config struct {
	Store    *store.Store
	API      *api.API
	RP       *rp.Client
	BaseURL  string
	Log      *slog.Logger
	Version  string
	Insecure bool
	// AllowSharedAgents shows the "shared" setting on the agent form.
	AllowSharedAgents bool
	// ArchiveKeep is how long a room's zip archive is kept (0033;
	// ROOM_ARCHIVE_HOURS), for the settings page's text.
	ArchiveKeep time.Duration
	// DownloadsDir holds the kolo binaries served at /downloads/.
	DownloadsDir string
	// RunQueueTTL is how long a run waits for an offline runner, for the
	// runners page to say so (0: forever).
	RunQueueTTL time.Duration
	// Invites bounds sign-up invites; InviteOnly says new accounts need one.
	Invites    api.InviteSettings
	InviteOnly bool
	// SignUp is set when this Agora sends no email.
	SignUp SignUp
	// SetupCommand is how to run agora setup-link here (0208).
	SetupCommand string
	// PushKey is the VAPID public key when Web Push is on (0028).
	PushKey string
	// EmailOn says the server sends the evening email (0029: SMTP is set);
	// DigestKey checks its unsubscribe links.
	EmailOn   bool
	DigestKey []byte
	// Voice shows the composer's microphone button (EARSHOT_URL, 0120).
	Voice bool
	// Speech shows Listen on messages (MOUTHPIECE_URL, 0272).
	Speech bool
	// Update returns a newer release and its notes, "" for none (0204).
	Update func() (version, notesURL string)
}

// UI serves pages.
type UI struct {
	cfg     Config
	st      *store.Store
	log     *slog.Logger
	pages   map[string]*template.Template
	icons   map[string]template.HTML
	static  fs.FS
	staticV string // fingerprint of every static file, for cache busting
	host    string

	sums sumCache // SHA-256 of the kolo downloads

	docs *docsite.Site // the documentation, rendered at start (docs.go)

	// member overrides the Portiko session lookup; tests set it.
	member func(r *http.Request) (store.Member, bool)
}

// pageFiles are the templates under web/templates that are full pages. Each
// is parsed together with layout.html.
var pageFiles = []string{"landing", "error", "rooms_new", "room", "tasks", "pins", "git", "room_settings", "invite", "keys", "activity", "admin_members", "agents", "agents_activity", "agent", "runners", "profile", "join", "setup", "invites", "connect", "teams", "team", "search", "jump", "unsubscribe", "notifications", "welcome", "docs", "artifact", "artifacts", "floors", "floors_new", "setup_agent"}

// New parses the templates and fingerprints the static files.
func New(cfg Config) (*UI, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	u := &UI{cfg: cfg, st: cfg.Store, log: cfg.Log, pages: map[string]*template.Template{}, icons: map[string]template.HTML{}}
	if p, err := url.Parse(cfg.BaseURL); err == nil {
		u.host = p.Host
	}

	static, err := fs.Sub(webroot.Files, "static")
	if err != nil {
		return nil, err
	}
	u.static = static
	if err := u.loadIcons(); err != nil {
		return nil, err
	}
	if u.staticV, err = fingerprint(static); err != nil {
		return nil, err
	}
	if u.docs, err = docsite.Build(cfg.BaseURL); err != nil {
		return nil, err
	}

	funcs := template.FuncMap{
		"icon":    u.icon,
		"voiceOn": func() bool { return u.cfg.Voice },
		// build is the running version, on every page as
		// <meta name="agora-build">, for the stale-tab check (0080).
		"build":  func() string { return u.cfg.Version },
		"asset":  func(p string) string { return "/static/" + p + "?v=" + u.staticV },
		"plural": plural,
		"size":   humanSize,
		"join":   strings.Join,
		"int64":  func(n int) int64 { return int64(n) },
		"firstNameOf": func(m *store.Member) string {
			if m == nil || m.Name == "" {
				return "You"
			}
			return firstName(m.Name)
		},
		"initialsOf": func(m *store.Member) string {
			if m == nil {
				return ""
			}
			return initials(m.Name, m.Handle)
		},
		// short is a UUID as its short id for links (0092).
		"short": shortid.Of,
		"pathEscape": func(s string) string {
			return url.PathEscape(s)
		},
		"avatarURL": func(m *store.Member) string {
			if m == nil {
				return ""
			}
			return localAvatar(m.Avatar)
		},
		// av builds the data for the "avatar" template.
		"av": func(src, initials string, agent bool, size string) avatarView {
			return avatarView{URL: src, Initials: initials, Agent: agent, Size: size}
		},
	}
	layout, err := fs.ReadFile(webroot.Files, "templates/layout.html")
	if err != nil {
		return nil, err
	}
	base, err := template.New("layout").Funcs(funcs).Parse(string(layout))
	if err != nil {
		return nil, fmt.Errorf("web: layout.html: %w", err)
	}
	for _, name := range pageFiles {
		src, err := fs.ReadFile(webroot.Files, "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		t, err := template.Must(base.Clone()).Parse(string(src))
		if err != nil {
			return nil, fmt.Errorf("web: %s.html: %w", name, err)
		}
		u.pages[name] = t
	}
	return u, nil
}

var svgInner = regexp.MustCompile(`(?s)^<svg[^>]*>(.*)</svg>\s*$`)

// loadIcons reads every icon once. Icons are inlined so they take the text
// color; old Safari handles external sprites poorly.
func (u *UI) loadIcons() error {
	entries, err := fs.ReadDir(u.static, "icons")
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".svg") {
			continue
		}
		b, err := fs.ReadFile(u.static, "icons/"+e.Name())
		if err != nil {
			return err
		}
		m := svgInner.FindSubmatch(bytes.TrimSpace(b))
		if m == nil {
			return fmt.Errorf("web: icon %s is not a single <svg>", e.Name())
		}
		name := strings.TrimSuffix(e.Name(), ".svg")
		u.icons[name] = template.HTML(`<svg class="icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">` + string(m[1]) + `</svg>`)
	}
	return nil
}

func (u *UI) icon(name string) template.HTML {
	if s, ok := u.icons[name]; ok {
		return s
	}
	return ""
}

func fingerprint(fsys fs.FS) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		h.Write([]byte(p))
		h.Write(b)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:12], err
}

// Register mounts the pages.
func (u *UI) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /static/{path...}", u.serveStatic)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/static/favicon.svg?v="+u.staticV, http.StatusMovedPermanently)
	})
	// Web Push (0028): the service worker must be served from the root to
	// control the whole site, and all three are public (browsers fetch the
	// manifest without cookies).
	mux.Handle("GET "+kampanile.ServiceWorkerPath, pushAssets)
	mux.Handle("GET "+kampanile.ScriptPath, pushAssets)
	mux.HandleFunc("GET /manifest.webmanifest", u.serveManifest)
	mux.HandleFunc("GET /{$}", u.root)
	// Artifact content (0075): the signed link in the path is the
	// authority, and every answer is sandboxed. A page load also needs its
	// viewer (0091): the frame's one-time ticket, or the viewer's session in
	// a tab, so the session is read when there is one (OptionalUser), never
	// required: a sandboxed frame sends none. Content lives under its
	// artifact, /a/{id}/c/{token}/{path} (0092); /ac/{token}/{path}, where
	// it was, still serves links already handed out.
	if u.cfg.API != nil {
		h := u.withSession(http.HandlerFunc(u.cfg.API.ArtifactContent))
		mux.Handle(api.ArtifactContentPrefix, h)
		mux.Handle("/a/{id}/c/", h)
	}
	// The evening email's unsubscribe link (0029, unsubscribe.go): no
	// session, the signed token is the authority.
	mux.HandleFunc("GET /unsubscribe/{token}", u.unsubscribePage)
	mux.HandleFunc("POST /unsubscribe/{token}", u.unsubscribe)

	get := func(pat string, h viewerHandler) { mux.Handle("GET "+pat, u.signedIn(h)) }
	post := func(pat string, h viewerHandler) { mux.Handle("POST "+pat, u.signedIn(u.sameOriginOnly(h))) }
	// An avatar's form is small enough for post, which would refuse a larger one
	// without saying what the limit is.
	postFiles := func(pat string, h viewerHandler) {
		mux.Handle("POST "+pat, u.signedInFiles(u.sameOriginOnly(h)))
	}

	get("/rooms/new", u.roomsNew)
	post("/rooms", u.createRoom)
	get("/sidebar", u.sidebarPartial)
	get("/search", u.searchPage)
	get("/search/suggest", u.searchSuggest)
	get("/jump", u.jumpPage)
	// Room floors (0099): the sidebar's filter and the /floors page.
	get("/floors", u.floorsPage)
	post("/floors", u.createFloorFromPageForm)
	get("/floors/new", u.floorsNewPage)
	post("/floors/new", u.createFloorForm)
	post("/floors/move", u.moveRoomForm)
	post("/floors/{id}/rename", u.renameFloorForm)
	post("/floors/{id}/remove", u.removeFloorForm)
	post("/floors/{id}/{dir}/reorder", u.reorderFloorForm)
	post("/floors/basement/{room}/restore", u.restoreBasementForm)
	post("/r/{room}/floor", u.roomFloorForm)
	// The pinned Account section's toggle (0100): a link that remembers
	// the state per device (a cookie, like the sidebar toggle's, 0092) and
	// comes back to the page it was pressed on.
	get("/settings/sidebar", u.settingsSidebar)
	get("/notifications", u.notificationsPage)
	get("/notifications/list", u.notificationsList)
	post("/notifications/read-all", u.readAllNotifications)

	get("/r/{room}", u.roomPage)
	get("/r/{room}/t/{id}", u.threadPage)
	// Short links to a message and a thread (0074): they follow the
	// message, so renaming its room does not break them.
	get("/m/{id}", u.messageLink)
	get("/t/{id}", u.threadLink)
	get("/r/{room}/m/{id}", u.messagePartial)
	get("/r/{room}/messages", u.messagesPartial)
	postFiles("/r/{room}/messages", u.postMessage)
	post("/r/{room}/m/{id}/continue", u.continueHeld)

	get("/r/{room}/tasks", u.tasksPage)
	post("/r/{room}/tasks", u.createTask)
	post("/r/{room}/tasks/{id}/claim", u.claimTask)
	post("/r/{room}/tasks/{id}/status", u.setTaskStatus)
	post("/r/{room}/tasks/{id}/worktree", u.moveTaskWorktree)

	get("/r/{room}/pins", u.pinsPage)
	post("/r/{room}/pins", u.createPin)
	post("/r/{room}/m/{id}/delete", u.deleteMessage)
	post("/r/{room}/pins/{id}", u.updatePin)
	post("/r/{room}/pins/{id}/remove", u.removePin)

	get("/r/{room}/git", u.gitPage)
	post("/r/{room}/git/refresh", u.refreshGit)
	post("/r/{room}/sessions/{id}/run", u.runSessionAction)
	post("/r/{room}/session-requests/{id}/approve", u.decideSessionRequest)
	post("/r/{room}/session-requests/{id}/deny", u.decideSessionRequest)

	post("/tasks/{id}/claim", u.claimTask)
	post("/tasks/{id}/status", u.setTaskStatus)
	post("/tasks/{id}/move", u.moveTask)

	get("/teams", u.teamsPage)
	post("/teams", u.createTeam)
	get("/teams/{team}", u.teamPage)
	post("/teams/{team}", u.updateTeam)
	post("/teams/{team}/tasks", u.createTeamTask)
	post("/teams/{team}/move", u.moveTeamTasks)
	post("/teams/{team}/lead", u.updateTeamLead)
	post("/teams/{team}/pm", u.updateTeamLead) // its path before 0069
	post("/teams/{team}/roster", u.createRoster)
	post("/teams/{team}/pipeline", u.updatePipeline)
	post("/teams/{team}/duties", u.updateDuties)
	post("/teams/{team}/instruction", u.setInstruction)
	post("/teams/{team}/instruction/clear", u.clearInstruction)
	post("/teams/{team}/instructors", u.setInstructors)
	post("/teams/{team}/members", u.addTeamMember)
	post("/teams/{team}/members/{member}/remove", u.removeTeamMember)
	post("/teams/{team}/delete", u.deleteTeam)
	post("/teams/{team}/lead-warning/dismiss", u.dismissLeadWarning)
	post("/teams/{team}/pm-warning/dismiss", u.dismissLeadWarning) // its path before 0069
	post("/r/{room}/team", u.roomTeam)

	// Artifacts (0075, artifacts.go; the list, 0078, artifact_list.go);
	// their content is under /ac/.
	// The web app views and shares them; publishing is for agents and the
	// API (0092). /a/{id} takes the short id or the UUID, and a public
	// artifact's page opens signed out too.
	get("/a", u.artifactList)
	mux.Handle("GET /a/{id}", u.withSession(http.HandlerFunc(u.artifactRoute)))
	mux.Handle("GET /a/{id}/full", u.withSession(http.HandlerFunc(u.artifactFull)))
	// Sharing them (0076), and making them public (0092).
	post("/a/{id}/access", u.shareArtifact)
	post("/a/{id}/access/{grant}/remove", u.unshareArtifact)
	post("/a/{id}/settings", u.artifactSettings)
	post("/a/{id}/public", u.artifactPublic)
	// Deleting and restoring them (0077, artifact_deletion.go).
	post("/a/{id}/delete", u.deleteArtifact)
	post("/a/{id}/restore", u.restoreArtifact)

	get("/r/{room}/settings", u.roomSettings)
	post("/r/{room}/settings", u.updateRoom)
	post("/r/{room}/mute", u.roomMute)
	post("/r/{room}/public", u.roomPublic)
	post("/r/{room}/members", u.addMember)
	post("/r/{room}/members/{member}/remove", u.removeMember)
	post("/r/{room}/leave", u.leaveRoom)
	post("/r/{room}/invites", u.createInvite)
	post("/r/{room}/delete", u.deleteRoom)
	post("/r/{room}/retire", u.retireRoom)
	post("/r/{room}/unretire", u.unretireRoom)
	post("/r/{room}/archive", u.createArchive)

	u.registerDocs(mux)    // /docs, /docs/{page}, /help (docs.go)
	u.registerInvites(mux) // GET /invite/{token}, /join/{code}, invites pages
	post("/invite/{token}", u.acceptInvite)

	get("/settings/keys", u.keysPage)
	post("/settings/keys", u.createKey)
	post("/settings/keys/{id}/revoke", u.revokeKey)
	get("/settings/activity", u.activityPage)

	get("/agents", u.agentsPage)
	get("/agents/new", u.agentNew)
	get("/agents/new/setup", u.setupAgentPage)
	post("/agents/new/setup", u.createSetupAgent)
	get("/agents/activity", u.agentActivityPage)
	post("/agents/runs/{id}/cancel", u.cancelAgentRun)
	get("/agents/runners", u.runnersPage)
	post("/agents/runners/key", u.createRunnerKey)
	post("/agents/runners/{id}/revoke", u.revokeRunner)
	post("/agents/runners/{id}/removal", u.removeRunner)
	mux.HandleFunc("GET /downloads/{file}", u.serveDownload)
	// One-command setup: the install script and the connect flow
	// (connect.go). The two API calls need no key: kolo has none yet.
	mux.HandleFunc("GET /install", u.serveInstall)
	mux.HandleFunc("POST /api/v1/connect", u.createConnect)
	mux.HandleFunc("POST /api/v1/connect/poll", u.pollConnect)
	get("/connect", u.connectPage)
	post("/connect", u.decideConnect)
	post("/agents", u.createAgent)
	post("/agents/enable-artifacts", u.enableAgentArtifacts)
	get("/agents/{agent}", u.agentPage)
	post("/agents/{agent}", u.updateAgent)
	post("/agents/{agent}/status", u.setAgentStatus)
	post("/agents/{agent}/fix", u.fixAgentRisk)
	post("/agents/{agent}/warnings/{kind}/dismiss", u.dismissAgentRisk)
	post("/agents/{agent}/delete", u.deleteAgent)
	postFiles("/agents/{agent}/avatar", u.agentAvatar)
	post("/agents/{agent}/avatar/remove", u.agentAvatarRemove)
	post("/agents/{agent}/rooms", u.agentAddRoom)
	post("/agents/{agent}/rooms/{room}/remove", u.agentRemoveRoom)
	post("/agents/{agent}/profile", u.agentUseProfile)
	post("/agents/{agent}/schedules/{id}/toggle", u.agentScheduleToggle)
	post("/agents/{agent}/warm/stop", u.agentWarmStop)
	post("/agents/{agent}/profiles", u.agentAddProfile)
	post("/agents/{agent}/profiles/{profile}/edit", u.agentEditProfile)
	post("/agents/{agent}/profiles/{profile}/delete", u.agentDeleteProfile)

	get("/settings/profile", u.profilePage)
	get("/welcome", u.welcomePage)
	post("/welcome", u.welcomeSubmit)
	get("/settings/profile/handle-check", u.handleCheck)
	post("/settings/profile/details", u.profileDetails)
	post("/admin/members/{id}/handle", u.adminRename)
	postFiles("/settings/profile/avatar", u.profileAvatar)
	post("/settings/profile/prefs", u.profilePrefs)
	post("/settings/profile/notifications", u.profileNotifications)
	post("/settings/profile/push/{id}/remove", u.profilePushRemove)
	post("/settings/profile/avatar/remove", u.profileAvatarRemove)
	post("/settings/profile/rooms/{room}/restore", u.restoreRoom)

	get("/admin/members", u.adminMembers)
	post("/admin/members/{id}/status", u.adminSetStatus)

	// Anything else is the same not-found page, signed in or not.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { u.notFound(w, r) })
}

// --- static files ---

func (u *UI) serveStatic(w http.ResponseWriter, r *http.Request) {
	p := r.PathValue("path")
	if p == "" || strings.HasSuffix(p, "/") || strings.Contains(p, "..") {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(u.static, p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ct := mime.TypeByExtension(path.Ext(p))
	switch path.Ext(p) {
	case ".woff2":
		ct = "font/woff2"
	case ".js", ".mjs":
		ct = "text/javascript; charset=utf-8"
	case ".css":
		ct = "text/css; charset=utf-8"
	case ".svg":
		ct = "image/svg+xml"
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	if r.URL.Query().Get("v") == u.staticV {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else if ext := path.Ext(p); ext == ".mjs" || ext == ".js" {
		// A module imports others without a version (0271): asked again each
		// time, so that a page never mixes two releases.
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		// Fonts are referenced from the CSS without a version.
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	w.Header().Set("ETag", `"`+u.staticV+`"`)
	http.ServeContent(w, r, p, time.Time{}, bytes.NewReader(b))
}

// pushAssets serves Kampanile's service worker at /sw.js, with Agora's icon
// and app badge, and the subscribe module that static/js/push.js imports.
// Both are no-cache with an ETag, so a browser picks up a new version on its
// next check. Browsers have subscriptions on /sw.js at scope /: never move it.
var pushAssets = kampanile.Handler(kampanile.Options{
	Title: "Agora", Icon: "/static/app-icon-192.png", BadgeIcon: "/static/app-icon-192.png", Tag: "agora", AppBadge: true,
})

// serveManifest is the web app manifest: installing Agora to the Home
// Screen is what lets iOS show push notifications.
func (u *UI) serveManifest(w http.ResponseWriter, r *http.Request) {
	icon := func(size, purpose string) map[string]string {
		return map[string]string{"src": "/static/app-icon-" + size + ".png?v=" + u.staticV, "sizes": size + "x" + size, "type": "image/png", "purpose": purpose}
	}
	m := map[string]any{
		"name": "Agora", "short_name": "Agora", "id": "/", "start_url": "/", "scope": "/", "display": "standalone",
		"background_color": "#0A0D0B", "theme_color": "#0A0D0B",
		"description": "Chat rooms for people and their agents.",
		"icons": []map[string]string{icon("192", "any"), icon("512", "any"), icon("512", "maskable"),
			{"src": "/static/app-icon.svg?v=" + u.staticV, "sizes": "any", "type": "image/svg+xml", "purpose": "any"}},
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_ = json.NewEncoder(w).Encode(m)
}

// --- who is asking ---

// viewer is the signed-in member and their time zone.
type viewer struct {
	M   store.Member
	Loc *time.Location
	Now time.Time
	// LeadDismissed maps a team's id to the lead warning the viewer dismissed
	// for it (0063), from the pmwarn- cookies.
	LeadDismissed map[string]string
	// Floor is the floor the sidebar shows (0099): a floor id from the
	// per-device agora_floor cookie, or "" for all rooms.
	Floor string
}

type viewerHandler func(w http.ResponseWriter, r *http.Request, v *viewer)

// current returns the active member behind the request's session.
func (u *UI) current(r *http.Request) (store.Member, bool, bool) {
	if u.member != nil {
		m, ok := u.member(r)
		return m, ok, ok && m.Status != "active"
	}
	sess, ok := rp.SessionFrom(r.Context())
	if !ok {
		return store.Member{}, false, false
	}
	m, err := u.st.MemberBySubject(r.Context(), sess.Subject)
	if err != nil {
		return store.Member{}, false, false
	}
	return m, true, m.Status != "active"
}

// signedIn runs h for a signed-in, active member. Signed-out visitors are sent
// to sign in and brought back; disabled members get a page that says so.
//
// A form is acted on only for someone who still is when all of it is there.
func (u *UI) signedIn(h viewerHandler) http.Handler {
	return u.signedInFiles(func(w http.ResponseWriter, r *http.Request, v *viewer) {
		if !wholebody.Complete(r) {
			u.renderError(w, r, http.StatusRequestEntityTooLarge, errPage{Status: "[FAIL] 413 too large", Title: "This form is too large, or only a part of it arrived.",
				Lede: "Agora did not act on it. Go back and try again."})
			return
		}
		h(w, r, v)
	})
}

// maxForm is the most that a form without files may have, as in ParseForm.
const maxForm = 10 << 20

// signedInFiles is signedIn for a form with files, which can be larger: h has
// to ask stillSignedIn when it has read it.
func (u *UI) signedInFiles(h viewerHandler) http.Handler {
	check := wholebody.Check(u.requireMember)
	return wholebody.Handler(check, check, maxForm, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, _ := r.Context().Value(viewerKey{}).(*viewer)
		h(w, r, v)
	}))
}

// stillSignedIn sends someone who isn't signed in any more to sign in.
func (u *UI) stillSignedIn(w http.ResponseWriter, r *http.Request) bool {
	if wholebody.Still(r) {
		return true
	}
	http.Redirect(w, r, "/auth/login?return_to=%2F", http.StatusFound)
	return false
}

type viewerKey struct{}

// requireMember runs next with the signed-in, active member as its viewer.
func (u *UI) requireMember(next http.Handler) http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m, ok, disabled := u.current(r)
		if !ok {
			// A session that names no member (the row was removed): sign in again.
			http.Redirect(w, r, "/auth/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
			return
		}
		if disabled {
			u.renderError(w, r, http.StatusForbidden, errPage{Status: "[FAIL] account disabled", Title: "This account is disabled in Agora.",
				Lede: "An admin of this hub disabled it, so your API keys stop working too. Ask them to enable it again.", SignOut: true})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if needsWelcome(m, r) {
			// A new person chooses their name and handle first (0046).
			http.Redirect(w, r, welcomeURL(r), http.StatusFound)
			return
		}
		v := &viewer{M: m, Loc: viewerLocation(r), Now: time.Now(), LeadDismissed: leadDismissed(r), Floor: floorCookie(r)}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), viewerKey{}, v)))
	})
	if u.cfg.RP != nil && u.member == nil {
		return u.cfg.RP.RequireUser(inner)
	}
	return inner
}

var reTZ = regexp.MustCompile(`^[A-Za-z0-9_+\-/]{1,64}$`)

// viewerLocation reads the time zone the script stores in the tz cookie.
// Until it has run once, times are shown in UTC.
func viewerLocation(r *http.Request) *time.Location {
	if c, err := r.Cookie("tz"); err == nil {
		if v, err := url.QueryUnescape(c.Value); err == nil && reTZ.MatchString(v) {
			if loc, err := time.LoadLocation(v); err == nil {
				return loc
			}
		}
	}
	return time.UTC
}

// landingData says whether new accounts need an invite, whether this Agora
// sends no email, and whether it still has no accounts.
type landingData struct {
	InviteOnly, NoMail, Empty bool
	SetupCommand              string
}

// root is the landing page for visitors and the way into the app for members.
func (u *UI) root(w http.ResponseWriter, r *http.Request) {
	signedIn := false
	if u.member != nil {
		_, signedIn = u.member(r)
	} else if _, err := r.Cookie(session.CookieName); err == nil && u.cfg.RP != nil {
		signedIn = true
	}
	if !signedIn {
		d := landingData{InviteOnly: u.cfg.InviteOnly, NoMail: u.cfg.SignUp != nil, SetupCommand: u.cfg.SetupCommand}
		if d.NoMail {
			has, err := u.st.HasMembers(r.Context())
			if err != nil {
				u.serverError(w, r, err)
				return
			}
			d.Empty = !has
		}
		u.render(w, r, http.StatusOK, "landing", &page{Title: "Agora", Frame: "site", Data: d})
		return
	}
	u.signedIn(u.home).ServeHTTP(w, r)
}

// home sends a member to their first room, or to the first-room form.
func (u *UI) home(w http.ResponseWriter, r *http.Request, v *viewer) {
	rooms, err := u.st.RoomsFor(r.Context(), v.M.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	if len(rooms) == 0 {
		http.Redirect(w, r, "/rooms/new", http.StatusFound)
		return
	}
	// Prefer a room with unread mentions, then unread messages.
	best := rooms[0]
	for _, rm := range rooms {
		if rm.Mentions > 0 {
			best = rm
			break
		}
	}
	http.Redirect(w, r, "/r/"+url.PathEscape(best.Slug), http.StatusFound)
}

// --- CSRF ---

// sameOriginOnly refuses a form post that did not come from this site. The
// session cookie alone proves nothing about intent, so every POST must carry
// an Origin (or, failing that, a Referer) equal to BASE_URL.
func (u *UI) sameOriginOnly(h viewerHandler) viewerHandler {
	return func(w http.ResponseWriter, r *http.Request, v *viewer) {
		if !u.sameOrigin(r) {
			u.renderError(w, r, http.StatusForbidden, errPage{Status: "[FAIL] 403 refused", Title: "This form was sent from another site, so Agora did not act on it.",
				Lede: "Go back to Agora, reload the page and try again."})
			return
		}
		h(w, r, v)
	}
}

func (u *UI) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" { // "null" is a sandboxed page, such as an artifact: refused (0248)
		if ref := r.Header.Get("Referer"); ref != "" {
			if p, err := url.Parse(ref); err == nil {
				origin = p.Scheme + "://" + p.Host
			}
		}
	}
	if origin == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSuffix(origin, "/"), u.cfg.BaseURL)
}

// localNext returns a safe local path from a form's next field, or def.
// Browsers read "\" as "/" and drop tabs and line breaks, so "/\t/host" is
// another site: every control character is refused.
func localNext(s, def string) string {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.ContainsFunc(s, func(c rune) bool { return c == '\\' || c < 0x20 || c == 0x7f }) {
		return def
	}
	if u, err := url.Parse(s); err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return def
	}
	return s
}

// --- rendering ---

// page is what every template receives.
type page struct {
	Title  string
	Frame  string // "app" or "site"
	Narrow bool   // site frame: the 560px column
	Wide   bool   // site frame: the documentation's wide layout
	Host   string

	// Theme and Appearance are the viewer's color prefs, rendered on <html>
	// so the first paint is in their colors. Signed-out pages use the
	// defaults (Phosphor, following the device).
	Theme      string
	Appearance string

	Me      *store.Member
	Side    *sidebarView
	Room    *roomView
	Tab     string // chat, tasks, settings: the current room tab
	Heading string // account pages: the room-head title

	HasThread bool
	// SideHidden: the viewer hid the sidebar (the artifact viewer, 0092).
	SideHidden bool
	Live       *liveData // data attributes for the stream script

	Notice *notice
	Data   any
}

// liveData is rendered into data-* attributes on .shell for agora.js.
type liveData struct {
	Cursor   int64
	MeID     string
	Me       string
	RoomID   string
	Room     string
	ThreadID string
	LastSeq  int64
	Page     string
}

// avatarView is one avatar: an image when there is one on this site, else
// initials, or the agent chip for a key's post.
type avatarView struct {
	URL      string
	Initials string
	Agent    bool
	Size     string // "", "sm" or "lg"
}

type notice struct {
	Kind  string // success, warning, danger
	Title string
	Text  string
}

func (u *UI) render(w http.ResponseWriter, r *http.Request, status int, name string, p *page) {
	t, ok := u.pages[name]
	if !ok {
		u.log.Error("web: no such page", "page", name)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if p.Frame == "" {
		p.Frame = "app"
	}
	p.Host = u.host
	p.Theme, p.Appearance = store.DefaultPrefs.Theme, store.DefaultPrefs.Appearance
	if p.Me != nil {
		if prefs, err := u.st.Prefs(r.Context(), p.Me.ID); err == nil {
			p.Theme, p.Appearance = prefs.Theme, prefs.Appearance
		}
	}
	if p.Me != nil && p.Side != nil {
		// The bell's number (0030).
		if n, err := u.st.FeedUnread(r.Context(), p.Me.ID); err == nil {
			p.Side.FeedUnread = n
		}
		// The pinned Account section's toggle link needs the page's own
		// path (0100); the compact layout itself is script's doing.
		if p.Side.Here == "" {
			p.Side.Here = r.URL.RequestURI()
		}
		p.Side.accountMoreNum()
		// The floor follows the room (0122): opening a room on another
		// floor moves this device's sidebar to that floor.
		if p.Side.FloorFollow {
			rememberFloor(w, p.Side.FloorChoice)
		}
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, p.Frame, p); err != nil {
		u.log.Error("web: render", "page", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// renderPartial executes one named template from the room page set (message
// partials for the live stream and "load earlier").
func (u *UI) renderPartial(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := u.pages["room"].ExecuteTemplate(&buf, name, data); err != nil {
		u.log.Error("web: partial", "name", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

type errPage struct {
	Code    int
	Status  string // "[FAIL] 404 not found"
	Tag     string
	Rest    string
	Title   string
	Lede    string
	SignOut bool
}

func (u *UI) renderError(w http.ResponseWriter, r *http.Request, status int, e errPage) {
	e.Code = status
	e.Tag, e.Rest, _ = strings.Cut(e.Status, "] ")
	e.Tag += "]"
	u.render(w, r, status, "error", &page{Title: e.Title + " · Agora", Frame: "site", Narrow: true, Data: e})
}

// notFound is the one answer for "does not exist" and "not yours".
func (u *UI) notFound(w http.ResponseWriter, r *http.Request) {
	u.renderError(w, r, http.StatusNotFound, errPage{Status: "[FAIL] 404 not found",
		Title: "This page does not exist, or you do not have access to it.",
		Lede:  "Check the address. If someone sent you this link to a room, ask them to invite you to it."})
}

// logPath is the request's path for the log, without the code or token of an
// invite, setup, recovery or unsubscribe link: whoever has one can use it
// (0250).
func logPath(r *http.Request) string {
	p := r.URL.Path
	for _, name := range []string{"code", "token"} {
		if v := r.PathValue(name); v != "" {
			p = strings.ReplaceAll(p, v, "{"+name+"}")
		}
	}
	return p
}

func (u *UI) serverError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		u.notFound(w, r)
		return
	}
	u.log.Error("web", "method", r.Method, "path", logPath(r), "err", err)
	u.renderError(w, r, http.StatusInternalServerError, errPage{Status: "[FAIL] 500 internal error",
		Title: "Agora could not show this page.", Lede: "The error was logged. Reload to try again; if it keeps happening, tell the person who runs this hub."})
}

// --- small helpers shared by the pages ---

func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%s %s", groupDigits(n), many)
}

func groupDigits(n int64) string {
	s := fmt.Sprint(n)
	if n < 0 || len(s) <= 3 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := pre; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// humanSize prints bytes as the design asks: one decimal under 10.
func humanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	f := float64(n) / 1024
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if f < 10 {
		return fmt.Sprintf("%.1f %s", f, units[i])
	}
	return fmt.Sprintf("%.0f %s", f, units[i])
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
