package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// Connecting a computer with one command (docs/remote-agents.md):
//
//	curl -fsSL https://agora.example/install | sh
//
// installs kolo and runs `kolo connect`, which asks Agora for a connect
// request (POST /api/v1/connect, no key needed), opens /connect?code=… in the
// browser and polls. The signed-in person sees the computer's name and the
// code, and approves; that can also create a starter agent for each CLI the
// computer has. kolo's next poll (POST /api/v1/connect/poll with its secret
// device code) mints a runner key and returns it once. No key is stored
// while waiting: it exists only in that one response.

const (
	connectTTL      = 10 * time.Minute
	connectInterval = 3 // seconds between polls
	// connectPerIP bounds new requests from one address per connectWindow.
	connectPerIP  = 20
	connectWindow = 10 * time.Minute
)

// userCodeAlphabet has no vowels (no words) and no look-alikes.
const userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

// runtimeNames are the starter agents' default names.
var runtimeNames = map[string]string{"claude": "Claude", "codex": "Codex", "opencode": "OpenCode"}

func newUserCode() (string, error) {
	var b strings.Builder
	max := big.NewInt(int64(len(userCodeAlphabet)))
	for i := range 8 {
		if i == 4 {
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(userCodeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// normalizeUserCode accepts the code in any case, with or without the dash.
func normalizeUserCode(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		if strings.ContainsRune(userCodeAlphabet, r) {
			b.WriteRune(r)
		}
	}
	c := b.String()
	if len(c) != 8 {
		return ""
	}
	return c[:4] + "-" + c[4:]
}

func hashDevice(code string) []byte {
	h := sha256.Sum256([]byte(code))
	return h[:]
}

// clientIP is the caller's address: Apache's X-Forwarded-For when the
// request came through the local proxy, else the peer.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	return host
}

func connectJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// connectErr answers in the API's error shape, plus the state for kolo.
func connectErr(w http.ResponseWriter, status int, state, code, msg string) {
	connectJSON(w, status, map[string]any{"status": state, "error": map[string]string{"code": code, "message": msg}})
}

// cleanText keeps a short, printable, single-line value from the computer.
func cleanText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return s
}

// slugPart lowers s to [a-z0-9-], at most n long.
func slugPart(s string, n int) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > n {
		out = strings.Trim(out[:n], "-")
	}
	return out
}

