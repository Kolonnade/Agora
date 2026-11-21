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
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/batch/retire":
			w.Write([]byte(`{"room":{"slug":"batch","name":"Batch","retired_at":"2026-11-21T10:00:00Z","retired_by":"brennan"}}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/batch/unretire":
			w.Write([]byte(`{"room":{"slug":"batch","name":"Batch"}}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/rooms/core/retire":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"owner_only","message":"only the room's owner (or the team's PM, for a work room it opened) can retire it"}}`))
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

	if code := ta.do("room", "retire", "#batch"); code != 0 || !strings.Contains(ta.out.String(), "retired #batch: archived and read-only") {
		t.Fatalf("retire: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last.Method != "POST" || last.Path != "/api/v1/rooms/batch/retire" || len(last.Body) != 0 {
		t.Fatalf("retire request %+v", last)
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
	for _, args := range [][]string{{"room"}, {"room", "archive", "batch"}, {"room", "retire"}, {"room", "unretire", "a", "b"}, {"room", "retire", "a", "--after", "1d"}} {
		if code := ta.do(args...); code != exitUsage {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if len(got) != n {
		t.Errorf("usage errors sent requests: %+v", got[n:])
	}
}
