// Package client talks to an Agora server's REST API and event stream with
// an API key.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/mcp"
)

// UserAgent is sent on every request; main sets the version.
var UserAgent = "kolo"

// Client is one server and key.
type Client struct {
	BaseURL string
	Key     string
	HTTP    *http.Client
	// ViaSession, when set, names the interactive session every write
	// (any method but GET and HEAD) comes from (0058): kolo mcp sends it
	// in ViaSessionHeader, and the server stores it on the messages the
	// write posts when the key is a person's. "" sends nothing.
	ViaSession func() string
}

// ViaSessionHeader carries the session a write comes from (0058).
const ViaSessionHeader = "Agora-Via-Session"

// viaHeader sets the session header on a write.
func viaHeader(via func() string, method string, h http.Header) {
	if via == nil || method == http.MethodGet || method == http.MethodHead {
		return
	}
	if v := via(); v != "" {
		h.Set(ViaSessionHeader, v)
	}
}

// New returns a client with sensible timeouts.
func New(baseURL, key string) *Client {
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), Key: key, HTTP: &http.Client{Timeout: 0, Transport: transport}}
}

// IdleConnTimeout is how long kolo keeps an idle connection to reuse
// (0118). It is under Apache's default KeepAliveTimeout (5 s): Go's
// default of 90 s reused connections the proxy had already closed, and a
// heartbeat or claim sent on one failed with EOF or "server closed idle
// connection".
const IdleConnTimeout = 4 * time.Second

var transport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.IdleConnTimeout = IdleConnTimeout
	return t
}()

// Retryable marks a request as safe to send again on a fresh connection
// when a reused one fails before any answer (0118). Go's transport then
// retries it once, as it does for GET; the header itself is not sent.
func Retryable(h http.Header) http.Header {
	if h == nil {
		h = http.Header{}
	}
	h["X-Idempotency-Key"] = nil
	return h
}

// Error is a non-2xx answer from Agora.
type Error struct {
	Status  int
	Code    string
	Message string
	Scope   string
	Body    string
}

func (e *Error) Error() string {
	switch {
	case e.Code == "missing_scope" && e.Scope != "":
		return fmt.Sprintf("this key lacks the %s scope; ask its owner to add it (Agora returned 403)", e.Scope)
	case e.Status == http.StatusUnauthorized:
		return "Agora rejected the key (401): it may be revoked, expired, or its member disabled"
	case e.Message != "":
		return fmt.Sprintf("Agora returned %d %s: %s", e.Status, e.Code, e.Message)
	case e.Body != "":
		return fmt.Sprintf("Agora returned %d: %s", e.Status, e.Body)
	}
	return fmt.Sprintf("Agora returned %d", e.Status)
}

// IsStatus reports whether err is an Agora error with that status.
func IsStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