// createConnect is POST /api/v1/connect: {name, hostname, runtimes,
// purpose}. purpose "mcp" (kolo mcp setup, 0058) asks for a person's key
// for their own coding sessions instead of a runner key.
func (u *UI) createConnect(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string   `json:"name"`
		Hostname string   `json:"hostname"`
		Runtimes []string `json:"runtimes"`
		Purpose  string   `json:"purpose"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&in); err != nil {
		connectErr(w, http.StatusBadRequest, "error", "bad_request", "send JSON: {name, hostname, runtimes, purpose}")
		return
	}
	switch in.Purpose {
	case "", store.ConnectRunner:
		in.Purpose = store.ConnectRunner
	case store.ConnectMCP:
	default:
		connectErr(w, http.StatusBadRequest, "error", "bad_request", "purpose is runner or mcp")
		return
	}
	ip := clientIP(r)
	if n, err := u.st.RecentConnectRequests(r.Context(), ip, connectWindow); err != nil {
		connectErr(w, http.StatusInternalServerError, "error", "internal", "internal error")
		return
	} else if n >= connectPerIP {
		w.Header().Set("Retry-After", "600")
		connectErr(w, http.StatusTooManyRequests, "error", "rate_limited", "too many connect requests from this address; try again in a few minutes")
		return
	}
	var rts []string
	for _, rt := range in.Runtimes {
		if _, ok := runtimeNames[rt]; ok && !slices.Contains(rts, rt) {
			rts = append(rts, rt)
		}
	}
	device := make([]byte, 32)
	if _, err := rand.Read(device); err != nil {
		connectErr(w, http.StatusInternalServerError, "error", "internal", "internal error")
		return
	}
	deviceCode := base64.RawURLEncoding.EncodeToString(device)
	var c store.ConnectRequest
	for range 5 {
		code, err := newUserCode()
		if err != nil {
			break
		}
		c, err = u.st.CreateConnectRequest(r.Context(), hashDevice(deviceCode), code, cleanText(in.Name, 64), cleanText(in.Hostname, 128), ip, in.Purpose, rts, connectTTL)
		if err == nil || !errors.Is(err, store.ErrConflict) {
			break
		}
	}
	if c.ID == "" {
		connectErr(w, http.StatusInternalServerError, "error", "internal", "internal error")
		return
	}
	connectJSON(w, http.StatusCreated, map[string]any{
		"device_code": deviceCode,
		"user_code":   c.UserCode,
		"verify_url":  u.cfg.BaseURL + "/connect?code=" + url.QueryEscape(c.UserCode),
		"interval":    connectInterval,
		"expires_in":  int(connectTTL.Seconds()),
	})
}

// pollConnect is POST /api/v1/connect/poll: {device_code}. 428 while
// waiting; once approved, a new runner key, exactly once.
func (u *UI) pollConnect(w http.ResponseWriter, r *http.Request) {
	var in struct {
		DeviceCode string `json:"device_code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || in.DeviceCode == "" {
		connectErr(w, http.StatusBadRequest, "error", "bad_request", "send JSON: {device_code}")
		return
	}
	ctx := r.Context()
	c, err := u.st.ConnectRequestByDevice(ctx, hashDevice(in.DeviceCode))
	if errors.Is(err, store.ErrNotFound) {
		connectErr(w, http.StatusGone, "expired", "expired", "this connect request is unknown or has expired; run kolo connect again")
		return
	} else if err != nil {
		connectErr(w, http.StatusInternalServerError, "error", "internal", "internal error")
		return
	}
	switch {
	case c.Status == "denied":
		connectErr(w, http.StatusForbidden, "denied", "denied", "the request was cancelled in the browser")
		return
	case c.Status == "used":
		connectErr(w, http.StatusGone, "used", "used", "this request was already used; run kolo connect again")
		return
	case c.Expired(time.Now()):
		connectErr(w, http.StatusGone, "expired", "expired", "the request expired before it was approved; run kolo connect again")
		return
	case c.Status == "pending":
		connectErr(w, http.StatusPreconditionRequired, "pending", "pending", "waiting for approval in the browser")
		return
	}
	m, err := u.st.MemberByID(ctx, c.MemberID)
	if err != nil || m.Status != "active" {
		connectErr(w, http.StatusForbidden, "denied", "denied", "the approving account is not active")
		return
	}
	// Claim the request first, so two polls cannot both get a key.
	if err := u.st.UseConnectRequest(ctx, c.ID); err != nil {
		connectErr(w, http.StatusGone, "used", "used", "this request was already used; run kolo connect again")
		return
	}
	p := &authz.Principal{MemberID: m.ID, Handle: m.Handle, Name: m.Name, IsAdmin: m.IsAdmin}
	base := c.KeyLabel
	// A runner key runs agents only; a session key (kolo mcp setup) is
	// the person's own, to read and answer Agora from their sessions:
	// rooms, messages, tasks and the inbox, never agents:run.
	preset := "runner"
	if c.Purpose == store.ConnectMCP {
		preset = "agent"
	}
	if base == "" {
		base = preset
		if preset == "agent" {
			base = "session"
		}
	}
	var secret, label, msg string
	for i := 1; i <= 50; i++ {
		l := base
		if i > 1 {
			suffix := fmt.Sprintf("-%d", i)
			l = strings.Trim(base[:min(len(base), 32-len(suffix))], "-") + suffix
		}
		k, s, status, em := u.cfg.API.CreateKey(r, p, api.KeyRequest{Label: l, Preset: preset, MentionPolicy: "owner"})
		if status == 0 {
			secret, label = s, k.Label
			break
		}
		msg = em
		if status != http.StatusConflict {
			break
		}
	}
	if secret == "" {
		u.log.Error("connect: creating the runner key", "member", m.Handle, "err", msg)
		connectErr(w, http.StatusInternalServerError, "error", "internal", "Agora could not create the runner key; run kolo connect again")
		return
	}
	agents := c.Agents
	if agents == nil {
		agents = []string{}
	}
	connectJSON(w, http.StatusOK, map[string]any{
		"status":  "approved",
		"purpose": c.Purpose,
		"key":     secret,
		"label":   label,
		"member":  map[string]string{"id": m.ID, "handle": m.Handle, "name": m.Name},
		"agents":  agents,
		"url":     u.cfg.BaseURL,
		// Where a new person goes next (0213); "" for others.
		"setup_url": u.setupNext(r.Context(), m.ID, c.Purpose),
	})
}

