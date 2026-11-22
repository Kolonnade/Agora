package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestTeamRoster: kolo team create --roster makes the team, then its
// roster; team pipeline sets the pipeline and duties (0018).
func TestTeamRoster(t *testing.T) {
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
		case r.Method == "POST" && r.URL.Path == "/api/v1/teams":
			w.Write([]byte(`{"team":{"slug":"core","name":"Core"}}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/teams/core/roster":
			w.Write([]byte(`{"team":{"slug":"core","pipeline":true},"agents":[{"role":"pm","handle":"core-pm"},{"role":"coder","handle":"core-coder-1"},{"role":"reviewer","handle":"core-reviewer"}]}`))
		case r.Method == "GET" && r.URL.Path == "/api/v1/teams/core":
			w.Write([]byte(`{"team":{"slug":"core","name":"Core","pm":null,"rooms":[{"slug":"dev"}]},"members":[{"handle":"brennan","kind":"person","role":"owner"},` +
				`{"handle":"elliot","kind":"agent","role":"member"}],"duties":{"elliot":"coder"},"pm_warning":"no_pm"}`))
		case r.Method == "PATCH" && r.URL.Path == "/api/v1/teams/core":
			w.Write([]byte(`{"team":{"slug":"core","pipeline":false},"duties":{"elliot":"coder"}}`))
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
	if code := ta.do("team", "create", "Core", "--roster", "--coders", "1", "--no-planner", "--runtime", "reviewer=claude:claude-sonnet-5-5"); code != 0 ||
		!strings.Contains(ta.out.String(), "created team core (Core) with its roster") || !strings.Contains(ta.out.String(), "@core-reviewer") ||
		!strings.Contains(ta.out.String(), "pipeline on for team core") {
		t.Fatalf("create: %d %s %s", code, ta.out, ta.errb)
	}
	got = got[len(got)-2:]
	if got[0].Body["name"] != "Core" {
		t.Fatalf("requests %+v", got)
	}
	rb := got[1].Body
	rt, _ := rb["runtimes"].(map[string]any)
	rv, _ := rt["reviewer"].(map[string]any)
	if rb["coders"] != float64(1) || rb["planner"] != false || rv["runtime"] != "claude" || rv["model"] != "claude-sonnet-5-5" {
		t.Fatalf("roster request %+v", rb)
	}
	if code := ta.do("team", "pipeline", "core", "--off", "--duty", "@elliot=coder", "--duty", "vera=none"); code != 0 ||
		!strings.Contains(ta.out.String(), "team core: pipeline off") || !strings.Contains(ta.out.String(), "@elliot coder") {
		t.Fatalf("pipeline: %d %s %s", code, ta.out, ta.errb)
	}
	last := got[len(got)-1]
	d, _ := last.Body["duties"].(map[string]any)
	if last.Body["pipeline"] != false || d["elliot"] != "coder" || d["vera"] != "" {
		t.Fatalf("pipeline request %+v", last)
	}
	if code := ta.do("team", "pipeline", "core", "--on", "--off"); code == 0 {
		t.Fatal("--on and --off together")
	}
	// team show prints the PM warning (0063).
	ta.out.Reset()
	if code := ta.do("team", "show", "core"); code != 0 {
		t.Fatalf("show: %d %s", code, ta.errb)
	}
	for _, want := range []string{"team core (Core)", "pm        none", "the team has no PM (no_pm)", "/teams/core#s-team-pm", "#dev", "@elliot (agent, coder)"} {
		if !strings.Contains(ta.out.String(), want) {
			t.Errorf("show: no %q in\n%s", want, ta.out)
		}
	}
}
