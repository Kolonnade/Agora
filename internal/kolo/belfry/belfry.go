// Package belfry is kolo's client for Belfry's local tier (0179, 0180):
// HTTP over the Unix socket of the Mac's Belfry host, same user only.
// kolo uses it to run each live runtime host in a Belfry terminal the
// owner can watch, to keep within Belfry's terminal limits, and to find
// the web UI's address for a watch link.
//
// The routes are Belfry's (docs/batty-integration.md "Local tier",
// "Limits", "Descriptions", "Clients and tags"). kolo calls itself
// client "kolo" and never touches another client's terminals.
package belfry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Kolonnade/Klimax/peercred"
)

// ClientName is the name kolo creates terminals as (Belfry-Client).
const ClientName = "kolo"

// Client talks to one Belfry host's local tier.
type Client struct {
	// Socket is the local tier's Unix socket.
	Socket string
	// Name is the Belfry-Client name (default ClientName).
	Name string
	// SkipPeerCheck turns off the same-user check (tests on systems
	// without peer credentials).
	SkipPeerCheck bool

	http *http.Client
}

// New makes a client for the socket path. It doesn't connect.
func New(socket string) *Client {
	c := &Client{Socket: socket, Name: ClientName}
	c.http = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			conn, err := d.DialContext(ctx, "unix", c.Socket)
			if err != nil {
				return nil, err
			}
			if c.SkipPeerCheck {
				return conn, nil
			}
			uc, ok := conn.(*net.UnixConn)
			if !ok {
				conn.Close()
				return nil, errors.New("belfry: not a Unix socket")
			}
			// Same user only: a secret or argv never reaches another
			// user's server.
			if uid, err := peercred.UID(uc); err != nil || uid != os.Getuid() {
				conn.Close()
				return nil, fmt.Errorf("belfry: the socket's server runs as uid %d, not this user (%v)", uid, err)
			}
			return conn, nil
		},
		MaxIdleConns:    4,
		IdleConnTimeout: 30 * time.Second,
	}, Timeout: 30 * time.Second}
	return c
}

// Candidates are the local-tier sockets kolo looks for, in order:
// BELFRY_SOCKET, then Belfry's prod instance, then Belfry Beta.
func Candidates() []string {
	var out []string
	if s := os.Getenv("BELFRY_SOCKET"); s != "" {
		out = append(out, s)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return out
	}
	if runtime.GOOS != "darwin" {
		dir := filepath.Join(home, ".local", "share", "belfry", "instances")
		return append(out,
			filepath.Join(dir, "prod", "data", "run", "belfry.sock"),
			filepath.Join(dir, "beta", "data", "run", "belfry.sock"))
	}
	sup := filepath.Join(home, "Library", "Application Support")
	out = append(out,
		filepath.Join(sup, "co.sstools.Belfry", "run", "belfry.sock"),
		filepath.Join(sup, "Belfry", "run", "belfry.sock"),
		filepath.Join(sup, "co.sstools.Belfry.beta", "run", "belfry.sock"))
	return out
}

// Find returns a client for the first candidate socket whose server
// answers, or an error saying none did.
func Find(ctx context.Context, candidates []string) (*Client, Info, error) {
	var why []string
	for _, s := range candidates {
		if err := checkFolder(s); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				why = append(why, err.Error())
			}
			continue
		}
		c := New(s)
		ictx, cancel := context.WithTimeout(ctx, 5*time.Second)
		info, err := c.Info(ictx)
		cancel()
		if err != nil {
			why = append(why, s+": "+err.Error())
			continue
		}
		return c, info, nil
	}
	if len(why) == 0 {
		return nil, Info{}, errors.New("no Belfry local tier on this computer")
	}
	return nil, Info{}, errors.New("no Belfry local tier answered: " + strings.Join(why, "; "))
}

// checkFolder: the socket exists and its folder is the user's and open to
// no one else, as Belfry's own client checks.
func checkFolder(sock string) error {
	if _, err := os.Stat(sock); err != nil {
		return err
	}
	fi, err := os.Stat(filepath.Dir(sock))
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s: its folder is writable by others", sock)
	}
	return nil
}

// Info is GET /v1/info, the parts kolo reads.
type Info struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Instance     string   `json:"instance"`
	InstanceID   string   `json:"instanceID"`
}

