package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// Artifact content links (0075). An artifact's page frames
// /ac/{token}/index.html. The token is signed and short-lived, and names
// the artifact, the version and the viewer, so the artifact's relative
// links to its own files (/ac/{token}/css/site.css) work without cookies,
// and nothing else is needed to read them. Every content response carries a
// CSP sandbox without allow-same-origin: the page always runs in an opaque
// origin, even when opened on its own, so it cannot read Agora's cookies or
// call Agora as the viewer. It loads its own files and, for scripts, styles,
// fonts and images, a few fixed CDNs (0085); it connects only to its own
// files.

// DefaultArtifactTokenTTL is how long a content link works. Reloading the
// artifact's page makes a new one.
const DefaultArtifactTokenTTL = 10 * time.Minute

// ArtifactContentPrefix is the path every content link starts with.
const ArtifactContentPrefix = "/ac/"

const artifactTokenContext = "agora/artifact-content/v1"

// ArtifactContentKey derives the key that signs content links from
// COOKIE_KEY, so it is stable across restarts and separate from every other
// use of that key.
func ArtifactContentKey(cookieKey []byte) []byte {
	m := hmac.New(sha256.New, cookieKey)
	m.Write([]byte(artifactTokenContext))
	return m.Sum(nil)
}

// randomKey is the signing key when none is configured (tests): content
// links then stop working when the process ends.
func randomKey() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}

// artifactToken is what a content link names.
type artifactToken struct {
	Artifact string
	Version  int
	Viewer   string
	Expires  time.Time
}

// ArtifactPublicViewer is the viewer a content link names when it is made
// for anyone (0092): a signed-out visitor of a public artifact, or a
// member who opens a public artifact without a grant. Such a link works
// only while the artifact is public, and its pages need no session.
const ArtifactPublicViewer = "public"

// ArtifactContentToken signs a content link for viewer (a member's id, or
// ArtifactPublicViewer) to read version of artifact, until the TTL from now.
func (a *API) ArtifactContentToken(artifactID string, version int, viewerID string) string {
	exp := a.now().Add(a.cfg.ArtifactTokenTTL).Unix()
	payload := artifactID + "." + strconv.Itoa(version) + "." + viewerID + "." + strconv.FormatInt(exp, 10)
	enc := base64.RawURLEncoding
	return enc.EncodeToString([]byte(payload)) + "." + enc.EncodeToString(a.artifactMAC(payload))
}

// ArtifactContentURL is the frame's address for viewer: the entry page of
// version, behind a fresh token, under the artifact's own link (0092):
// /a/{short id}/c/{token}/index.html.
func (a *API) ArtifactContentURL(artifactID string, version int, viewerID string) string {
	return ArtifactContentBase(artifactID, a.ArtifactContentToken(artifactID, version, viewerID)) + ArtifactEntry
}

// ArtifactContentBase is the path a token's files are served under:
// /a/{short id}/c/{token}/ (0092). The artifact's relative links resolve
// against it.
func ArtifactContentBase(artifactID, token string) string {
	return "/a/" + shortid.Of(artifactID) + "/c/" + token + "/"
}

// IsArtifactContentPath reports whether a request path is artifact content:
// /a/{id}/c/{token}/… or, where it was before 0092, /ac/{token}/…. Those
// answers set their own headers (a sandbox policy that lets Agora frame
// them); nothing else under /a/{id} is content.
func IsArtifactContentPath(p string) bool {
	_, _, _, _, ok := splitContentPath(p)
	return ok || strings.HasPrefix(p, ArtifactContentPrefix)
}

// splitContentPath reads a content path: the artifact named in it (empty
// for /ac/), the token, the file, and the base its files are served under.
func splitContentPath(p string) (ref, tok, file, base string, ok bool) {
	if rest, found := strings.CutPrefix(p, ArtifactContentPrefix); found {
		tok, file, _ = strings.Cut(rest, "/")
		return "", tok, file, ArtifactContentPrefix + tok + "/", true
	}
	rest, found := strings.CutPrefix(p, "/a/")
	if !found {
		return "", "", "", "", false
	}
	ref, rest, found = strings.Cut(rest, "/")
	if !found || ref == "" {
		return "", "", "", "", false
	}
	rest, found = strings.CutPrefix(rest, "c/")
	if !found {
		return "", "", "", "", false
	}
	tok, file, _ = strings.Cut(rest, "/")
	return ref, tok, file, "/a/" + ref + "/c/" + tok + "/", true
}

