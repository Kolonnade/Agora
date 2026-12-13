package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// Warm terminals on the agent's page (0180): its owner sees "Warm in N
// rooms" with Watch (a tailnet link) and Stop; Stop asks the runner. The
// section isn't there for others or when nothing is warm.
func TestAgentWarmSection(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "studio")
	rm, _ := e.st.RoomFor(ctx, slug, e.alex.ID)
	form := url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "access": {"workspace"}, "mention_policy": {"owner"}}
	if w := e.post("/agents", e.alex, form); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	ag, err := e.st.AgentByRef(ctx, "elliot")
	if err != nil {
		t.Fatal(err)
	}
	if body := e.get("/agents/elliot", e.alex).Body.String(); strings.Contains(body, "data-agent-warm") {
		t.Error("a warm section with nothing warm")
	}
	k, err := e.st.CreateKey(ctx, store.NewKey{MemberID: e.alex.ID, Label: "mac", Hash: []byte("h-mac-0123456789abcdef0123456789"), Hint: "agora_m", Scopes: []string{"agents:run"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.RunnerReport(ctx, k.ID, e.alex.ID, "studio-mac", "studio-mac.lan", "kolo v1", []byte(`{"claude":{"version":"2"}}`), store.RunnerLoad{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := e.st.SetRunnerWarm(ctx, k.ID, []store.RunnerWarm{{AgentID: ag.ID, RoomID: rm.ID, Scope: "queue", Runtime: "claude", Since: now.Add(-time.Hour),
		LastUsed: now.Add(-5 * time.Minute), Terminal: "t1", WatchURL: "https://mac.tail1.ts.net:8443/#/t/t1/observer"}}); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/agents/elliot", e.alex), 200, `data-agent-warm`, "Warm in 1 room<", `href="/r/studio">#studio</a>`,
		"claude · coder · last turn 5 minutes ago", `href="https://mac.tail1.ts.net:8443/#/t/t1/observer" target="_blank"`,
		`action="/agents/elliot/warm/stop"`, `name="room" value="`+rm.ID+`"`)
	if w := e.post("/agents/elliot/warm/stop", e.alex, url.Values{"room": {rm.ID}}); w.Code != http.StatusSeeOther || !strings.HasSuffix(w.Header().Get("Location"), "#warm") {
		t.Fatalf("stop: %d %s", w.Code, w.Header().Get("Location"))
	}
	stops, err := e.st.TakeWarmStops(ctx, k.ID)
	if err != nil || len(stops) != 1 || stops[0].AgentID != ag.ID || stops[0].RoomID != rm.ID {
		t.Fatalf("stops %v %v", stops, err)
	}
	// Someone else: no section (they can't open the agent's page at all,
	// or see nothing of its warm processes).
	if body := e.get("/agents/elliot", e.mina).Body.String(); strings.Contains(body, "data-agent-warm") {
		t.Error("the warm section shown to someone else")
	}
}
