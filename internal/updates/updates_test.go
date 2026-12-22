package updates

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/testutil"
)

func TestMain(m *testing.M) { testutil.Main(m) }

func checker(t *testing.T, version string, h http.HandlerFunc) (*Checker, *atomic.Int64) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	st := store.New(testutil.Pool(t))
	var now atomic.Int64
	now.Store(time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC).Unix())
	st.Clock = func() time.Time { return time.Unix(now.Load(), 0) }
	return &Checker{Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Version: version, URL: srv.URL + "/agora/versions.json"}, &now
}

const file = `{"agora":{"version":"v1.1.0","notes":"https://github.com/Kolonnade/Agora/releases/tag/v1.1.0"},"packages":{"Krepis":{"version":"v0.1.0"}}}`

func TestOneRequestADaySayingOnlyTheVersion(t *testing.T) {
	var got []*http.Request
	c, now := checker(t, "v1.0.0-2-gabc1234", func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r)
		_, _ = io.WriteString(w, file)
	})
	ctx := context.Background()
	run := func(c *Checker) {
		t.Helper()
		if err := c.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run(c)
	if v, notes := c.Available(); v != "1.1.0" || notes != ReleasesURL+"/tag/v1.1.0" {
		t.Fatalf("Available = %q, %q", v, notes)
	}
	// A restart, or a second process on the same database, asks nothing
	// and still knows the answer.
	again := &Checker{Store: c.Store, Log: c.Log, Version: c.Version, URL: c.URL}
	now.Add(int64((23 * time.Hour).Seconds()))
	run(again)
	if v, _ := again.Available(); v != "1.1.0" || len(got) != 1 {
		t.Fatalf("after a restart: Available = %q, %d requests", v, len(got))
	}
	now.Add(int64(time.Hour.Seconds()))
	run(again)
	run(c)
	if len(got) != 2 {
		t.Fatalf("%d requests after a day, want 2", len(got))
	}

	r := got[0]
	if r.URL.RawQuery != "agora=v1.0.0-2-gabc1234" || r.UserAgent() != "Agora/v1.0.0-2-gabc1234" {
		t.Fatalf("query %q, user agent %q", r.URL.RawQuery, r.UserAgent())
	}
	for k := range r.Header {
		switch k {
		case "User-Agent", "Accept", "Accept-Encoding":
		default:
			t.Errorf("the request also sends %s: %s", k, r.Header.Get(k))
		}
	}
}

func TestFailedChecks(t *testing.T) {
	var n int
	answer := func(w http.ResponseWriter) { http.Error(w, "no", http.StatusNotFound) }
	c, now := checker(t, "v1.0.0", func(w http.ResponseWriter, r *http.Request) { n++; answer(w) })
	ctx := context.Background()
	good := c.URL

	// No answer at all: tried again in an hour, not at once.
	c.URL = "http://127.0.0.1:1/versions.json"
	if err := c.RunOnce(ctx); err == nil {
		t.Fatal("no error from an unreachable website")
	}
	c.URL = good
	if err := c.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("asked again at once: %v, %d requests", err, n)
	}
	now.Add(3600)

	// Answers that can't be used wait a day, and never show an update.
	for _, body := range []string{"", "not json", `{}`, `{"agora":{"version":"soon"}}`, `{"agora":{"version":"v2.0.0-beta.1"}}`,
		`{"agora":{"version":"v9.0.0","pad":"` + strings.Repeat("x", maxBytes) + `"}}`} {
		if body != "" {
			answer = func(w http.ResponseWriter) { _, _ = io.WriteString(w, body) }
		}
		before := n
		if err := c.RunOnce(ctx); err == nil {
			t.Errorf("%.40q: no error", body)
		}
		_ = c.RunOnce(ctx)
		if n != before+1 {
			t.Errorf("%.40q: %d requests, want 1", body, n-before)
		}
		if v, _ := c.Available(); v != "" {
			t.Errorf("%.40q: shows %q", body, v)
		}
		now.Add(86400)
	}
	// Links elsewhere are replaced with Agora's releases.
	answer = func(w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"agora":{"version":"1.0.1","notes":"https://evil.example/"}}`)
	}
	if err := c.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if v, notes := c.Available(); v != "1.0.1" || notes != ReleasesURL {
		t.Fatalf("Available = %q, %q", v, notes)
	}
}

func TestAvailable(t *testing.T) {
	for _, tc := range []struct{ running, latest, want string }{
		{"v1.0.0", "v1.0.0", ""},
		{"v1.0.0", "v1.0.1", "1.0.1"},
		{"1.0.0", "v1.0.1", "1.0.1"},
		{"v1.9.0", "v1.10.0", "1.10.0"},
		{"v1.1.0", "v1.0.9", ""},            // the update was installed
		{"v1.0.0-3-gabc1234", "v1.0.0", ""}, // built after the release
		{"v1.0.0-3-gabc-dirty", "v1.1.0", "1.1.0"},
		{"dev", "v1.1.0", ""},
		{"bb8837a", "v1.1.0", ""},
		{"v1.0.0", "", ""},
	} {
		c := &Checker{Version: tc.running}
		c.latest.Store(&store.LatestRelease{Version: tc.latest, NotesURL: ReleasesURL})
		if got, _ := c.Available(); got != tc.want {
			t.Errorf("running %s, latest %s: %q, want %q", tc.running, tc.latest, got, tc.want)
		}
	}
	var none *Checker
	if v, _ := none.Available(); v != "" {
		t.Error("a nil checker knows of an update")
	}
}
