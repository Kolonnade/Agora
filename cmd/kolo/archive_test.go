package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestRoomArchive: kolo room archive asks for an archive, and with --wait
// (or -o) polls until it is ready and saves it; a failed archive is
// reported (0033).
func TestRoomArchive(t *testing.T) {
	old := archivePoll
	archivePoll = 10 * time.Millisecond
	t.Cleanup(func() { archivePoll = old })
	var polls atomic.Int32
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/studio/archives":
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"archive":{"id":"ar1","room":"studio","status":"preparing","path":"/api/v1/rooms/studio/archives/ar1"}}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/rooms/studio/archives":
			if polls.Add(1) < 2 {
				w.Write([]byte(`{"archives":[{"id":"ar1","room":"studio","status":"preparing","path":"/api/v1/rooms/studio/archives/ar1"}]}`))
				return
			}
			w.Write([]byte(`{"archives":[{"id":"ar1","room":"studio","status":"ready","size":3,"expires_at":"2026-11-23T10:00:00Z","path":"/api/v1/rooms/studio/archives/ar1"}]}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/rooms/studio/archives/ar1":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("PK!"))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/broken/archives":
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"archive":{"id":"ar2","room":"broken","status":"preparing"}}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/rooms/broken/archives":
			w.Write([]byte(`{"archives":[{"id":"ar2","room":"broken","status":"failed","error":"The archive would be larger than this server's limit."}]}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/core/archives":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"owner_only","message":"only the room's owner can do this"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}

	// Without --wait: asks and returns at once.
	if code := ta.do("room", "archive", "#studio"); code != 0 || !strings.Contains(ta.out.String(), "preparing a zip archive of #studio (archive ar1)") {
		t.Fatalf("archive: %d %s %s", code, ta.out, ta.errb)
	}
	if got[len(got)-1] != "POST /api/v1/rooms/studio/archives" {
		t.Fatalf("requests %v", got)
	}
	// -o waits and saves.
	dest := filepath.Join(t.TempDir(), "studio.zip")
	if code := ta.do("room", "archive", "studio", "-o", dest); code != 0 || !strings.Contains(ta.out.String(), "saved the archive of #studio to "+dest+" (3 bytes)") {
		t.Fatalf("archive -o: %d %s %s", code, ta.out, ta.errb)
	}
	if b, err := os.ReadFile(dest); err != nil || string(b) != "PK!" {
		t.Fatalf("saved %q %v", b, err)
	}
	if polls.Load() != 2 {
		t.Fatalf("polled %d times", polls.Load())
	}
	// An existing file is kept without --force.
	if code := ta.do("room", "archive", "studio", "-o", dest); code == 0 || !strings.Contains(ta.errb.String(), "exists") {
		t.Fatalf("existing file: %d %s", code, ta.errb)
	}
	if code := ta.do("room", "archive", "studio", "-o", dest, "--force"); code != 0 {
		t.Fatalf("--force: %d %s", code, ta.errb)
	}
	// A failed archive and a refusal are reported.
	if code := ta.do("room", "archive", "broken", "--wait"); code == 0 || !strings.Contains(ta.errb.String(), "the archive of #broken failed: The archive would be larger") {
		t.Fatalf("failed archive: %d %s", code, ta.errb)
	}
	if code := ta.do("room", "archive", "core"); code == 0 || !strings.Contains(ta.errb.String(), "only the room's owner") {
		t.Fatalf("refused: %d %s", code, ta.errb)
	}
}
