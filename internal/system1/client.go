// Package system1 routes room messages to hosted agents with a fast System 1
// classifier (Laya, served by laya-server) when nobody was @mentioned.
//
// The approach follows System 1 Arcade: code works out what it can (who was
// named, who spoke last, whether the message is a question), states the
// conclusions in short sentences, asks Laya one typed question per short
// state, and decides in code from the ranked answers. See
// docs/system1-routing.md for the measurements behind every prompt.
package system1

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Question is a typed question in Laya's wire format: "choice" with
// criteria (option name to option text), or "noul" (yes/no).
type Question struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
}

// Prompt is one short state and the questions asked about it.
type Prompt struct {
	State     string              `json:"state"`
	Questions map[string]Question `json:"questions"`
}

// Answer is one answered question.
type Answer struct {
	Type          string             `json:"type"`
	Choice        string             `json:"choice,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Noul          float64            `json:"noul"`
}

// P is the probability of option opt (for a noul answer, of "yes").
func (a Answer) P(opt string) float64 {
	if a.Type == "noul" {
		if opt == "no" {
			return 1 - a.Noul
		}
		return a.Noul
	}
	if p, ok := a.Probabilities[opt]; ok {
		return p
	}
	if a.Choice == opt {
		return 1
	}
	return 0
}

// Answers are keyed "prompt.question".
type Answers map[string]Answer

// Asker answers a batch of prompts. *Client is one; tests use fakes.
type Asker interface {
	Ask(ctx context.Context, batch map[string]Prompt) (Answers, error)
}

// Errors a Client returns instead of asking.
var (
	ErrDown = errors.New("system1: model is down")
	ErrBusy = errors.New("system1: too many requests in flight")
	// ErrUnauthorized is a 401 or 403: SYSTEM1_KEY is missing or wrong. It
	// counts as the model being down.
	ErrUnauthorized = errors.New("system1: laya-server refused the key (check SYSTEM1_KEY)")
)

// Client talks to laya-server over HTTP: POST {url}/predict with
// {"batch": {key: {state, questions}}}, GET {url}/health. It caches answers
// (the model is deterministic), caps requests in flight, and after a failure
// stops asking for DownFor so a dead server costs nothing per message.
type Client struct {
	URL     string // base URL, e.g. http://127.0.0.1:8000 or https://proxy/decision (a trailing /predict is accepted)
	Key     string // optional bearer token
	HTTP    *http.Client
	Timeout time.Duration // per request; default 3s
	DownFor time.Duration // how long to stop asking after a failure; default 30s

	gate      chan struct{}
	downUntil atomic.Int64 // unix nanos

	mu    sync.Mutex
	cache map[string]Answer
	Stats Stats
}

// CacheSize bounds the answer cache; it is cleared when full.
const CacheSize = 20000

// NewClient returns a client allowing inflight requests at once. It never
// follows redirects. A key sent over plain HTTP is only sent to a tailnet
// (100.64.0.0/10, fd7a:115c:a1e0::/48), private or loopback address: a
// tailnet name that falls through to public DNS (the peer is not visible
// to this host) must not carry the token across the internet in the clear.
func NewClient(rawURL, key string, inflight int) *Client {
	c := &Client{URL: rawURL, Key: key, gate: make(chan struct{}, max(inflight, 1))}
	c.HTTP = KeyedHTTPClient(rawURL, key, "system1")
	return c
}

// KeyedHTTPClient returns an HTTP client for a private service that is sent
// a bearer key (System 1, Earshot). It never follows redirects, and over
// plain HTTP it only dials a tailnet, private or loopback address, so the
// key never crosses the internet in the clear. label prefixes the refusal.
func KeyedHTTPClient(rawURL, key, label string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if u, err := url.Parse(rawURL); err == nil && u.Scheme == "http" && key != "" {
		d := &net.Dialer{Timeout: 5 * time.Second, Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if ip, err := netip.ParseAddr(host); err != nil || !privateAddr(ip.Unmap()) {
				return fmt.Errorf("%s: refusing to send the key over plain HTTP to %s, which is not a tailnet or private address", label, host)
			}
			return nil
		}}
		tr.DialContext = d.DialContext
		tr.Proxy = nil // a proxy would see the key in the clear
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

var tailnet4, tailnet6 = netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")

func privateAddr(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsPrivate() || tailnet4.Contains(ip) || tailnet6.Contains(ip)
}

func (c *Client) base() string {
	u := strings.TrimRight(c.URL, "/")
	return strings.TrimSuffix(u, "/predict")
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return 3 * time.Second
}

// Up reports whether the client will ask the model (it is not in a
// back-off after a failure).
func (c *Client) Up() bool { return time.Now().UnixNano() >= c.downUntil.Load() }

func (c *Client) markDown() {
	d := c.DownFor
	if d <= 0 {
		d = 30 * time.Second
	}
	c.downUntil.Store(time.Now().Add(d).UnixNano())
}

// Health checks GET /health.
func (c *Client) Health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base()+"/health", nil)
	if err != nil {
		return err
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("system1 health: %s", resp.Status)
	}
	c.downUntil.Store(0)
	return nil
}

func cacheKey(p Prompt, name string, q Question) string {
	b, _ := json.Marshal(struct {
		S string
		N string
		Q Question
	}{p.State, name, q})
	h := sha256.Sum256(b)
	return string(h[:])
}

// Ask answers every question of every prompt, from the cache where it can
// and in one request for the rest.
func (c *Client) Ask(ctx context.Context, batch map[string]Prompt) (Answers, error) {
	out := Answers{}
	need := map[string]Prompt{}
	keys := map[string]string{}
	c.mu.Lock()
	for k, p := range batch {
		for name, q := range p.Questions {
			ck := cacheKey(p, name, q)
			if a, ok := c.cache[ck]; ok {
				out[k+"."+name] = a
				c.Stats.Hits.Add(1)
				continue
			}
			keys[k+"."+name] = ck
			np, ok := need[k]
			if !ok {
				np = Prompt{State: p.State, Questions: map[string]Question{}}
			}
			np.Questions[name] = q
			need[k] = np
		}
	}
	c.mu.Unlock()
	if len(need) == 0 {
		return out, nil
	}
	if !c.Up() {
		c.Stats.Down.Add(1)
		return nil, ErrDown
	}
	if c.gate != nil {
		select {
		case c.gate <- struct{}{}:
			defer func() { <-c.gate }()
		default:
			c.Stats.Queued.Add(1)
			return nil, ErrBusy
		}
	}
	c.Stats.Asked.Add(1)
	got, err := c.post(ctx, need)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			// The caller left, for example a client that hung up. That says
			// nothing about the server, so others go on asking it (0249).
			return nil, err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			c.Stats.Timeout.Add(1)
		} else {
			c.Stats.Failed.Add(1)
		}
		c.markDown()
		return nil, err
	}
	c.Stats.Answered.Add(1)
	c.mu.Lock()
	if c.cache == nil || len(c.cache)+len(got) > CacheSize {
		c.cache = map[string]Answer{}
	}
	for k, a := range got {
		out[k] = a
		if ck, ok := keys[k]; ok {
			c.cache[ck] = a
		}
	}
	c.mu.Unlock()
	for k := range keys {
		if _, ok := out[k]; !ok {
			return nil, fmt.Errorf("system1: no answer for %s", k)
		}
	}
	return out, nil
}

func (c *Client) post(ctx context.Context, batch map[string]Prompt) (Answers, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	b, err := json.Marshal(map[string]any{"batch": batch})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base()+"/predict", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%w: %s", ErrUnauthorized, resp.Status)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("system1: %s: %.200s", resp.Status, strings.TrimSpace(string(data)))
	}
	var parsed struct {
		Answers map[string]json.RawMessage `json:"answers"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || parsed.Answers == nil {
		return nil, fmt.Errorf("system1: response has no answers: %.200s", data)
	}
	return flatten("", parsed.Answers)
}

