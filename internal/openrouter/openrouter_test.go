package openrouter

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// catalogJSON is a cut of the real GET /api/v1/models answer (2026-11).
const catalogJSON = `{"data":[
 {"id":"anthropic/claude-sonnet-5.5","name":"Anthropic: Claude Sonnet 5.5","created":1790618686,"description":"Sonnet-class model.",
  "context_length":1000000,"architecture":{"input_modalities":["text","image","file"],"output_modalities":["text"]},
  "pricing":{"prompt":"0.000002","completion":"0.00001","input_cache_read":"0.0000001"},
  "top_provider":{"context_length":1000000,"max_completion_tokens":128000},
  "supported_parameters":["include_reasoning","max_tokens","reasoning","tool_choice","tools"],"knowledge_cutoff":"2026-03-01"},
 {"id":"~anthropic/claude-fable-latest","name":"Anthropic: Claude Fable Latest","created":1781029944,"context_length":1000000,
  "pricing":{"prompt":"0.000008","completion":"0.00004"},"top_provider":{"max_completion_tokens":null},"supported_parameters":["tools","reasoning"]},
 {"id":"openrouter/auto","name":"Auto Router","pricing":{"prompt":"-1","completion":"-1"},"supported_parameters":["tools"]},
 {"id":"perplexity/sonar","name":"Perplexity: Sonar","context_length":127072,"pricing":{"prompt":"0.000001","completion":"0.000001"},"supported_parameters":["max_tokens"]},
 {"id":"bad id","name":"dropped"}
]}`

const endpointsJSON = `{"data":{"id":"anthropic/claude-sonnet-5.5","name":"Anthropic: Claude Sonnet 5.5","description":"Sonnet-class model.","endpoints":[
 {"name":"Anthropic | anthropic/claude-sonnet-5.5","provider_name":"Anthropic","tag":"anthropic","context_length":1000000,
  "pricing":{"prompt":"0.000002","completion":"0.00001"},"max_completion_tokens":128000,"quantization":"unknown",
  "supported_parameters":["tools"],"status":0,"uptime_last_30m":99.5,"latency_last_30m":{"p50":610},"throughput_last_30m":null},
 {"name":"Google | anthropic/claude-sonnet-5.5","provider_name":"Google","context_length":200000,
  "pricing":{"prompt":"0.000003","completion":"0.000015"},"max_completion_tokens":null,"status":-2,"uptime_last_30m":null}
]}}`

type fake struct {
	*httptest.Server
	hits   atomic.Int32
	fail   atomic.Bool
	auth   atomic.Value
	paths  sync.Map
	block  chan struct{}
	header http.Header
}

func newFake(t *testing.T) *fake {
	f := &fake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.paths.Store(r.URL.Path, true)
		if a := r.Header.Get("Authorization"); a != "" {
			f.auth.Store(a)
		}
		if f.block != nil {
			<-f.block
		}
		if f.fail.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/api/v1/models":
			w.Write([]byte(catalogJSON))
		case "/api/v1/models/anthropic/claude-sonnet-5.5/endpoints":
			w.Write([]byte(endpointsJSON))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func client(f *fake) (*Client, *clock) {
	c := New(f.URL + "/api/v1/")
	ck := &clock{t: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)}
	c.Now = ck.now
	return c, ck
}

func TestModelsParsed(t *testing.T) {
	f := newFake(t)
	c, _ := client(f)
	ms, st, err := c.Models(context.Background())
	if err != nil || st.Warning != "" {
		t.Fatalf("models: %v %q", err, st.Warning)
	}
	if len(ms) != 4 {
		t.Fatalf("%d models (the bad ID is dropped): %+v", len(ms), ms)
	}
	s := ms[0]
	if s.ID != "anthropic/claude-sonnet-5.5" || s.Name != "Anthropic: Claude Sonnet 5.5" || s.Context != 1000000 || s.Output != 128000 ||
		s.Price == nil || s.Price.Input != 2 || s.Price.Output != 10 || !s.Tools() || !s.Reasoning() || s.Created != 1790618686 ||
		s.KnowledgeDate != "2026-03-01" || len(s.InputModes) != 3 || s.Description == "" {
		t.Errorf("sonnet %+v", s)
	}
	if ms[1].Price == nil || ms[1].Price.Input != 8 || ms[1].Price.Output != 40 || ms[1].Output != 0 {
		t.Errorf("fable %+v %+v", ms[1], ms[1].Price)
	}
	if ms[2].Price != nil {
		t.Errorf("a variable price (-1) is unknown: %+v", ms[2].Price)
	}
	if ms[3].Tools() || ms[3].Reasoning() {
		t.Errorf("sonar has no tools: %+v", ms[3])
	}
	if a := f.auth.Load(); a != nil {
		t.Errorf("an Authorization header was sent: %v", a)
	}
}

