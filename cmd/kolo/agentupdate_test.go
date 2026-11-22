package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// kolo agents update --runner pins an agent to a runner, or unpins it with
// any (0067).
func TestAgentsUpdateRunner(t *testing.T) {
	var patched map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agents/dennis" || r.Method != "PATCH" || r.Header.Get("Authorization") != "Bearer "+kolotest.Key {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewDecoder(r.Body).Decode(&patched)
		switch patched["runner"] {
		case "nope":
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"code":"no_runner","message":"runner: the agent's owner has no runner named nope (their runners: yoyo, mac; or any)"}}`))
		case "":
			w.Write([]byte(`{"agent":{"handle":"dennis","runtime":"opencode","runner":{"online":true,"name":"mac"}}}`))
		default:
			w.Write([]byte(`{"agent":{"handle":"dennis","runtime":"opencode","runner":{"online":false,"name":"yoyo","pinned":true}}}`))
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("agents", "update", "@dennis", "--runner", "yoyo"); code != 0 || patched["runner"] != "yoyo" ||
		!strings.Contains(ta.out.String(), "@dennis runs only on yoyo (offline: its runs wait for it)") {
		t.Fatalf("pin: %d %s %s %v", code, ta.out, ta.errb, patched)
	}
	if code := ta.do("agents", "update", "dennis", "--runner", "any"); code != 0 || patched["runner"] != "" ||
		!strings.Contains(ta.out.String(), "@dennis runs on any of your runners with opencode") {
		t.Fatalf("any: %d %s %s %v", code, ta.out, ta.errb, patched)
	}
	if code := ta.do("agents", "update", "dennis", "--runner", "nope"); code != 1 || !strings.Contains(ta.errb.String(), "no runner named nope") {
		t.Fatalf("unknown: %d %s", code, ta.errb)
	}
	if code := ta.do("agents", "update", "dennis"); code != 2 {
		t.Fatalf("nothing to change: %d", code)
	}
	if code := ta.do("agents", "update", "--runner", "yoyo"); code != 2 {
		t.Fatalf("no agent: %d", code)
	}
}

// kolo config set --runner-notes saves the runner's notes, which kolo
// runner checks (at most 500 characters) and shows.
func TestRunnerNotesConfig(t *testing.T) {
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", "https://agora.example", "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("config", "set", "--runner-notes", "Raspberry Pi 5, 8 GB; no Postgres"); code != 0 {
		t.Fatalf("notes: %d %s", code, ta.errb)
	}
	if code := ta.do("config", "show"); code != 0 || !strings.Contains(ta.out.String(), "Raspberry Pi 5, 8 GB; no Postgres") {
		t.Fatalf("show: %d %s", code, ta.out)
	}
	if code := ta.do("config", "set", "--runner-notes", strings.Repeat("x", 501)); code != 2 || !strings.Contains(ta.errb.String(), "--notes is 501 characters; at most 500") {
		t.Fatalf("long notes: %d %s", code, ta.errb)
	}
}
