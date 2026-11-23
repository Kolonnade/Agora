package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
)

func TestMoneyAndTokens(t *testing.T) {
	for in, want := range map[float64]string{12.345: "$12.35", 0.42: "$0.420", 0.00456: "$0.0046", 0.0000597: "$0.000060", 0: "$0"} {
		if got := money(in); got != want {
			t.Errorf("money(%v) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{950: "950", 1200: "1.2k", 12000: "12k", 34052: "34k", 1_260_000: "1.3M", 2_000_000: "2M"} {
		if got := kTokens(in); got != want {
			t.Errorf("kTokens(%d) = %q, want %q", in, got, want)
		}
	}
	if commas(1234567) != "1,234,567" || commas(999) != "999" {
		t.Fatal(commas(1234567))
	}
}

// A run's cost shows on the agent's reply for the agent's owner only, on
// Agents → Activity, on the agent's runs, as totals in the room's settings,
// and on the task's thread (0097).
func TestRunUsageWeb(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	core := e.createRoom(e.alex, "core")
	e.addMember(core, e.alex, e.mina)
	rm, _ := e.st.RoomFor(ctx, core, e.alex.ID)
	form := url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "access": {"chat"}, "mention_policy": {"owner"}, "scopes": {"rooms:read"}}
	if w := e.post("/agents", e.alex, form); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	if w := e.post("/agents/elliot/rooms", e.alex, url.Values{"room": {rm.ID}}); w.Code != http.StatusSeeOther {
		t.Fatalf("add: %d", w.Code)
	}
	e.post("/agents/runners/key", e.alex, url.Values{})
	ks, _ := e.st.ListKeys(ctx, e.alex.ID)
	var keyID string
	for _, k := range ks {
		if k.Label == "runner" {
			keyID = k.ID
		}
	}
	if err := e.st.RunnerReport(ctx, keyID, e.alex.ID, "studio-mac", "studio-mac.lan", "kolo v1.3.0", []byte(`{"claude":{"version":"2.1"}}`),
		store.RunnerLoad{Concurrency: 2}); err != nil {
		t.Fatal(err)
	}
	e.post("/r/"+core+"/messages", e.alex, url.Values{"body": {"@elliot summarise the plan"}})
	_, hash, hint, _ := keys.New()
	c, err := e.st.ClaimRun(ctx, keyID, e.alex.ID, []string{"claude"}, store.RunToken{Label: "run-test", Hash: hash, Hint: hint})
	if err != nil || c == nil {
		t.Fatalf("claim %+v %v", c, err)
	}
	elliot, err := e.st.MemberByHandleOrEmail(ctx, "elliot")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := e.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: elliot.ID, Body: "The plan: ship on Tuesday."}, store.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	cost, fresh := 0.0046, true
	u := &store.UsageReport{Runtime: "claude", Model: "claude-haiku-5-5", InputTokens: 2, OutputTokens: 4, CacheReadTokens: 11851, CacheWriteTokens: 22197,
		CostUSD: &cost, CostKind: "api_equivalent", Turns: 1, Fresh: &fresh, FreshReason: "no_session", PromptChars: 8000}
	if err := u.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.FinishRun(ctx, c.Run.ID, keyID, "done", "", reply.ID, u); err != nil {
		t.Fatal(err)
	}

	label := "≈ $0.0046 API-equivalent · 34k tokens"
	// The owner sees it on the reply, with the details on hover.
	body := expect(t, e.get("/r/"+core, e.alex), 200, `data-run-cost`, label, "cache read 11,851", "API-equivalent: a subscription run", "fresh session (no saved session)")
	if strings.Count(body, "data-run-cost") != 1 {
		t.Fatalf("cost shown on more than the reply:\n%s", clip(body))
	}
	// Another member of the room does not.
	if body := expect(t, e.get("/r/"+core, e.mina), 200, "The plan: ship on Tuesday."); strings.Contains(body, "data-run-cost") || strings.Contains(body, "$0.0046") {
		t.Fatal("mina sees the cost of alex's agent's run")
	}
	// The single-message fragment (live updates) carries it for the owner.
	expect(t, e.get("/r/"+core+"/m/"+reply.ID+"?bare=1", e.alex), 200, label)

	// Activity: the agent's last run, the recent runs and the totals.
	expect(t, e.get("/agents/activity", e.alex), 200, "data-recent-runs", label, "data-usage-card", "Usage · last 7 days", `data-usage-agent="@elliot"`, "API-equivalent $0.0046")
	expect(t, e.get("/agents/activity?usage=24h", e.alex), 200, "Usage · last 24 hours")
	// The agent's page: a Cost column.
	expect(t, e.get("/agents/elliot", e.alex), 200, `<th scope="col">Cost</th>`, label)
	// The room's settings: the owner's agents' usage here.
	expect(t, e.get("/r/"+core+"/settings", e.alex), 200, "data-usage-card", `data-usage-agent="@elliot"`)
	if body := expect(t, e.get("/r/"+core+"/settings", e.mina), 200); strings.Contains(body, "data-usage-card") {
		t.Fatal("mina, with no agents here, gets a usage card")
	}
}