// Within the TTL the catalogue is fetched once; after it, again. A failed
// refresh serves the last good copy with a warning and isn't retried for
// RetryAfter; then it is, and a good answer clears the warning.
func TestModelsCacheAndStaleFallback(t *testing.T) {
	f := newFake(t)
	c, ck := client(f)
	ctx := context.Background()
	for range 3 {
		if _, _, err := c.Models(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("%d fetches within the TTL", n)
	}
	ck.add(59 * time.Minute)
	c.Models(ctx)
	if n := f.hits.Load(); n != 1 {
		t.Fatalf("%d fetches before the hour", n)
	}
	ck.add(2 * time.Minute)
	c.Models(ctx)
	if n := f.hits.Load(); n != 2 {
		t.Fatalf("%d fetches after the hour", n)
	}

	f.fail.Store(true)
	ck.add(61 * time.Minute)
	ms, st, err := c.Models(ctx)
	if err != nil || len(ms) != 4 {
		t.Fatalf("stale copy: %v %d", err, len(ms))
	}
	if !strings.Contains(st.Warning, "503") || !strings.Contains(st.Warning, "2026-11-22T13:01:00Z") {
		t.Errorf("warning %q", st.Warning)
	}
	hits := f.hits.Load()
	ck.add(30 * time.Second)
	if _, st, _ := c.Models(ctx); st.Warning == "" || f.hits.Load() != hits {
		t.Errorf("retried within a minute (%d fetches) or lost the warning %q", f.hits.Load()-hits, st.Warning)
	}
	ck.add(31 * time.Second)
	c.Models(ctx)
	if f.hits.Load() != hits+1 {
		t.Errorf("not retried after a minute")
	}
	f.fail.Store(false)
	ck.add(61 * time.Second)
	if _, st, err := c.Models(ctx); err != nil || st.Warning != "" {
		t.Errorf("recovered: %v %q", err, st.Warning)
	}
}

func TestModelsUnavailable(t *testing.T) {
	f := newFake(t)
	f.fail.Store(true)
	c, _ := client(f)
	if _, _, err := c.Models(context.Background()); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err %v", err)
	}
	// A closed port fails at once too.
	c2 := New("http://127.0.0.1:1")
	if _, _, err := c2.Models(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("closed port: %v", err)
	}
}

// The answer is bounded; a slow OpenRouter costs callers at most the
// timeout, and they share one fetch.
func TestModelsLimits(t *testing.T) {
	f := newFake(t)
	c, _ := client(f)
	c.MaxBytes = 100
	if _, _, err := c.Models(context.Background()); err == nil || !strings.Contains(err.Error(), "over 100 bytes") {
		t.Fatalf("size limit: %v", err)
	}

	slow := newFake(t)
	slow.block = make(chan struct{})
	defer close(slow.block)
	sc, _ := client(slow)
	sc.HTTP.Timeout = 200 * time.Millisecond
	start := time.Now()
	var wg sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, errs[i] = sc.Models(context.Background())
		}()
	}
	wg.Wait()
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("callers waited %v", d)
	}
	for _, err := range errs {
		if err == nil {
			t.Errorf("a timed-out fetch succeeded")
		}
	}
	if n := slow.hits.Load(); n != 1 {
		t.Errorf("%d fetches for 5 callers", n)
	}
	// A caller that gives up returns at once.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	sc2, _ := client(slow)
	if _, _, err := sc2.Models(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled caller: %v", err)
	}
}

func TestEndpoints(t *testing.T) {
	f := newFake(t)
	c, ck := client(f)
	ctx := context.Background()
	eps, st, err := c.Endpoints(ctx, "anthropic/claude-sonnet-5.5")
	if err != nil || st.Warning != "" || eps.Missing || len(eps.Endpoints) != 2 || eps.Description == "" {
		t.Fatalf("endpoints %+v %v %q", eps, err, st.Warning)
	}
	a, g := eps.Endpoints[0], eps.Endpoints[1]
	if a.Provider != "Anthropic" || a.Context != 1000000 || a.Output != 128000 || a.Price == nil || a.Price.Input != 2 || a.Uptime == nil ||
		*a.Uptime != 99.5 || string(a.Latency) != `{"p50":610}` || a.Throughput != nil || a.Status != 0 {
		t.Errorf("anthropic %+v", a)
	}
	if g.Provider != "Google" || g.Price.Output != 15 || g.Output != 0 || g.Uptime != nil || g.Status != -2 {
		t.Errorf("google %+v", g)
	}
	c.Endpoints(ctx, "anthropic/claude-sonnet-5.5")
	if n := f.hits.Load(); n != 1 {
		t.Errorf("%d fetches: endpoints aren't cached", n)
	}
	// Unknown on OpenRouter: Missing, and cached as an answer.
	if eps, _, err := c.Endpoints(ctx, "nobody/nothing"); err != nil || !eps.Missing {
		t.Errorf("unknown model %+v %v", eps, err)
	}
	// Not author/slug: refused without a fetch.
	hits := f.hits.Load()
	for _, id := range []string{"../models", "a/b/../../c", "x", "a/b?c=d", ""} {
		if eps, _, err := c.Endpoints(ctx, id); err != nil || !eps.Missing {
			t.Errorf("%q: %+v %v", id, eps, err)
		}
	}
	if f.hits.Load() != hits {
		t.Errorf("an invalid ID was fetched")
	}
	// Stale fallback for endpoints too.
	f.fail.Store(true)
	ck.add(2 * time.Hour)
	if eps, st, err := c.Endpoints(ctx, "anthropic/claude-sonnet-5.5"); err != nil || len(eps.Endpoints) != 2 || st.Warning == "" {
		t.Errorf("stale endpoints %+v %v %q", eps, err, st.Warning)
	}
	if _, ok := f.paths.Load("/api/v1/models/anthropic/claude-sonnet-5.5/endpoints"); !ok {
		t.Errorf("endpoints path not requested")
	}
}