// flatten accepts answers flat ({"key.q": answer}) or nested
// ({"key": {"q": answer}}).
func flatten(prefix string, raw map[string]json.RawMessage) (Answers, error) {
	out := Answers{}
	for k, v := range raw {
		name := k
		if prefix != "" {
			name = prefix + "." + k
		}
		var probe struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(v, &probe) == nil && probe.Type != "" {
			var a Answer
			if err := json.Unmarshal(v, &a); err != nil {
				return nil, fmt.Errorf("system1: answer %q: %w", name, err)
			}
			out[name] = a
			continue
		}
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(v, &nested); err != nil {
			return nil, fmt.Errorf("system1: answer %q is not an answer", name)
		}
		sub, err := flatten(name, nested)
		if err != nil {
			return nil, err
		}
		for sk, sv := range sub {
			out[sk] = sv
		}
	}
	return out, nil
}

// Stats counts what the client did.
type Stats struct {
	Asked    atomic.Int64 // requests sent
	Answered atomic.Int64 // and answered
	Hits     atomic.Int64 // questions answered from the cache
	Down     atomic.Int64 // not asked: backing off after a failure
	Queued   atomic.Int64 // not asked: too many in flight
	Timeout  atomic.Int64
	Failed   atomic.Int64
}

// StatsSnapshot is Stats at one moment.
type StatsSnapshot struct {
	Asked, Answered, Hits, Down, Queued, Timeout, Failed int64
}

// Snapshot reads every counter.
func (s *Stats) Snapshot() StatsSnapshot {
	return StatsSnapshot{s.Asked.Load(), s.Answered.Load(), s.Hits.Load(), s.Down.Load(), s.Queued.Load(), s.Timeout.Load(), s.Failed.Load()}
}
