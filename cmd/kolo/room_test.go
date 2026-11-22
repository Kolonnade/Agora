package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestRoomRetire: kolo room retire and unretire, and kolo rooms marking a
// retired room (0024).
func TestRoomRetire(t *testing.T) {
	type req struct {
		Method, Path string
		Body         map[string]any
	}
	var got []req
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, req{r.Method, r.URL.Path, body})
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/batch/retire" && body["archive"] == true:
			w.Write([]byte(`{"room":{"slug":"batch","name":"Batch","retired_at":"2026-11-21T10:00:00Z","retired_by":"brennan"},"archive":{"id":"ar1","room":"batch","status":"preparing"}}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/batch/retire":
			w.Write([]byte(`{"room":{"slug":"batch","name":"Batch","retired_at":"2026-11-21T10:00:00Z","retired_by":"brennan"}}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/batch/unretire":
			w.Write([]byte(`{"room":{"slug":"batch","name":"Batch"}}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/core/retire":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"owner_only","message":"only the room's owner (or the team's lead, for a work room it opened) can retire it"}}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/rooms":
			w.Write([]byte(`{"rooms":[{"slug":"core","name":"Core"},{"slug":"batch","name":"Batch","retired_at":"2026-11-21T10:00:00Z"}]}`))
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

	// A zip archive is asked for unless --no-archive (0033).
	if code := ta.do("room", "retire", "#batch"); code != 0 || !strings.Contains(ta.out.String(), "retired #batch: archived and read-only") ||
		!strings.Contains(ta.out.String(), "preparing a zip archive of #batch (archive ar1)") {
		t.Fatalf("retire: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last.Method != "POST" || last.Path != "/api/v1/rooms/batch/retire" || last.Body["archive"] != true {
		t.Fatalf("retire request %+v", last)
	}
	ta.out.Reset()
	if code := ta.do("room", "retire", "batch", "--no-archive"); code != 0 || strings.Contains(ta.out.String(), "zip archive") {
		t.Fatalf("retire --no-archive: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last.Path != "/api/v1/rooms/batch/retire" || len(last.Body) != 0 {
		t.Fatalf("retire --no-archive request %+v", last)
	}
	if code := ta.do("room", "unretire", "batch"); code != 0 || !strings.Contains(ta.out.String(), "un-retired #batch") {
		t.Fatalf("unretire: %d %s %s", code, ta.out, ta.errb)
	}
	if code := ta.do("room", "retire", "core"); code == 0 || !strings.Contains(ta.errb.String(), "only the room's owner") {
		t.Fatalf("refused retire: %d %s", code, ta.errb)
	}
	if code := ta.do("rooms"); code != 0 || !strings.Contains(ta.out.String(), "Batch  (retired)") {
		t.Fatalf("rooms: %d %s", code, ta.out)
	}
	n := len(got)
	for _, args := range [][]string{{"room"}, {"room", "export", "batch"}, {"room", "archive"}, {"room", "archive", "a", "b"}, {"room", "retire"}, {"room", "unretire", "a", "b"}, {"room", "retire", "a", "--after", "1d"}} {
		if code := ta.do(args...); code != exitUsage {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if len(got) != n {
		t.Errorf("usage errors sent requests: %+v", got[n:])
	}
}

// TestRoomDelete: kolo room delete (scheduled and --now), restore and
// pending (0032).
func TestRoomDelete(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "DELETE" && r.URL.Path == "/api/v1/rooms/batch" && r.URL.Query().Get("confirm") != "batch":
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"code":"bad_request","message":"add ?confirm=<room slug> to delete this room and every file in it"}}`))
		case r.Method == "DELETE" && r.URL.Path == "/api/v1/rooms/batch" && r.URL.Query().Get("now") == "1":
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"room":"batch","status":"deleting","deleting":"batch"}`))
		case r.Method == "DELETE" && r.URL.Path == "/api/v1/rooms/batch":
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"room":"batch","status":"pending_delete","delete_at":"2026-12-05T10:00:00Z"}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/batch/restore":
			w.Write([]byte(`{"room":{"slug":"batch","name":"Batch"}}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/me/rooms/pending-deletion":
			w.Write([]byte(`{"rooms":[{"slug":"batch","name":"Batch","delete_at":"2026-12-05T10:00:00Z"}]}`))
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
	n := len(got)
	for _, args := range [][]string{{"room", "delete", "batch"}, {"room", "delete", "--confirm", "batch"}, {"room", "pending", "x"}, {"room", "restore"}} {
		if code := ta.do(args...); code != exitUsage {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if len(got) != n {
		t.Fatalf("usage errors sent requests: %v", got[n:])
	}
	if code := ta.do("room", "delete", "#batch", "--confirm", "batch"); code != 0 || !strings.Contains(ta.out.String(), "#batch will be deleted on 2026-12-0") ||
		!strings.Contains(ta.out.String(), "kolo room restore batch cancels it") {
		t.Fatalf("delete: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last != "DELETE /api/v1/rooms/batch?confirm=batch" {
		t.Fatalf("delete request %s", last)
	}
	if code := ta.do("room", "delete", "batch", "--confirm", "wrong"); code == 0 || !strings.Contains(ta.errb.String(), "confirm=") {
		t.Fatalf("wrong confirm: %d %s", code, ta.errb)
	}
	if code := ta.do("room", "pending"); code != 0 || !strings.Contains(ta.out.String(), "#batch  Batch  deleted on 2026-12-0") {
		t.Fatalf("pending: %d %s", code, ta.out)
	}
	if code := ta.do("room", "restore", "batch"); code != 0 || !strings.Contains(ta.out.String(), "restored #batch: its deletion is cancelled") {
		t.Fatalf("restore: %d %s", code, ta.out)
	}
	if code := ta.do("room", "delete", "batch", "--confirm", "batch", "--now"); code != 0 || !strings.Contains(ta.out.String(), "deleting #batch now") {
		t.Fatalf("delete --now: %d %s", code, ta.out)
	}
	if last := got[len(got)-1]; last != "DELETE /api/v1/rooms/batch?confirm=batch&now=1" {
		t.Fatalf("delete --now request %s", last)
	}
}