// Has reports whether the server lists capability c.
func (i Info) Has(c string) bool {
	for _, x := range i.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

// Status is GET /v1/local/status, the parts kolo reads.
type Status struct {
	Version string `json:"version"`
	Variant string `json:"variant"`
	// Origin is the web UI's origin: https://<tailnet name>:<port>, or
	// the loopback URL when the server is local-only.
	Origin     string `json:"origin"`
	InstanceID string `json:"instanceID"`
	Ports      struct {
		Web     int `json:"web"`
		Tailnet int `json:"tailnet"`
	} `json:"ports"`
}

// Usage is TerminalUsage: the caller's counts and limits.
type Usage struct {
	Active           int `json:"active"`
	ActiveLimit      int `json:"activeLimit"`
	AgentActive      int `json:"agentActive"`
	AgentLimit       int `json:"agentLimit"`
	CreatesRemaining int `json:"createsRemaining"`
	RefillSeconds    int `json:"refillSeconds"`
	Server           struct {
		Active int `json:"active"`
		Limit  int `json:"limit"`
	} `json:"server"`
}

// Full says why an agent create would be refused now, or "".
func (u Usage) Full() string {
	switch {
	case u.AgentLimit > 0 && u.AgentActive >= u.AgentLimit:
		return fmt.Sprintf("agent terminals at Belfry's limit (%d of %d)", u.AgentActive, u.AgentLimit)
	case u.ActiveLimit > 0 && u.Active >= u.ActiveLimit:
		return fmt.Sprintf("terminals at Belfry's limit for kolo (%d of %d)", u.Active, u.ActiveLimit)
	case u.Server.Limit > 0 && u.Server.Active >= u.Server.Limit:
		return fmt.Sprintf("Belfry's server is full (%d of %d)", u.Server.Active, u.Server.Limit)
	}
	return ""
}

// CreateRequest is LocalCreateRequest (POST /v1/local/terminals): argv,
// env and cwd are used verbatim.
type CreateRequest struct {
	Arguments        []string          `json:"arguments"`
	Environment      map[string]string `json:"environment"`
	WorkingDirectory string            `json:"workingDirectory,omitempty"`
	DisplayName      string            `json:"displayName,omitempty"`
	Columns          int               `json:"columns"`
	Rows             int               `json:"rows"`
	PixelWidth       int               `json:"pixelWidth"`
	PixelHeight      int               `json:"pixelHeight"`
	Labels           map[string]string `json:"labels"`
	Kind             string            `json:"kind"`
	ControllerPolicy string            `json:"controllerPolicy"`
	ExportSecrets    []string          `json:"exportSecrets"`
	Purpose          string            `json:"purpose,omitempty"`
	Tags             []string          `json:"tags"`
	Description      string            `json:"description,omitempty"`
}

// Terminal is TerminalInfo, the parts kolo reads.
type Terminal struct {
	ID           string            `json:"id"`
	Title        string            `json:"title"`
	Command      string            `json:"command"`
	Pid          int               `json:"pid"`
	Client       string            `json:"client"`
	Labels       map[string]string `json:"labels"`
	Tags         []string          `json:"tags"`
	Description  string            `json:"description"`
	Purpose      string            `json:"purpose"`
	State        State             `json:"state"`
	CreatedAt    *time.Time        `json:"createdAt"`
	LastOutputAt *time.Time        `json:"lastOutputAt"`
	Creator      *struct {
		Type   string `json:"type"`
		Client string `json:"client"`
	} `json:"creator"`
}

// State is a terminal's state: {"running":{}} or {"exited":{...}}.
type State struct {
	Running bool
	Exited  bool
	Code    int
}

func (s *State) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		// A plain string, as some versions write it.
		var str string
		if json.Unmarshal(b, &str) == nil {
			s.Running = str == "running"
			s.Exited = strings.HasPrefix(str, "exited")
			return nil
		}
		return err
	}
	if _, ok := m["running"]; ok {
		s.Running = true
	}
	if raw, ok := m["exited"]; ok {
		s.Exited = true
		var e struct {
			Code int `json:"code"`
			X    int `json:"_0"`
		}
		if json.Unmarshal(raw, &e) == nil {
			s.Code = e.Code + e.X
		}
	}
	return nil
}

// Secrets are a created terminal's per-process secrets, for its creator
// only. kolo keeps them in memory and never writes them anywhere.
type Secrets struct {
	Control string `json:"control"`
	Status  string `json:"status"`
}

