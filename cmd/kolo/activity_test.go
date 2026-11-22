package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestAgentsActivity(t *testing.T) {
	started := time.Now().Add(-4 * time.Minute).UTC().Format(time.RFC3339)
	queued := time.Now().Add(-90 * time.Second).UTC().Format(time.RFC3339)
	finished := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	busy := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agents/activity" || r.Header.Get("Authorization") != "Bearer "+kolotest.Key {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !busy {
			w.Write([]byte(`{"runners":[],"agents":[{"handle":"dennis","mine":true,"state":"idle"}],"counts":{"idle":1}}`))
			return
		}
		w.Write([]byte(`{"runners":[{"name":"studio-mac","online":true,"concurrency":3,"running":1,
			"workers":[{"pid":4812,"state":"active","runs":[]},{"pid":4410,"version":"v0.9.0","state":"draining","runs":["r1"]}]}],
		"agents":[
			{"handle":"elliot","mine":true,"state":"running","running":{"id":"r1","reason":"mention","room":{"slug":"studio"},"started_at":"` + started + `","runner":"studio-mac","worker":{"pid":4410,"state":"draining"}}},
			{"handle":"fizz","mine":true,"state":"queued","queued":[{"id":"r2","reason":"routed","room":{"slug":"lab"},"created_at":"` + queued + `","waiting":"no_slot"}]},
			{"handle":"dennis","mine":true,"state":"idle","last":{"id":"r0","room":{"slug":"lab"},"finished_at":"` + finished + `","result":"NO_REPLY"}},
			{"handle":"gideon","mine":false,"owner":{"handle":"mina"},"state":"busy","busy_in":{"slug":"studio"}}],
		"counts":{"running":1,"queued":1,"idle":1}}`))
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("agents", "activity"); code != 0 {
		t.Fatalf("agents activity: %d %s", code, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{
		"@elliot         running  #studio  mention, for 4m on studio-mac (draining worker 4410)",
		"@fizz           queued   #lab  routed, waiting 1m: no_slot",
		"@dennis         idle     last run 2h ago in #lab: NO_REPLY",
		"@gideon         busy     shared by @mina, in #studio",
		"runner studio-mac: 1 of 3 slots in use",
		"  worker 4410 draining (kolo v0.9.0): 1 run(s)",
		"1 running · 1 queued · 1 idle\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if code := ta.do("agents", "activity", "--json"); code != 0 || !strings.Contains(ta.out.String(), `"waiting": "no_slot"`) {
		t.Fatalf("--json: %d %s", code, ta.out)
	}
	busy = false
	if code := ta.do("agents"); code != 0 || !strings.Contains(ta.out.String(), "0 running · 0 queued · 1 idle · no runs in progress") {
		t.Fatalf("quiet: %d %s", code, ta.out)
	}
	if code := ta.do("agents", "list"); code != 2 {
		t.Fatalf("unknown subcommand: %d", code)
	}
}
