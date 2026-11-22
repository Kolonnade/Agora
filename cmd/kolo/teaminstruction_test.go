package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestTeamInstruction: kolo team instruction shows, sets (with --expires and
// --pause-at) and clears a team's instruction (0048); usage mistakes send
// nothing.
func TestTeamInstruction(t *testing.T) {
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
		case r.URL.Path != "/api/v1/teams/core/instruction":
			http.NotFound(w, r)
		case r.Method == "GET":
			w.Write([]byte(`{"instruction":{"text":"Pause by 19:00.","set_by":"paige","set_at":"2026-11-21T17:00:00Z","pause_new_work_at":"2026-11-22T03:00:00Z","paused":false},"time_zone":"America/Los_Angeles","now":"Sat 21 Nov 2026 17:05 PST"}`))
		case r.Method == "PUT":
			w.Write([]byte(`{"instruction":{"text":"Deploying.","set_by":"brennan","set_at":"2026-11-21T17:00:00Z","paused":true,"pause_new_work_at":"2026-11-21T17:00:00Z"}}`))
		case r.Method == "DELETE":
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("team", "instruction", "core"); code != 0 || !strings.Contains(ta.out.String(), "Pause by 19:00.") ||
		!strings.Contains(ta.out.String(), "set by @paige") || !strings.Contains(ta.out.String(), "new work pauses at") ||
		!strings.Contains(ta.out.String(), "team time: Sat 21 Nov 2026 17:05 PST (America/Los_Angeles)") {
		t.Fatalf("show: %d %s %s", code, ta.out, ta.errb)
	}
	before := time.Now()
	if code := ta.do("team", "instruction", "core", "--set", "Deploying.", "--pause-at", "now", "--expires", "2h"); code != 0 ||
		!strings.Contains(ta.out.String(), "team core: instruction set") || !strings.Contains(ta.out.String(), "new work paused since") {
		t.Fatalf("set: %d %s %s", code, ta.out, ta.errb)
	}
	last := got[len(got)-1]
	exp, _ := time.Parse(time.RFC3339, last.Body["expires_at"].(string))
	pause, _ := time.Parse(time.RFC3339, last.Body["pause_new_work_at"].(string))
	if last.Method != "PUT" || last.Body["text"] != "Deploying." || exp.Sub(before) < 119*time.Minute || pause.After(time.Now()) {
		t.Fatalf("set request %+v", last)
	}
	if code := ta.do("team", "instruction", "core", "--clear"); code != 0 || !strings.Contains(ta.out.String(), "team core: instruction cleared") ||
		got[len(got)-1].Method != "DELETE" {
		t.Fatalf("clear: %d %s %s", code, ta.out, ta.errb)
	}
	n := len(got)
	for _, args := range [][]string{{"team", "instruction"}, {"team", "instruction", "core", "--clear", "--set", "x"},
		{"team", "instruction", "core", "--pause-at", "19:00"}, {"team", "instruction", "core", "--set", "x", "--expires", "soonish"}} {
		if code := ta.do(args...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	if len(got) != n {
		t.Fatalf("usage mistakes sent requests: %+v", got[n:])
	}
}

func TestParseWhen(t *testing.T) {
	loc := time.FixedZone("PST", -8*3600)
	now := time.Date(2026, 11, 21, 18, 30, 0, 0, loc)
	for in, want := range map[string]time.Time{
		"now":                  now,
		"2h":                   now.Add(2 * time.Hour),
		"+90m":                 now.Add(90 * time.Minute),
		"19:00":                time.Date(2026, 11, 21, 19, 0, 0, 0, loc),
		"07:00":                time.Date(2026, 11, 22, 7, 0, 0, 0, loc),
		"2026-11-23 09:15":     time.Date(2026, 11, 23, 9, 15, 0, 0, loc),
		"2026-11-21T20:00:00Z": time.Date(2026, 11, 21, 20, 0, 0, 0, time.UTC),
	} {
		got, err := parseWhen(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseWhen(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseWhen("later", now); err == nil {
		t.Error("parseWhen(later) succeeded")
	}
}