// Created is CreatedTerminal: the terminal plus its secrets and the
// caller's usage after the create.
type Created struct {
	Terminal
	Secrets Secrets `json:"secrets"`
	Usage   *Usage  `json:"usage"`
}

// LimitError is a create Belfry refused for a limit: 429 terminal limit
// (any scope; one kolo doesn't know is a generic limit), 429 create rate
// (RetryAfter), or 503 server at capacity.
type LimitError struct {
	Status     int
	Message    string
	Scope      string
	Limit      int
	Active     int
	RetryAfter time.Duration
}

func (e *LimitError) Error() string {
	switch {
	case e.RetryAfter > 0:
		return fmt.Sprintf("belfry: %s; retry in %s", e.Message, e.RetryAfter)
	case e.Scope != "":
		return fmt.Sprintf("belfry: %s (%s: %d of %d)", e.Message, e.Scope, e.Active, e.Limit)
	}
	return "belfry: " + e.Message
}

// Rate reports whether the refusal is the create rate (wait, then retry)
// rather than a count of terminals (free one, then retry).
func (e *LimitError) Rate() bool { return e.RetryAfter > 0 }

// StatusError is any other error answer.
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string { return fmt.Sprintf("belfry: %d %s", e.Status, e.Message) }

// IsNotFound reports a 404 (no such terminal, or forgotten).
func IsNotFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == http.StatusNotFound
}

// IsUnreachable reports an error from not reaching Belfry's socket at
// all (0196): Belfry isn't running (the socket is gone) or nothing
// listens on it. It is not a refusal from a running Belfry.
func IsUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var se *StatusError
	if errors.As(err, &se) {
		return false
	}
	var oe *net.OpError
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.As(err, &oe) && oe.Op == "dial"
}

// IsConflict reports a 409 (not permitted, or the terminal has exited).
func IsConflict(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Status == http.StatusConflict
}

func (c *Client) do(ctx context.Context, method, path string, secret string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://belfry"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Belfry-Client", orStr(c.Name, ClientName))
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if secret != "" {
		req.Header.Set("Belfry-Secret", secret)
	}
	if c.http == nil {
		*c = *New(c.Socket)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode/100 == 2 {
		if out != nil && len(b) > 0 {
			return json.Unmarshal(b, out)
		}
		return nil
	}
	var e struct {
		Error             string `json:"error"`
		Limit             int    `json:"limit"`
		Active            int    `json:"active"`
		Scope             string `json:"scope"`
		RetryAfterSeconds int    `json:"retryAfterSeconds"`
	}
	_ = json.Unmarshal(b, &e)
	msg := orStr(e.Error, strings.TrimSpace(string(b)))
	if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable {
		le := &LimitError{Status: res.StatusCode, Message: orStr(msg, http.StatusText(res.StatusCode)), Scope: e.Scope, Limit: e.Limit, Active: e.Active}
		if e.RetryAfterSeconds > 0 {
			le.RetryAfter = time.Duration(e.RetryAfterSeconds) * time.Second
		} else if ra, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && ra > 0 {
			le.RetryAfter = time.Duration(ra) * time.Second
		}
		return le
	}
	return &StatusError{Status: res.StatusCode, Message: msg}
}

// Info is GET /v1/info.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var i Info
	err := c.do(ctx, "GET", "/v1/info", "", nil, &i)
	return i, err
}

// Status is GET /v1/local/status.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, "GET", "/v1/local/status", "", nil, &s)
	return s, err
}

// Usage is GET /v1/local/usage: kolo's counts and limits.
func (c *Client) Usage(ctx context.Context) (Usage, error) {
	var u Usage
	err := c.do(ctx, "GET", "/v1/local/usage", "", nil, &u)
	return u, err
}

// Create is POST /v1/local/terminals.
func (c *Client) Create(ctx context.Context, req CreateRequest) (Created, error) {
	var out Created
	if req.Labels == nil {
		req.Labels = map[string]string{}
	}
	if req.Environment == nil {
		req.Environment = map[string]string{}
	}
	if req.Tags == nil {
		req.Tags = []string{}
	}
	if req.ExportSecrets == nil {
		req.ExportSecrets = []string{}
	}
	err := c.do(ctx, "POST", "/v1/local/terminals", "", req, &out)
	return out, err
}