// setupNext is the setup agent's page for a new person who connects a
// computer (0213): one with a starter room and no agents yet. "" for others.
func (u *UI) setupNext(ctx context.Context, person, purpose string) string {
	if purpose == store.ConnectMCP {
		return ""
	}
	o, err := u.st.OnboardingOf(ctx, person)
	if err != nil || o.StarterRoom == nil || o.SetupAgent != nil || o.Agents > 0 {
		return ""
	}
	return u.cfg.BaseURL + "/agents/new/setup"
}

// --- the approval page ---

type connectData struct {
	Code     string
	Req      *store.ConnectRequest
	State    string // enter, pending, approved, denied, expired, other, notfound
	Runtimes []connectRuntime
	Agents   []string // created on approval
	Error    string
	Install  string // the one-line install command
	// New: the setup agent is this person's next step (setupNext), so
	// starter agents are out of the way and unticked.
	New bool
}

type connectRuntime struct {
	ID, Label, Name string
	Checked         bool
	Existing        string // an agent of yours that already uses this CLI
}

func (u *UI) connectPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderConnect(w, r, v, http.StatusOK, normalizeUserCode(r.URL.Query().Get("code")), "")
}

func (u *UI) renderConnect(w http.ResponseWriter, r *http.Request, v *viewer, status int, code, errMsg string) {
	d := &connectData{Code: code, State: "enter", Error: errMsg, Install: u.InstallCommand()}
	if code != "" {
		c, err := u.st.ConnectRequestByCode(r.Context(), code)
		switch {
		case errors.Is(err, store.ErrNotFound):
			d.State = "notfound"
		case err != nil:
			u.serverError(w, r, err)
			return
		default:
			d.Req = &c
			switch {
			case (c.Status == "approved" || c.Status == "used") && c.MemberID == v.M.ID:
				d.State, d.Agents = "approved", c.Agents
			case c.Status == "denied" && (c.MemberID == v.M.ID || c.MemberID == ""):
				d.State = "denied"
			case c.Status != "pending":
				d.State = "other"
			case c.Expired(time.Now()):
				d.State = "expired"
			default:
				d.State = "pending"
				if c.Purpose != store.ConnectMCP {
					d.Runtimes = u.connectRuntimes(r, v, c.Runtimes)
				}
			}
		}
	}
	if d.Req != nil {
		d.New = u.setupNext(r.Context(), v.M.ID, d.Req.Purpose) != ""
		for i := range d.Runtimes {
			d.Runtimes[i].Checked = d.Runtimes[i].Checked && !d.New
		}
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	u.render(w, r, status, "connect", &page{Title: "Connect a computer · Agora", Frame: "site", Narrow: true, Data: d})
}

// connectRuntimes offers a starter agent for each CLI the computer has,
// ticked unless the member already has an agent for it.
func (u *UI) connectRuntimes(r *http.Request, v *viewer, rts []string) []connectRuntime {
	agents, _ := u.listAgents(r)
	var out []connectRuntime
	for _, rt := range rts {
		cr := connectRuntime{ID: rt, Name: runtimeNames[rt], Checked: true}
		if rtm, ok := runtimeLabel(rt); ok {
			cr.Label = rtm
		}
		for _, a := range agents {
			if a.Owner.ID == v.M.ID && a.Runtime == rt && a.Status == "active" {
				cr.Existing, cr.Checked = "@"+a.Handle, false
				break
			}
		}
		out = append(out, cr)
	}
	return out
}

func runtimeLabel(id string) (string, bool) {
	for _, rt := range api.Runtimes {
		if rt.ID == id {
			return rt.Name, true
		}
	}
	return "", false
}

// decideConnect is the approval form: action=approve|deny.
func (u *UI) decideConnect(w http.ResponseWriter, r *http.Request, v *viewer) {
	_ = r.ParseForm()
	code := normalizeUserCode(r.PostFormValue("code"))
	if code == "" {
		u.renderConnect(w, r, v, http.StatusUnprocessableEntity, "", "Enter the 8-letter code your terminal shows, like BCDF-GHJK.")
		return
	}
	if r.PostFormValue("action") == "" {
		// The code-entry form: show that request.
		http.Redirect(w, r, "/connect?code="+url.QueryEscape(code), http.StatusSeeOther)
		return
	}
	ctx := r.Context()
	c, err := u.st.ConnectRequestByCode(ctx, code)
	if errors.Is(err, store.ErrNotFound) {
		u.renderConnect(w, r, v, http.StatusNotFound, code, "")
		return
	} else if err != nil {
		u.serverError(w, r, err)
		return
	}
	if c.Status != "pending" || c.Expired(time.Now()) {
		u.renderConnect(w, r, v, http.StatusConflict, code, "")
		return
	}
	if r.PostFormValue("action") != "approve" {
		if err := u.st.DecideConnectRequest(ctx, c.ID, v.M.ID, false, nil, ""); err != nil && !errors.Is(err, store.ErrNotFound) {
			u.serverError(w, r, err)
			return
		}
		http.Redirect(w, r, "/connect?code="+url.QueryEscape(code), http.StatusSeeOther)
		return
	}
	// Starter agents, for the CLIs this computer has and the person ticked.
	// A session key (kolo mcp setup) makes none.
	var made []string
	var problems []string
	picked := r.PostForm["agent"]
	for _, rt := range c.Runtimes {
		if !slices.Contains(picked, rt) || c.Purpose == store.ConnectMCP {
			continue
		}
		name := cleanText(r.PostFormValue("name_"+rt), 40)
		if name == "" {
			name = runtimeNames[rt]
		}
		h, msg := u.createStarterAgent(r, v, rt, name)
		if h != "" {
			made = append(made, h)
		} else {
			problems = append(problems, name+": "+msg)
		}
	}
	host := slugPart(c.Hostname, 25)
	if host == "" {
		host = slugPart(c.Name, 25)
	}
	label := "runner"
	if host != "" {
		label = "runner-" + host
	}
	if c.Purpose == store.ConnectMCP {
		// The person's sessions there are @handle/<name>: the name kolo
		// mcp setup sent (the computer's short name by default).
		label = slugPart(c.Name, 32)
		if label == "" {
			label = slugPart(c.Hostname, 32)
		}
		if label == "" {
			label = "session"
		}
	}
	if err := u.st.DecideConnectRequest(ctx, c.ID, v.M.ID, true, made, label); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			u.renderConnect(w, r, v, http.StatusConflict, code, "")
			return
		}
		u.serverError(w, r, err)
		return
	}
	if len(problems) > 0 {
		u.log.Warn("connect: starter agents", "member", v.M.Handle, "problems", strings.Join(problems, "; "))
	}
	http.Redirect(w, r, "/connect?code="+url.QueryEscape(code), http.StatusSeeOther)
}

