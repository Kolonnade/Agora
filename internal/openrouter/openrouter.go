// Package openrouter reads OpenRouter's public model catalogue (0094):
// GET /models and GET /models/{author}/{slug}/endpoints, which need no key.
// Agora never sends one. Answers are cached in memory (about an hour); when
// a refresh fails, the last good copy is served with a warning, and a failed
// fetch is not retried for a minute, so an outage costs callers at most one
// request timeout a minute. Only model lookups wait on it: nothing else in
// Agora calls this package.
package openrouter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultBaseURL is OpenRouter's API (OPENROUTER_URL overrides it).
const DefaultBaseURL = "https://openrouter.ai/api/v1"

// Defaults for a Client's limits.
const (
	DefaultTTL          = time.Hour
	DefaultRetryAfter   = time.Minute
	DefaultTimeout      = 10 * time.Second
	DefaultMaxBytes     = 16 << 20 // the catalogue is about 1 MB (477 models, 2026-11)
	DefaultMaxEndpoints = 4 << 20
	// maxCachedEndpoints bounds how many models' endpoints are kept.
	maxCachedEndpoints = 512
)

// Client fetches and caches the catalogue. The zero value is not usable:
// build one with New.
type Client struct {
	BaseURL string
	HTTP    *http.Client
	// TTL is how long an answer is fresh; RetryAfter how long a failed
	// fetch waits before the next try.
	TTL, RetryAfter time.Duration
	// MaxBytes bounds the catalogue's response, MaxEndpointBytes one
	// model's endpoints.
	MaxBytes, MaxEndpointBytes int64
	// Now is the clock (tests move it); nil is time.Now.
	Now func() time.Time

	models    cache[[]Model]
	endpoints cache[Endpoints]
}

// New returns a client for baseURL (DefaultBaseURL when empty) with the
// default limits and a request timeout.
func New(baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		BaseURL: strings.TrimSuffix(baseURL, "/"),
		HTTP:    &http.Client{Timeout: DefaultTimeout},
		TTL:     DefaultTTL, RetryAfter: DefaultRetryAfter,
		MaxBytes: DefaultMaxBytes, MaxEndpointBytes: DefaultMaxEndpoints,
	}
}

// Price is US dollars per million tokens.
type Price struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// ImagePrice is what OpenRouter charges for images, as it gives it
// (0096): Output is US dollars per million image-output tokens
// (pricing.image_output), Input US dollars per input image (pricing.image).
// Either is nil when OpenRouter gives none.
type ImagePrice struct {
	Output *float64 `json:"output_per_mtok,omitempty"`
	Input  *float64 `json:"input_per_image,omitempty"`
}

// Model is one entry of the catalogue.
type Model struct {
	// ID is OpenRouter's (anthropic/claude-sonnet-5.5, ~anthropic/claude-fable-latest);
	// OpenCode's is openrouter/<ID>.
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Created is when OpenRouter added it (Unix seconds).
	Created int64  `json:"created,omitempty"`
	Context int64  `json:"context,omitempty"`
	Output  int64  `json:"output,omitempty"`
	Price   *Price `json:"price,omitempty"`
	// ImagePrice is set for a model with an image price (0096).
	ImagePrice    *ImagePrice `json:"image_price,omitempty"`
	Parameters    []string    `json:"supported_parameters,omitempty"`
	InputModes    []string    `json:"input_modalities,omitempty"`
	OutputModes   []string    `json:"output_modalities,omitempty"`
	KnowledgeDate string      `json:"knowledge_cutoff,omitempty"`
}

// Tools reports whether the model takes tool definitions.
func (m Model) Tools() bool { return has(m.Parameters, "tools") }

// Images reports whether the model's output includes images (0096).
func (m Model) Images() bool { return has(m.OutputModes, "image") }

// Reasoning reports whether the model can reason (thinking tokens).
func (m Model) Reasoning() bool { return has(m.Parameters, "reasoning") }