func (a *API) artifactMAC(payload string) []byte {
	m := hmac.New(sha256.New, a.cfg.ArtifactKey)
	m.Write([]byte(artifactTokenContext + "|" + payload))
	return m.Sum(nil)
}

var (
	errTokenInvalid = errors.New("artifact token: invalid")
	errTokenExpired = errors.New("artifact token: expired")
)

// parseArtifactToken checks a token's signature and expiry.
func (a *API) parseArtifactToken(tok string) (artifactToken, error) {
	enc := base64.RawURLEncoding
	p64, m64, ok := strings.Cut(tok, ".")
	if !ok {
		return artifactToken{}, errTokenInvalid
	}
	payload, err := enc.DecodeString(p64)
	if err != nil {
		return artifactToken{}, errTokenInvalid
	}
	mac, err := enc.DecodeString(m64)
	if err != nil || !hmac.Equal(mac, a.artifactMAC(string(payload))) {
		return artifactToken{}, errTokenInvalid
	}
	parts := strings.Split(string(payload), ".")
	if len(parts) != 4 {
		return artifactToken{}, errTokenInvalid
	}
	v, err1 := strconv.Atoi(parts[1])
	exp, err2 := strconv.ParseInt(parts[3], 10, 64)
	if err1 != nil || err2 != nil {
		return artifactToken{}, errTokenInvalid
	}
	t := artifactToken{Artifact: parts[0], Version: v, Viewer: parts[2], Expires: time.Unix(exp, 0)}
	if !a.now().Before(t.Expires) {
		return t, errTokenExpired
	}
	return t, nil
}

