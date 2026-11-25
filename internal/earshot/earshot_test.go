package earshot

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// server answers like Earshot: status with an error code, or a transcript.
func server(t *testing.T, status int, code string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/earshot/v1/transcribe" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, `{"error":{"code":"unauthorized"}}`, http.StatusUnauthorized)
			return
		}
		f, h, err := r.FormFile("file")
		if err != nil || h.Header.Get("Content-Type") != "audio/mp4" || r.FormValue("language") != "ko" {
			http.Error(w, `{"error":{"code":"bad_request","message":"form"}}`, http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(f)
		if string(b) != "clip" {
			http.Error(w, `{"error":{"code":"bad_request","message":"bytes"}}`, http.StatusBadRequest)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"x"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"text":" 안녕하세요 \n","language":"ko","language_probability":null,"duration_s":1.2}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func TestFailover(t *testing.T) {
	ctx := context.Background()
	var busyHits, downHits, okHits atomic.Int32
	busy := server(t, http.StatusServiceUnavailable, "busy", &busyHits)
	down := server(t, http.StatusServiceUnavailable, "unavailable", &downHits)
	ok := server(t, http.StatusOK, "", &okHits)

	f := New([]string{busy.URL + "/earshot", down.URL + "/earshot/", ok.URL + "/earshot"}, []string{"k"})
	res, err := f.Transcribe(ctx, []byte("clip"), "voice.m4a", "audio/mp4", "ko")
	if err != nil || res.Text != "안녕하세요" || res.Language != "ko" || res.DurationS != 1.2 {
		t.Fatalf("res %+v err %v", res, err)
	}
	// A busy server is asked again next time; a failed one is skipped.
	if f[0].Up() != true || f[1].Up() != false {
		t.Fatalf("up: busy %v down %v", f[0].Up(), f[1].Up())
	}
	_, _ = f.Transcribe(ctx, []byte("clip"), "voice.m4a", "audio/mp4", "ko")
	if busyHits.Load() != 2 || downHits.Load() != 1 || okHits.Load() != 2 {
		t.Fatalf("hits busy %d down %d ok %d", busyHits.Load(), downHits.Load(), okHits.Load())
	}
}

func TestClipErrorsStopFailover(t *testing.T) {
	var first, second atomic.Int32
	quiet := server(t, http.StatusUnprocessableEntity, "no_speech", &first)
	ok := server(t, http.StatusOK, "", &second)
	f := New([]string{quiet.URL + "/earshot", ok.URL + "/earshot"}, []string{"k"})
	if _, err := f.Transcribe(context.Background(), []byte("clip"), "v.m4a", "audio/mp4", "ko"); !errors.Is(err, ErrNoSpeech) {
		t.Fatalf("err %v", err)
	}
	if second.Load() != 0 {
		t.Fatal("a clip with no speech was sent to the next server")
	}
}

func TestAllDown(t *testing.T) {
	var hits atomic.Int32
	down := server(t, http.StatusServiceUnavailable, "unavailable", &hits)
	f := New([]string{down.URL + "/earshot"}, []string{"k"})
	for i := 0; i < 2; i++ {
		if _, err := f.Transcribe(context.Background(), []byte("clip"), "v.m4a", "audio/mp4", "ko"); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err %v", err)
		}
	}
	// Even in back-off, a clip someone waits on is tried once more.
	if hits.Load() != 2 {
		t.Fatalf("hits %d", hits.Load())
	}
}

func TestKeyNotSentInTheClear(t *testing.T) {
	// A public address over plain HTTP: the key must not be sent.
	c := NewClient("http://192.0.2.1/earshot", "k")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := c.Transcribe(ctx, []byte("clip"), "v.m4a", "audio/mp4", ""); !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "refusing to send the key") {
		t.Fatalf("err %v", err)
	}
}