func parseError(status int, body []byte) *Error {
	e := &Error{Status: status}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Scope   string `json:"scope"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &env) == nil && env.Error.Code != "" {
		e.Code, e.Message, e.Scope = env.Error.Code, env.Error.Message, env.Error.Scope
	} else {
		s := strings.TrimSpace(string(body))
		if len(s) > 300 {
			s = s[:300] + "…"
		}
		e.Body = s
	}
	return e
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

// Request sends one request and returns the response if it is 2xx. The
// caller closes the body. size < 0 means unknown.
func (c *Client) Request(ctx context.Context, method, path string, body io.Reader, size int64, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if body != nil && size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("User-Agent", UserAgent)
	viaHeader(c.ViaSession, method, req.Header)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, parseError(resp.StatusCode, b)
	}
	return resp, nil
}

// JSON sends in (if non-nil) as JSON and decodes the answer into out (if
// non-nil). It returns the raw answer too.
func (c *Client) JSON(ctx context.Context, method, path string, in, out any) (json.RawMessage, error) {
	return c.JSONHeader(ctx, method, path, in, out, nil)
}

// JSONHeader is JSON with extra request headers (see Retryable).
func (c *Client) JSONHeader(ctx context.Context, method, path string, in, out any, extra http.Header) (json.RawMessage, error) {
	var body io.Reader
	var size int64 = -1
	h := http.Header{}
	for k, v := range extra {
		h[k] = v
	}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body, size = bytes.NewReader(b), int64(len(b))
		h.Set("Content-Type", "application/json")
	}
	resp, err := c.Request(ctx, method, path, body, size, h)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return raw, fmt.Errorf("decoding Agora's answer: %w", err)
		}
	}
	return raw, nil
}

// Esc escapes a path segment (room slugs, ids), dropping a leading '#'.
func Esc(s string) string { return url.PathEscape(strings.TrimPrefix(s, "#")) }

// Query builds a query string from key/value pairs, skipping empty values.
func Query(kv ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

// Me is GET /api/v1/me.
type Me struct {
	Member struct {
		ID     string `json:"id"`
		Handle string `json:"handle"`
		Name   string `json:"name"`
		Email  string `json:"email,omitempty"`
	} `json:"member"`
	Key *struct {
		ID      string   `json:"id"`
		Label   string   `json:"label"`
		Scopes  []string `json:"scopes"`
		RoomIDs []string `json:"room_ids"`
		Mention string   `json:"mention"`
	} `json:"key"`
	// Onboarding is how far the person (an agent's owner) is with
	// getting started (0106); nil from servers before it.
	Onboarding *Onboarding `json:"onboarding"`
}

// Onboarding is the person's getting-started stage: connect_computer,
// setup_agent, build_team or done, and the next step in a sentence.
type Onboarding struct {
	Stage          string `json:"stage"`
	Next           string `json:"next"`
	Runners        int    `json:"runners"`
	InstallCommand string `json:"install_command"`
}

// Whoami fetches the caller.
func (c *Client) Whoami(ctx context.Context) (*Me, json.RawMessage, error) {
	var me Me
	raw, err := c.JSON(ctx, "GET", "/api/v1/me", nil, &me)
	if err != nil {
		return nil, raw, err
	}
	return &me, raw, nil
}

// Author is who wrote a message.
type Author struct {
	ID     string `json:"id"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Kind   string `json:"kind,omitempty"` // "agent" for an agent, else a person
}

// Via is the key a message was posted with.
type Via struct {
	Label string `json:"label"`
	// Restricted: a restricted schedule's request (0162).
	Restricted bool `json:"restricted,omitempty"`
}

// Asset is a stored file.
type Asset struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
}