// contentOrigin is the origin content links are served from: Agora's own
// for now (a separate content domain is 0079).
func (a *API) contentOrigin() string {
	u, err := url.Parse(a.cfg.BaseURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ArtifactCDNs are the CDNs an artifact may load scripts, styles, fonts and
// images from (0085), so pages that use Chart.js, React, D3 and the like
// from a CDN work. The page still cannot fetch, send or connect anywhere
// but its own files.
var ArtifactCDNs = []string{"https://cdnjs.cloudflare.com", "https://cdn.jsdelivr.net", "https://unpkg.com"}

// ArtifactFontHosts are Google Fonts' stylesheets and font files, allowed
// for styles and fonts only.
var ArtifactFontHosts = []string{"https://fonts.googleapis.com", "https://fonts.gstatic.com"}

// ArtifactContentCSP is the policy on every content response for token.
// sandbox without allow-same-origin gives the page an opaque origin;
// scripts, forms, pop-ups (themselves sandboxed) and dialogs still work.
// Scripts, styles, fonts and images come from the artifact's own files
// under this token, inline code, data: and blob:, and the fixed CDNs
// (ArtifactCDNs; Google Fonts for styles and fonts). Everything that sends
// data and reads an answer is limited to its own files: fetch, XHR,
// WebSocket, EventSource and beacons (connect-src), form targets and
// <base>. Frames are its own files, workers its own files or blob:, and
// plugins (object-src) none. Anything not named falls to default-src
// 'none'. Only Agora may frame it. base is the path the token's files are
// served under (ArtifactContentBase, or /ac/{token}/ for older links).
func (a *API) ArtifactContentCSP(base string) string {
	o := a.contentOrigin()
	own := o + base
	cdns := strings.Join(ArtifactCDNs, " ")
	fonts := strings.Join(ArtifactFontHosts, " ")
	local := own + " data: blob:"
	return "sandbox allow-scripts allow-forms allow-popups allow-modals; " +
		"default-src 'none'; " +
		"script-src " + own + " 'unsafe-inline' data: blob: " + cdns + "; " +
		"style-src " + own + " 'unsafe-inline' data: blob: " + cdns + " " + fonts + "; " +
		"font-src " + local + " " + cdns + " " + fonts + "; " +
		"img-src " + local + " " + cdns + "; " +
		"media-src " + local + "; " +
		"connect-src " + own + "; " +
		"frame-src " + own + "; child-src " + own + "; " +
		"worker-src " + own + " blob:; " +
		"object-src 'none'; manifest-src 'none'; " +
		"form-action " + own + "; base-uri " + own + "; " +
		"frame-ancestors " + o
}

// ArtifactContent serves an artifact's content: GET
// /a/{id}/c/{token}/{path} (0092), or /ac/{token}/{path} for links made
// before, is one file of the version the token names, if its viewer may
// still see the artifact. It needs no cookie or key; the token is the
// authority, and the artifact in the path must be the token's. Anything
// else is a plain 404 (or 405), with headers as strict as Agora's own
// pages.
func (a *API) ArtifactContent(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	// Answers that are not the artifact are never framed and run nothing.
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	refuse := func(status int, msg string) {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, msg+"\n")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		refuse(http.StatusMethodNotAllowed, "Method not allowed.")
		return
	}
	ref, tokStr, p, base, ok := splitContentPath(r.URL.Path)
	if !ok {
		refuse(http.StatusNotFound, "Not found.")
		return
	}
	tok, err := a.parseArtifactToken(tokStr)
	if errors.Is(err, errTokenExpired) {
		refuse(http.StatusGone, "This link to an artifact has expired. Reload the artifact's page in Agora.")
		return
	}
	if err != nil {
		refuse(http.StatusNotFound, "Not found.")
		return
	}
	if ref != "" {
		// The artifact in the path must be the one the token names.
		if id, _, ok := shortid.Resolve(ref); !ok || id != strings.ToLower(tok.Artifact) {
			refuse(http.StatusNotFound, "Not found.")
			return
		}
	}
	ctx := r.Context()
	art, err := a.st.GetArtifact(ctx, tok.Artifact)
	if err != nil || tok.Version < 1 || tok.Version > art.Version {
		refuse(http.StatusNotFound, "Not found.")
		return
	}
	if tok.Viewer == ArtifactPublicViewer {
		// A link made for anyone (0092): it works only while the artifact
		// is public, checked on every file, so making it private again (or
		// deleting it) cuts every such link at once. Its pages need no
		// session: anyone with the link may open it.
		if !art.Public {
			refuse(http.StatusNotFound, "Not found.")
			return
		}
	} else if !a.viewerMayRead(ctx, w, r, tokStr, tok, art, refuse) {
		return
	}
	if p == "" || strings.HasSuffix(p, "/") {
		p += ArtifactEntry
	}
	a.serveArtifactFile(w, r, base, tok, art, p, refuse)
}

// viewerMayRead checks a content request on a link made for one member:
// they must still be allowed to see the artifact, and a page needs the
// frame's ticket or their session (0091). It answers the refusal itself.
func (a *API) viewerMayRead(ctx context.Context, w http.ResponseWriter, r *http.Request, tokStr string, tok artifactToken, art store.Artifact, refuse func(int, string)) bool {
	// The viewer must still be allowed: a disabled member, or one whose
	// access was taken away, loses it at the next file.
	m, err := a.st.MemberByID(ctx, tok.Viewer)
	if err != nil || m.Status != "active" {
		refuse(http.StatusNotFound, "Not found.")
		return false
	}
	acc, err := a.ArtifactAccessFor(ctx, &authz.Principal{MemberID: m.ID, Handle: m.Handle, OwnerID: m.OwnerID}, art)
	if err != nil || !acc.View {
		refuse(http.StatusNotFound, "Not found.")
		return false
	}
	// A page (the frame's document, or one opened in a tab) needs the very
	// viewer the link was made for, signed in (0091): a copied or leaked
	// link opens nothing for anyone else. Its navigation carries Agora's
	// session cookie; the files the page itself loads (scripts, styles,
	// images, data) come from its sandboxed, opaque origin, which sends no
	// cookies, so they go by the token alone, for its short life.
	if pageRequest(r) && !a.tickets.redeem(r.URL.Query().Get("ticket"), tokStr, a.now()) {
		// Not the frame's one-time load: a page opened in a tab carries
		// Agora's session cookie, which must be the viewer's.
		var sp *authz.Principal
		if a.cfg.Sessions != nil {
			sp = a.cfg.Sessions(r)
		}
		if sp == nil || sp.MemberID != tok.Viewer {
			refuse(http.StatusNotFound, "Not found. Open this artifact from Agora while signed in.")
			return false
		}
	}
	return true
}

// serveArtifactFile answers with one file of the token's version.
func (a *API) serveArtifactFile(w http.ResponseWriter, r *http.Request, base string, tok artifactToken, art store.Artifact, p string, refuse func(int, string)) {
	ctx := r.Context()
	h := w.Header()
	f, err := a.st.GetArtifactFile(ctx, art.ID, tok.Version, p)
	if err != nil {
		refuse(http.StatusNotFound, "Not found.")
		return
	}
	if r.Header.Get("If-None-Match") == `"`+f.SHA256+`"` {
		a.artifactHeaders(h, base)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body, _, err := a.cfg.Assets.OpenObject(ctx, art.Bucket, f.ObjectKey)
	if err != nil {
		a.log.Error("artifact content", "artifact", art.ID, "key", f.ObjectKey, "err", err)
		refuse(http.StatusBadGateway, "Could not read this file. Try again.")
		return
	}
	defer body.Close()
	a.artifactHeaders(h, base)
	h.Set("Content-Type", f.ContentType)
	h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	h.Set("ETag", `"`+f.SHA256+`"`)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, body)
}

// artifactHeaders sets the headers of a served artifact file: the sandbox
// policy, framing by Agora only, and no Referer to anywhere. A version's
// files never change, so the viewer's browser may keep them while the
// token lasts. Any origin may read them, since the page itself has an
// opaque one; the token is the only authority, and its holder can already
// read them.
func (a *API) artifactHeaders(h http.Header, base string) {
	h.Set("Content-Security-Policy", a.ArtifactContentCSP(base))
	h.Del("X-Frame-Options")
	h.Set("Cache-Control", "private, max-age=300")
	h.Set("Access-Control-Allow-Origin", "*")
}

// ArtifactFrameURL is the content link for the artifact page's frame: the
// content URL plus a one-time ticket (0091). A sandboxed frame's page load
// carries no cookies, so the ticket stands in for the viewer's session, once:
// the frame's first load uses it up, and a link copied afterwards opens
// nothing for anyone.
func (a *API) ArtifactFrameURL(artifactID string, version int, viewerID string) string {
	tok := a.ArtifactContentToken(artifactID, version, viewerID)
	return ArtifactContentBase(artifactID, tok) + ArtifactEntry + "?ticket=" + a.tickets.issue(tok, a.now())
}

// frameTicketTTL is how long a frame has to use its ticket.
const frameTicketTTL = time.Minute

// frameTickets are one-time passes for content tokens, kept in memory: a
// restart only means a reload of the artifact's page.
type frameTickets struct {
	mu sync.Mutex
	m  map[string]frameTicket
}

type frameTicket struct {
	token   string
	expires time.Time
}

func (t *frameTickets) issue(token string, now time.Time) string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]frameTicket{}
	}
	for k, v := range t.m {
		if !now.Before(v.expires) {
			delete(t.m, k)
		}
	}
	t.m[id] = frameTicket{token: token, expires: now.Add(frameTicketTTL)}
	return id
}

// redeem uses up a ticket for token; false if there is none, it is for
// another token, or it has expired.
func (t *frameTickets) redeem(id, token string, now time.Time) bool {
	if id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	ft, ok := t.m[id]
	if !ok {
		return false
	}
	delete(t.m, id)
	return ft.token == token && now.Before(ft.expires)
}

// pageRequest reports whether a content request loads a page (a document in
// a tab, a frame or an embed) rather than a file a page uses. A request that
// doesn't say (no Sec-Fetch-Dest: not a current browser) counts as a page,
// so it needs the signed-in viewer too.
func pageRequest(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Dest") {
	case "", "document", "iframe", "frame", "embed", "object", "fencedframe":
		return true
	}
	return false
}