// createStarterAgent creates an agent with default settings, trying a few
// handles. It returns the handle, or "" and why.
func (u *UI) createStarterAgent(r *http.Request, v *viewer, rt, name string) (string, string) {
	base := slugPart(name, 24)
	if base == "" {
		base = rt
	}
	tries := []string{base}
	if own := slugPart(v.M.Handle, 24); own != "" {
		tries = append(tries, slugPart(base+"-"+own, 24))
	}
	for i := 2; i <= 9; i++ {
		s := fmt.Sprintf("-%d", i)
		tries = append(tries, strings.Trim(base[:min(len(base), 24-len(s))], "-")+s)
	}
	msg := ""
	for _, h := range tries {
		res := u.apiCall(r, "POST", "/api/v1/agents", map[string]any{"handle": h, "name": name, "runtime": rt})
		if res.OK() {
			var out struct {
				Agent apiAgent `json:"agent"`
			}
			_ = res.Decode(&out)
			if out.Agent.Handle != "" {
				return out.Agent.Handle, ""
			}
			return h, ""
		}
		msg = res.Message()
		if res.Status != http.StatusConflict && res.Status != http.StatusBadRequest {
			break
		}
	}
	return "", msg
}

// --- the install script ---

// installScript is served at /install: it installs kolo for this computer
// from /downloads, checks it against SHA256SUMS, and runs `kolo connect`.
const installScript = `#!/bin/sh
# Install kolo and connect this computer to Agora at __BASE__.
#   curl -fsSL __BASE__/install | sh
# Extra arguments go to kolo connect, e.g.  | sh -s -- --no-service
set -eu

BASE='__BASE__'

say() { printf '%s\n' "$*"; }
die() { printf 'kolo install: %s\n' "$*" >&2; exit 1; }

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) die "this script supports macOS and Linux only" ;;
esac
case "$(uname -m)" in
  arm64 | aarch64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *) die "unsupported CPU $(uname -m)" ;;
esac
command -v curl >/dev/null 2>&1 || die "curl is required"

file="kolo-$os-$arch"
tmp=$(mktemp -d 2>/dev/null || mktemp -d -t kolo)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "Downloading $file from $BASE ..."
curl -fsSL -o "$tmp/$file" "$BASE/downloads/$file" || die "could not download $BASE/downloads/$file"
curl -fsSL -o "$tmp/SHA256SUMS" "$BASE/downloads/SHA256SUMS" || die "could not download the checksums"

want=$(awk -v f="$file" '$2 == f { print $1 }' "$tmp/SHA256SUMS")
[ -n "$want" ] || die "no checksum listed for $file"
if command -v shasum >/dev/null 2>&1; then
  got=$(shasum -a 256 "$tmp/$file" | awk '{ print $1 }')
elif command -v sha256sum >/dev/null 2>&1; then
  got=$(sha256sum "$tmp/$file" | awk '{ print $1 }')
else
  die "need shasum or sha256sum to check the download"
fi
[ "$got" = "$want" ] || die "checksum mismatch for $file (got $got, expected $want); nothing was installed"

if [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
  dir=/usr/local/bin
else
  dir="$HOME/.local/bin"
  mkdir -p "$dir"
fi
cp "$tmp/$file" "$dir/kolo.new"
chmod 0755 "$dir/kolo.new"
mv -f "$dir/kolo.new" "$dir/kolo"
say "Installed kolo to $dir/kolo"
case ":$PATH:" in
  *":$dir:"*) ;;
  *)
    case "${SHELL:-}" in
      */zsh) rc="${ZDOTDIR:-$HOME}/.zshrc" ;;
      */bash) rc="$HOME/.bashrc" ;;
      *) rc="" ;;
    esac
    line="export PATH=\"$dir:\$PATH\""
    if [ -z "$rc" ]; then
      say "Note: $dir is not on your PATH. Add it in your shell's settings to use kolo by name."
    elif { [ -f "$rc" ] && grep -qF "$line" "$rc"; } || printf '\n# kolo\n%s\n' "$line" >> "$rc"; then
      say "Added $dir to your PATH in $rc. Open a new terminal to use kolo by name."
    else
      say "Note: $dir is not on your PATH. Add it with:  echo '$line' >> $rc"
    fi ;;
esac

say ""
if (exec </dev/tty) 2>/dev/null; then
  exec "$dir/kolo" connect "$BASE" "$@" </dev/tty
fi
exec "$dir/kolo" connect "$BASE" "$@"
`

// serveInstall is GET /install. It needs no sign-in.
func (u *UI) serveInstall(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(strings.ReplaceAll(installScript, "__BASE__", u.cfg.BaseURL)))
}

// InstallCommand is the one line people paste.
func (u *UI) InstallCommand() string { return "curl -fsSL " + u.cfg.BaseURL + "/install | sh" }
