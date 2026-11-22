package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestAgentsProfilesAndUse(t *testing.T) {
	active := "A"
	var patched map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agents/elliot" || r.Header.Get("Authorization") != "Bearer "+kolotest.Key {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "PATCH" {
			_ = json.NewDecoder(r.Body).Decode(&patched)
			if patched["active_profile"] == "Z" {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"not_found","message":"@elliot has no profile \"Z\"; its profiles are A, B"}}`))
				return
			}
			active = strings.ToUpper(patched["active_profile"])
		}
		rt, model, effort := "claude", "claude-opus-5-5", "high"
		if active == "B" {
			rt, model, effort = "codex", "", "xhigh"
		}
		w.Write([]byte(`{"agent":{"handle":"elliot","active_profile":"` + active + `","runtime":"` + rt + `","model":"` + model + `","effort":"` + effort + `",
			"profiles":[{"name":"A","runtime":"claude","model":"claude-opus-5-5","effort":"high","active":` + boolJSON(active == "A") + `,"available":true},
			{"name":"B","runtime":"codex","model":"","effort":"xhigh","active":` + boolJSON(active == "B") + `,"available":false}]}}`))
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("agents", "profiles", "@elliot"); code != 0 {
		t.Fatalf("profiles: %d %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{
		"* A  claude, model claude-opus-5-5, effort high\n",
		"  B  codex, model default, effort xhigh  (unavailable: no runner of the owner's is online for codex)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if code := ta.do("agents", "use", "elliot", "b"); code != 0 || !strings.Contains(ta.out.String(), "@elliot: profile A → B (codex, model default, effort xhigh), from its next run") ||
		patched["active_profile"] != "b" {
		t.Fatalf("use: %d %s %s %v", code, ta.out, ta.errb, patched)
	}
	if code := ta.do("agents", "use", "elliot", "B"); code != 0 || !strings.Contains(ta.out.String(), "@elliot already uses profile B") {
		t.Fatalf("use again: %d %s", code, ta.out)
	}
	if code := ta.do("agents", "use", "elliot", "Z"); code != 1 || !strings.Contains(ta.errb.String(), "its profiles are A, B") {
		t.Fatalf("unknown profile: %d %s", code, ta.errb)
	}
	if code := ta.do("agents", "use", "elliot"); code != 2 {
		t.Fatalf("use without a profile: %d", code)
	}
	if code := ta.do("agents", "profiles", "elliot", "--json"); code != 0 || !strings.Contains(ta.out.String(), `"active_profile": "B"`) {
		t.Fatalf("--json: %d %s", code, ta.out)
	}
}

func boolJSON(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