func has(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// Endpoint is one provider serving a model.
type Endpoint struct {
	Provider     string   `json:"provider"`
	Name         string   `json:"name,omitempty"`
	Tag          string   `json:"tag,omitempty"`
	Context      int64    `json:"context,omitempty"`
	Output       int64    `json:"output,omitempty"`
	Price        *Price   `json:"price,omitempty"`
	Quantization string   `json:"quantization,omitempty"`
	Parameters   []string `json:"supported_parameters,omitempty"`
	// Status is OpenRouter's (0 is up; negative values are degraded or down).
	Status int `json:"status"`
	// Uptime is the percentage over the last 30 minutes, when given.
	Uptime *float64 `json:"uptime_30m,omitempty"`
	// Latency and Throughput are OpenRouter's last-30-minute figures, as
	// it gives them, when it does.
	Latency    json.RawMessage `json:"latency_30m,omitempty"`
	Throughput json.RawMessage `json:"throughput_30m,omitempty"`
}

// Endpoints is a model's providers. Missing: OpenRouter has no such model.
type Endpoints struct {
	ID          string     `json:"id"`
	Name        string     `json:"name,omitempty"`
	Description string     `json:"description,omitempty"`
	Endpoints   []Endpoint `json:"endpoints"`
	Missing     bool       `json:"-"`
}

// Status says how fresh an answer is.
type Status struct {
	// Fetched is when the copy served was fetched.
	Fetched time.Time
	// Warning is set when a refresh failed and an older copy is served.
	Warning string
}

// ErrUnavailable wraps a failed fetch with no earlier copy to fall back on.
var ErrUnavailable = errors.New("OpenRouter's catalogue is unavailable")

// Models returns the catalogue.
func (c *Client) Models(ctx context.Context) ([]Model, Status, error) {
	return c.models.get(ctx, c, "", func(ctx context.Context) ([]Model, error) {
		var raw struct {
			Data []rawModel `json:"data"`
		}
		if err := c.fetch(ctx, "/models", c.MaxBytes, &raw); err != nil {
			return nil, err
		}
		out := make([]Model, 0, len(raw.Data))
		for _, m := range raw.Data {
			if validID(m.ID) {
				out = append(out, m.model())
			}
		}
		return out, nil
	})
}

var (
	authorRE = regexp.MustCompile(`^~?[a-z0-9][a-z0-9._-]{0,79}$`)
	slugRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,119}$`)
)

// ValidID reports whether id is an OpenRouter model ID, author/slug (0096).
func ValidID(id string) bool { return validID(id) }

// validID reports whether id is author/slug as OpenRouter writes them.
func validID(id string) bool {
	author, slug, ok := strings.Cut(id, "/")
	return ok && authorRE.MatchString(author) && slugRE.MatchString(slug)
}

// Endpoints returns the providers of the model with OpenRouter ID id
// (author/slug). An ID that isn't author/slug is refused without a fetch.
func (c *Client) Endpoints(ctx context.Context, id string) (Endpoints, Status, error) {
	if !validID(id) {
		return Endpoints{ID: id, Missing: true}, Status{}, nil
	}
	return c.endpoints.get(ctx, c, id, func(ctx context.Context) (Endpoints, error) {
		var raw struct {
			Data struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				Description string `json:"description"`
				Endpoints   []struct {
					Name          string          `json:"name"`
					Provider      string          `json:"provider_name"`
					Tag           string          `json:"tag"`
					Context       int64           `json:"context_length"`
					MaxCompletion *int64          `json:"max_completion_tokens"`
					Pricing       rawPricing      `json:"pricing"`
					Quantization  string          `json:"quantization"`
					Parameters    []string        `json:"supported_parameters"`
					Status        int             `json:"status"`
					Uptime        *float64        `json:"uptime_last_30m"`
					Latency       json.RawMessage `json:"latency_last_30m"`
					Throughput    json.RawMessage `json:"throughput_last_30m"`
				} `json:"endpoints"`
			} `json:"data"`
		}
		err := c.fetch(ctx, "/models/"+id+"/endpoints", c.MaxEndpointBytes, &raw)
		if errors.Is(err, errNotFound) {
			return Endpoints{ID: id, Missing: true}, nil
		}
		if err != nil {
			return Endpoints{}, err
		}
		d := raw.Data
		out := Endpoints{ID: d.ID, Name: d.Name, Description: d.Description, Endpoints: []Endpoint{}}
		for _, e := range d.Endpoints {
			ep := Endpoint{Provider: e.Provider, Name: e.Name, Tag: e.Tag, Context: max(e.Context, 0), Price: e.Pricing.price(),
				Quantization: e.Quantization, Parameters: e.Parameters, Status: e.Status, Uptime: e.Uptime,
				Latency: present(e.Latency), Throughput: present(e.Throughput)}
			if e.MaxCompletion != nil {
				ep.Output = max(*e.MaxCompletion, 0)
			}
			out.Endpoints = append(out.Endpoints, ep)
		}
		return out, nil
	})
}

// present drops a JSON null.
func present(raw json.RawMessage) json.RawMessage {
	if s := strings.TrimSpace(string(raw)); s == "" || s == "null" {
		return nil
	}
	return raw
}

type rawPricing struct {
	Prompt     string `json:"prompt"`
	Completion string `json:"completion"`
	// Image is per input image; ImageOutput per image-output token (0096).
	Image       string `json:"image"`
	ImageOutput string `json:"image_output"`
}

// imagePrice reads the image prices, nil when there are none.
func (p rawPricing) imagePrice() *ImagePrice {
	num := func(s string) *float64 {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return nil
		}
		return &v
	}
	ip := &ImagePrice{Input: num(p.Image)}
	if v := num(p.ImageOutput); v != nil {
		perM := math.Round(*v*1e6*1e6) / 1e6
		ip.Output = &perM
	}
	if ip.Input == nil && ip.Output == nil {
		return nil
	}
	return ip
}

// price converts OpenRouter's per-token strings to dollars per million
// tokens. Unknown or variable prices (OpenRouter writes -1) are nil.
func (p rawPricing) price() *Price {
	in, err1 := strconv.ParseFloat(p.Prompt, 64)
	out, err2 := strconv.ParseFloat(p.Completion, 64)
	if err1 != nil || err2 != nil || in < 0 || out < 0 || math.IsInf(in, 0) || math.IsInf(out, 0) {
		return nil
	}
	perM := func(v float64) float64 { return math.Round(v*1e6*1e6) / 1e6 }
	return &Price{Input: perM(in), Output: perM(out)}
}

type rawModel struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Description  string     `json:"description"`
	Created      int64      `json:"created"`
	Context      int64      `json:"context_length"`
	Pricing      rawPricing `json:"pricing"`
	Architecture struct {
		Input  []string `json:"input_modalities"`
		Output []string `json:"output_modalities"`
	} `json:"architecture"`
	TopProvider struct {
		Context       int64  `json:"context_length"`
		MaxCompletion *int64 `json:"max_completion_tokens"`
	} `json:"top_provider"`
	Parameters []string `json:"supported_parameters"`
	Knowledge  *string  `json:"knowledge_cutoff"`
}

func (m rawModel) model() Model {
	out := Model{ID: m.ID, Name: m.Name, Description: m.Description, Created: max(m.Created, 0), Context: max(m.Context, 0),
		Price: m.Pricing.price(), ImagePrice: m.Pricing.imagePrice(), Parameters: m.Parameters, InputModes: m.Architecture.Input, OutputModes: m.Architecture.Output}
	if out.Context == 0 {
		out.Context = max(m.TopProvider.Context, 0)
	}
	if m.TopProvider.MaxCompletion != nil {
		out.Output = max(*m.TopProvider.MaxCompletion, 0)
	}
	if m.Knowledge != nil {
		out.KnowledgeDate = *m.Knowledge
	}
	return out
}

var errNotFound = errors.New("not found")

// fetch GETs path and decodes at most limit bytes of JSON into v. It never
// sends credentials.
func (c *Client) fetch(ctx context.Context, path string, limit int64, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Agora")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OpenRouter answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > limit {
		return fmt.Errorf("OpenRouter's answer is over %d bytes", limit)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("OpenRouter's answer is not the JSON expected: %w", err)
	}
	return nil
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// cache holds answers by key, with one fetch in flight per key.
type cache[T any] struct {
	mu sync.Mutex
	m  map[string]*entry[T]
}

type entry[T any] struct {
	val      T
	have     bool
	fetched  time.Time
	failedAt time.Time
	err      error
	inflight chan struct{}
}

func (e *entry[T]) answer() (T, Status, error) {
	if !e.have {
		var zero T
		return zero, Status{}, fmt.Errorf("%w: %v", ErrUnavailable, e.err)
	}
	st := Status{Fetched: e.fetched}
	if e.err != nil {
		st.Warning = fmt.Sprintf("OpenRouter could not be reached to refresh its catalogue (%v); this is the copy from %s",
			e.err, e.fetched.UTC().Format(time.RFC3339))
	}
	return e.val, st, nil
}

// get returns key's answer: fresh from the cache, or fetched (one fetch
// per key at a time, shared by its callers, bounded by the client's
// timeout), or after a failed fetch the last good copy with a warning.
func (ca *cache[T]) get(ctx context.Context, c *Client, key string, fetch func(context.Context) (T, error)) (T, Status, error) {
	ca.mu.Lock()
	if ca.m == nil {
		ca.m = map[string]*entry[T]{}
	}
	e := ca.m[key]
	if e == nil {
		if len(ca.m) >= maxCachedEndpoints {
			for k, old := range ca.m { // drop any idle entry
				if old.inflight == nil {
					delete(ca.m, k)
					break
				}
			}
		}
		e = &entry[T]{}
		ca.m[key] = e
	}
	now := c.now()
	switch {
	case e.have && e.err == nil && now.Sub(e.fetched) < c.TTL:
		defer ca.mu.Unlock()
		return e.answer()
	case !e.failedAt.IsZero() && now.Sub(e.failedAt) < c.RetryAfter:
		defer ca.mu.Unlock()
		return e.answer()
	}
	ch := e.inflight
	if ch == nil {
		ch = make(chan struct{})
		e.inflight = ch
		// The fetch has its own deadline, not the caller's, so a caller
		// that gives up doesn't fail it for the others.
		go func() {
			fctx, cancel := context.WithTimeout(context.Background(), c.timeout())
			defer cancel()
			v, err := fetch(fctx)
			ca.mu.Lock()
			defer ca.mu.Unlock()
			if err == nil {
				e.val, e.have, e.fetched, e.err, e.failedAt = v, true, c.now(), nil, time.Time{}
			} else {
				e.err, e.failedAt = err, c.now()
			}
			close(e.inflight)
			e.inflight = nil
		}()
	}
	ca.mu.Unlock()
	select {
	case <-ch:
	case <-ctx.Done():
	}
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if ctx.Err() != nil && !e.have {
		var zero T
		return zero, Status{}, ctx.Err()
	}
	return e.answer()
}

func (c *Client) timeout() time.Duration {
	if c.HTTP != nil && c.HTTP.Timeout > 0 {
		return c.HTTP.Timeout
	}
	return DefaultTimeout
}
