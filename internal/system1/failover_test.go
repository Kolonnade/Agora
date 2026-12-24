package system1

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFailoverUsesTheNextServer(t *testing.T) {
	var primary, backup atomic.Int32
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primary.Add(1)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer down.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backup.Add(1)
		if r.Header.Get("Authorization") != "Bearer k2" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answers":{"p.q":{"type":"noul","noul":0.9}}}`))
	}))
	defer up.Close()
	f := NewFailover([]string{down.URL, up.URL}, []string{"k1", "k2"}, 2)
	batch := map[string]Prompt{"p": {State: "s", Questions: map[string]Question{"q": {Type: "noul", Instructions: "?"}}}}
	if _, err := f.Ask(context.Background(), batch); err != nil {
		t.Fatalf("ask: %v", err)
	}
	if primary.Load() == 0 || backup.Load() != 1 {
		t.Fatalf("primary %d backup %d", primary.Load(), backup.Load())
	}
	// The primary is now marked down for a while, so the next ask goes
	// straight to the backup.
	n := primary.Load()
	batch["p"] = Prompt{State: "s2", Questions: batch["p"].Questions}
	if _, err := f.Ask(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
	if primary.Load() != n {
		t.Fatal("asked a server marked down")
	}
}

func TestSplitList(t *testing.T) {
	got := SplitList(" a, ,b ,")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("%q", got)
	}
}

// A server without a key must not get its neighbor's.
func TestKeysStayWithTheirServer(t *testing.T) {
	urls := []string{"http://a", "http://b", "http://c"}
	for in, want := range map[string][3]string{
		"":       {},
		"k":      {"k", "k", "k"},
		"k1,,k3": {"k1", "", "k3"},
		", k2 ,": {"", "k2", ""},
		"k1,k2":  {"k1", "k2", ""},
	} {
		f := NewFailover(urls, SplitKeys(in), 1)
		if got := [3]string{f[0].Key, f[1].Key, f[2].Key}; got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestKeyNotSentInClearToPublicAddress(t *testing.T) {
	// 192.0.2.1 (TEST-NET-1) is neither tailnet nor private: the dial is
	// refused before anything, the key included, is sent.
	c := NewClient("http://192.0.2.1:9/decision", "secret", 1)
	c.Timeout = time.Second
	err := c.Health(context.Background())
	if err == nil || !strings.Contains(err.Error(), "refusing to send the key") {
		t.Fatalf("err = %v", err)
	}
	// Without a key there is nothing to protect.
	if c := NewClient("http://192.0.2.1:9", "", 1); c.HTTP.Transport.(*http.Transport).Proxy == nil {
		t.Fatal("keyless client should keep the default transport settings")
	}
	for _, a := range []string{"100.127.100.49", "fd7a:115c:a1e0::1", "127.0.0.1", "10.1.2.3"} {
		if !privateAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s should be allowed", a)
		}
	}
	if privateAddr(netip.MustParseAddr("208.111.35.209")) {
		t.Error("public address allowed")
	}
}

// A caller that gives up must not turn System 1 off for everyone else (0249).
func TestCanceledCallerDoesNotMarkTheServerDown(t *testing.T) {
	asked, release := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-release
	}))
	defer srv.Close()
	defer close(release)
	c := NewClient(srv.URL, "", 1)
	batch := map[string]Prompt{"p": {State: "s", Questions: map[string]Question{"q": {Type: "noul", Instructions: "?"}}}}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-asked; cancel() }()
	if _, err := c.Ask(ctx, batch); err == nil {
		t.Fatal("a canceled ask succeeded")
	}
	if !c.Up() {
		t.Error("a canceled caller marked the server down")
	}
	// A server that doesn't answer in time is still down.
	c.Timeout = 50 * time.Millisecond
	if _, err := c.Ask(context.Background(), batch); err == nil || c.Up() {
		t.Errorf("after a timeout: err %v, up %v", err, c.Up())
	}
}
