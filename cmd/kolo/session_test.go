package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestSessionCommands: kolo session list, actions and run (0035).
func TestSessionCommands(t *testing.T) {
	type req struct {
		Method, Path string
		Body         map[string]any
	}
	var got []req
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, req{r.Method, r.URL.EscapedPath(), body})
		w.Header().Set("Content-Type", "application/json")
		sess := `{"id":"s1","mention":"@offwhite/mini","harness":"claude-code","remote":"github.com/o/r","online":true,"busy":true,"last_seen":"2026-11-21T10:00:00Z",
			"actions":[{"name":"run-tests","description":"Run tests","kind":"command","callers":"owner_agents","confirm":false,
			"params":[{"name":"pkg","type":"string","pattern":"\\./.*","default":"./..."}]}]}`
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/sessions":
			w.Write([]byte(`{"sessions":[` + sess + `]}`))
		case r.Method == "GET" && r.URL.EscapedPath() == "/api/v1/sessions/@offwhite%2Fmini":
			w.Write([]byte(`{"session":` + sess + `}`))
		case r.Method == "POST" && r.URL.EscapedPath() == "/api/v1/sessions/@offwhite%2Fmini/actions/run-tests":
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"request":{"id":"q1","session":"@offwhite/mini","room":"agora","action":"run-tests","status":"pending"}}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/session-requests/q1":
			polls++
			w.Write([]byte(`{"request":{"id":"q1","session":"@offwhite/mini","room":"agora","action":"run-tests","status":"ok","exit_code":0,"output":"ok  ./internal/api"}}`))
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
	if code := ta.do("session", "list", "--online"); code != 0 || !strings.Contains(ta.out.String(), "@offwhite/mini") || !strings.Contains(ta.out.String(), "busy") {
		t.Fatalf("list: %d %s %s", code, ta.out, ta.errb)
	}
	ta.out.Reset()
	if code := ta.do("session", "actions", "@offwhite/mini"); code != 0 || !strings.Contains(ta.out.String(), "run-tests") ||
		!strings.Contains(ta.out.String(), "owner and their agents") || !strings.Contains(ta.out.String(), "default ./...") {
		t.Fatalf("actions: %d %s %s", code, ta.out, ta.errb)
	}
	ta.out.Reset()
	if code := ta.do("session", "run", "@offwhite/mini", "run-tests", "pkg=./internal/api", "--room", "#agora", "--wait", "5s"); code != 0 ||
		!strings.Contains(ta.out.String(), "ok (exit 0)") || !strings.Contains(ta.out.String(), "ok  ./internal/api") {
		t.Fatalf("run: %d %s %s", code, ta.out, ta.errb)
	}
	var call *req
	for i := range got {
		if got[i].Method == "POST" {
			call = &got[i]
		}
	}
	if call == nil || call.Body["room"] != "agora" || call.Body["args"].(map[string]any)["pkg"] != "./internal/api" || polls == 0 {
		t.Fatalf("run request %+v polls %d", call, polls)
	}
	if code := ta.do("session", "run", "@offwhite/mini", "run-tests", "pkg"); code == 0 {
		t.Error("an argument without = accepted")
	}
}