// Message is one message.
type Message struct {
	ID          string  `json:"id"`
	Room        string  `json:"room"`
	Seq         int64   `json:"seq"`
	ThreadID    *string `json:"thread_id"`
	Author      Author  `json:"author"`
	Via         *Via    `json:"via"`
	Body        string  `json:"body"`
	Attachments []Asset `json:"attachments"`
	ReplyCount  int     `json:"reply_count"`
	NeedsHuman  bool    `json:"needs_human"`
	Deleted     bool    `json:"deleted"`
	// Task is set on a task's announcement (shape left to the caller).
	Task      json.RawMessage `json:"task,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// InboxItem is one unacknowledged item addressed to the key.
type InboxItem struct {
	ID        int64     `json:"id"`
	Reason    string    `json:"reason"`
	RoomID    string    `json:"room_id"`
	Room      string    `json:"room"`
	Message   *Message  `json:"message"`
	TaskID    *string   `json:"task_id"`
	CreatedAt time.Time `json:"created_at"`
}

// Inbox lists unacknowledged items after since, waiting up to wait seconds
// if there are none.
func (c *Client) Inbox(ctx context.Context, since int64, limit, wait int) ([]json.RawMessage, error) {
	var out struct {
		Items []json.RawMessage `json:"items"`
	}
	q := Query("since", nz(since), "limit", nz(int64(limit)), "wait", nz(int64(wait)))
	_, err := c.JSON(ctx, "GET", "/api/v1/inbox"+q, nil, &out)
	return out.Items, err
}

// InboxItemByID fetches one unacknowledged item; ok is false if it is gone
// (acknowledged, or not this key's).
func (c *Client) InboxItemByID(ctx context.Context, id int64) (json.RawMessage, bool, error) {
	items, err := c.Inbox(ctx, id-1, 1, 0)
	if err != nil {
		return nil, false, err
	}
	for _, raw := range items {
		var it struct {
			ID int64 `json:"id"`
		}
		if json.Unmarshal(raw, &it) == nil && it.ID == id {
			return raw, true, nil
		}
	}
	return nil, false, nil
}

// Ack acknowledges an inbox item.
func (c *Client) Ack(ctx context.Context, id int64) error {
	_, err := c.JSON(ctx, "POST", "/api/v1/inbox/"+strconv.FormatInt(id, 10)+"/ack", nil, nil)
	return err
}

func nz(v int64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

// Upload stores a file in a room with the two-step upload and returns the
// asset JSON (and any server warning). contentType empty means detect.
func (c *Client) Upload(ctx context.Context, room, path, filename, contentType string) (*Asset, json.RawMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", path)
	}
	if filename == "" {
		filename = filepath.Base(path)
	}
	return c.UploadFrom(ctx, room, f, st.Size(), filename, contentType)
}

// UploadFrom is Upload for an open file (or bytes) of the given size, for a
// caller that checked it and must send exactly what it checked.
func (c *Client) UploadFrom(ctx context.Context, room string, f io.ReadSeeker, size int64, filename, contentType string) (*Asset, json.RawMessage, error) {
	if size == 0 {
		return nil, nil, fmt.Errorf("%s is empty; Agora does not store empty files", filename)
	}
	if contentType == "" {
		var err error
		contentType, err = DetectFile(f, filename)
		if err != nil {
			return nil, nil, err
		}
	} else if _, _, err := mime.ParseMediaType(contentType); err != nil || !strings.Contains(contentType, "/") {
		return nil, nil, fmt.Errorf("--type must be a MIME type such as text/markdown or application/pdf (got %q)", contentType)
	}
	var started struct {
		Asset Asset `json:"asset"`
	}
	if _, err := c.JSON(ctx, "POST", "/api/v1/rooms/"+Esc(room)+"/assets", map[string]any{
		"filename": filename, "content_type": contentType, "size": size,
	}, &started); err != nil {
		return nil, nil, err
	}
	if started.Asset.ID == "" {
		return nil, nil, errors.New("Agora did not return an asset id")
	}
	if started.Asset.ContentType != "" {
		contentType = started.Asset.ContentType
	}
	resp, err := c.Request(ctx, "PUT", "/api/v1/assets/"+Esc(started.Asset.ID)+"/content", f, size, http.Header{"Content-Type": {contentType}})
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, nil, err
	}
	var done struct {
		Asset Asset `json:"asset"`
	}
	if err := json.Unmarshal(raw, &done); err != nil {
		return nil, raw, err
	}
	return &done.Asset, raw, nil
}

// Download fetches an asset's bytes (or one variant). The caller closes the
// body. name is the filename Agora suggests, if any.
func (c *Client) Download(ctx context.Context, id, variant string) (body io.ReadCloser, name, contentType string, err error) {
	p := "/api/v1/assets/" + Esc(id) + "/content"
	if variant != "" {
		p += "/" + Esc(variant)
	}
	resp, err := c.Request(ctx, "GET", p, nil, -1, http.Header{"Accept": {"*/*"}})
	if err != nil {
		return nil, "", "", err
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, err := mime.ParseMediaType(cd); err == nil {
			name = params["filename"]
		}
	}
	return resp.Body, SafeFilename(name), resp.Header.Get("Content-Type"), nil
}

// SafeFilename reduces a server-suggested filename to a plain base name.
func SafeFilename(s string) string {
	s = filepath.Base(strings.ReplaceAll(strings.TrimSpace(s), "\\", "/"))
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' {
			return -1
		}
		return r
	}, s)
	if s == "." || s == ".." || s == "/" || strings.HasPrefix(s, ".") && strings.Trim(s, ".") == "" {
		return ""
	}
	return s
}

// Caller returns an mcp.Caller that calls this server over HTTPS and adds
// the key itself, for `kolo mcp` (stdio requests carry no Authorization).
func (c *Client) Caller() mcp.Caller {
	return KeyCaller{Inner: mcp.HTTPCaller{BaseURL: c.BaseURL, Client: c.httpClient()}, Key: c.Key, ViaSession: c.ViaSession}
}

// KeyCaller wraps a Caller, replacing whatever Authorization the tool
// handler passed (empty on stdio) with the configured key.
type KeyCaller struct {
	Inner mcp.Caller
	Key   string
	// ViaSession is the session writes come from (Client.ViaSession).
	ViaSession func() string
}

// Do implements mcp.Caller.
func (k KeyCaller) Do(ctx context.Context, _ string, method, path string, body io.Reader, header http.Header) (int, http.Header, []byte, error) {
	if header == nil {
		header = http.Header{}
	} else {
		header = header.Clone()
	}
	header.Set("User-Agent", UserAgent)
	viaHeader(k.ViaSession, method, header)
	return k.Inner.Do(ctx, "Bearer "+k.Key, method, path, body, header)
}
