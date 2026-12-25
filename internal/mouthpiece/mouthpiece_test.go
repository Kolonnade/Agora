package mouthpiece

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// server answers every request with a status and code, or 200 and body.
func server(t *testing.T, status int, code, body string) (*httptest.Server, *atomic.Int32) {
	var n atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(status)
		if code != "" {
			body = fmt.Sprintf(`{"error":{"code":%q,"message":"m"}}`, code)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s, &n
}

func TestSpeak(t *testing.T) {
	var got map[string]string
	var auth, path string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.Method+" "+r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte("mp3"))
	}))
	defer s.Close()
	out, err := New([]string{s.URL + "/mouthpiece/"}, []string{"k"}).Speak(t.Context(), "안녕", "ko")
	if err != nil || string(out) != "mp3" {
		t.Fatal(out, err)
	}
	if auth != "Bearer k" || path != "POST /mouthpiece/v1/speak" || got["text"] != "안녕" || got["language"] != "ko" || got["format"] != "mp3" {
		t.Errorf("%s %s %v", auth, path, got)
	}
}

func TestFailover(t *testing.T) {
	good, _ := server(t, 200, "", "sound")
	for _, c := range []struct {
		status int
		code   string
		again  int32 // how often a second request asks it
	}{{503, "busy", 2}, {503, "unavailable", 1}, {401, "unauthorized", 1}, {500, "", 1}} {
		bad, n := server(t, c.status, c.code, "")
		s := New([]string{bad.URL, good.URL}, nil)
		for range 2 {
			if out, err := s.Speak(t.Context(), "x", "en"); err != nil || string(out) != "sound" {
				t.Fatalf("%d %s: %q %v", c.status, c.code, out, err)
			}
		}
		if n.Load() != c.again {
			t.Errorf("%d %s was asked %d times, want %d", c.status, c.code, n.Load(), c.again)
		}
	}
	// The text itself is the problem: nobody else is asked.
	for code, want := range map[string]error{"no_speech": ErrNoSpeech, "too_large": ErrTooLarge, "bad_request": ErrBadRequest} {
		bad, _ := server(t, 400, code, "")
		other, n := server(t, 200, "", "sound")
		if _, err := New([]string{bad.URL, other.URL}, nil).Speak(t.Context(), "x", "en"); !errors.Is(err, want) || n.Load() != 0 {
			t.Errorf("%s: %v, the next asked %d times", code, err, n.Load())
		}
	}
	// All are down: they are asked all the same.
	bad, n := server(t, 503, "unavailable", "")
	s := New([]string{bad.URL}, nil)
	for range 2 {
		if _, err := s.Speak(t.Context(), "x", "en"); !errors.Is(err, ErrUnavailable) {
			t.Error(err)
		}
	}
	if n.Load() != 2 {
		t.Errorf("asked %d times", n.Load())
	}
}

// A server that hangs is given up on, and the next one speaks. A person who
// goes away doesn't make a server look down.
func TestSlowServer(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	good, _ := server(t, 200, "", "sound")
	s := New([]string{slow.URL, good.URL}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Speak(ctx, "x", "en"); err == nil || !s.servers[0].up() {
		t.Error("went away:", err, s.servers[0].up())
	}
	s.servers[0].Timeout = 50 * time.Millisecond
	if out, err := s.Speak(t.Context(), "x", "en"); err != nil || string(out) != "sound" || s.servers[0].up() {
		t.Error(string(out), err)
	}
}

func TestKeyStaysPrivate(t *testing.T) {
	_, err := New([]string{"http://192.0.2.1:9"}, []string{"secret"}).Speak(t.Context(), "x", "en")
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "refusing to send the key") {
		t.Error(err)
	}
}

func TestLanguages(t *testing.T) {
	good, n := server(t, 200, "", `{"languages":["en","fr"]}`)
	s := New([]string{good.URL}, nil)
	for range 3 {
		if l := s.Languages(t.Context()); !slices.Equal(l, []string{"en", "fr"}) {
			t.Error(l)
		}
	}
	if n.Load() != 1 {
		t.Errorf("asked %d times, want 1", n.Load())
	}
	bad, _ := server(t, 503, "unavailable", "")
	if l := New([]string{bad.URL}, nil).Languages(t.Context()); !slices.Equal(l, firstLanguages) {
		t.Error("no answer:", l)
	}
}