// Terminals is GET /v1/terminals filtered by client, labels and tags.
func (c *Client) Terminals(ctx context.Context, client string, labels map[string]string, tags []string) ([]Terminal, error) {
	q := url.Values{}
	if client != "" {
		q.Set("client", client)
	}
	for k, v := range labels {
		q.Add("label", k+"="+v)
	}
	for _, t := range tags {
		q.Add("tag", t)
	}
	path := "/v1/terminals"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out []Terminal
	err := c.do(ctx, "GET", path, "", nil, &out)
	return out, err
}

// Terminal is GET /v1/terminals/{id}: the terminal while Belfry lists it.
// running is false once it has exited, is lost or unknown.
func (c *Client) Terminal(ctx context.Context, id string) (t *Terminal, running bool, err error) {
	var out struct {
		State    string    `json:"state"`
		Terminal *Terminal `json:"terminal"`
	}
	if err := c.do(ctx, "GET", "/v1/terminals/"+url.PathEscape(id), "", nil, &out); err != nil {
		return nil, false, err
	}
	return out.Terminal, out.State == "running", nil
}

// SetDescription is PATCH /v1/local/terminals/{id}/description, with the
// control secret (kolo's terminals are creatorOnly).
func (c *Client) SetDescription(ctx context.Context, id, secret, text string) error {
	return c.do(ctx, "PATCH", "/v1/local/terminals/"+url.PathEscape(id)+"/description", secret, map[string]any{"description": text}, nil)
}

// Signal is POST /v1/local/terminals/{id}/signal.
func (c *Client) Signal(ctx context.Context, id, secret string, sig int) error {
	return c.do(ctx, "POST", "/v1/local/terminals/"+url.PathEscape(id)+"/signal", secret, map[string]any{"signal": sig}, nil)
}

// Close is DELETE /v1/terminals/{id}: Belfry sends SIGHUP, then TERM and
// KILL.
func (c *Client) Close(ctx context.Context, id string) error {
	err := c.do(ctx, "DELETE", "/v1/terminals/"+url.PathEscape(id), "", nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// Forget is POST /v1/terminals/{id}/forget: drops an exited terminal.
func (c *Client) Forget(ctx context.Context, id string) error {
	err := c.do(ctx, "POST", "/v1/terminals/"+url.PathEscape(id)+"/forget", "", nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// WatchURL is the web UI's observer link for terminal id, from the
// server's origin: https://<tailnet name>:<port>/#/t/<id>/observer. It
// is "" when the server has no web origin, or only a loopback one (a
// local-only Belfry): Agora links only to tailnet hosts (0182).
func WatchURL(origin, id string) string {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	if origin == "" || id == "" {
		return ""
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return ""
	}
	return origin + "/#/t/" + url.PathEscape(id) + "/observer"
}

var tagRE = regexp.MustCompile(`[^a-z0-9._-]+`)

// Tag makes s a valid Belfry tag or label key: [a-z0-9._-], 1 to 64
// bytes ("" when nothing is left).
func Tag(s string) string {
	t := tagRE.ReplaceAllString(strings.ToLower(s), "-")
	t = strings.Trim(t, "-")
	if len(t) > 64 {
		t = strings.TrimRight(t[:64], "-")
	}
	return t
}

// Description makes s a valid terminal description: one line, 1 to 256
// bytes of UTF-8, control characters (Cc) and U+2028/U+2029 dropped,
// runs of space collapsed ("" when nothing is left).
func Description(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case r == utf8.RuneError, r == ' ', r == ' ', unicode.Is(unicode.Cc, r), r == ' ' && false:
			r = ' '
		}
		if unicode.IsSpace(r) {
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = true
			continue
		}
		space = false
		b.WriteRune(r)
	}
	return Cut(strings.TrimSpace(b.String()), 256)
}

// LabelValue makes s a valid label value: at most 256 bytes, no control
// characters.
func LabelValue(s string) string {
	return Description(s)
}

// Cut shortens s to at most n bytes on a rune boundary, ending with "…"
// when it cut.
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const ell = "…"
	end := n - len(ell)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return strings.TrimSpace(s[:end]) + ell
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Output is GET /v1/terminals/{id}/output?lines=N: the terminal's recent
// output as plain text (untrusted data: what a program printed).
func (c *Client) Output(ctx context.Context, id string, lines int) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	err := c.do(ctx, "GET", "/v1/terminals/"+url.PathEscape(id)+"/output?lines="+strconv.Itoa(max(lines, 1)), "", nil, &out)
	return out.Text, err
}
