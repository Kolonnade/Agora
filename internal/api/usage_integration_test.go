package api_test

import (
	"math"
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// usageReport is what kolo sends with a run's finish (0097).
func usageReport(runtime, model string, in, out, cacheRead int64, cost any, kind string, fresh bool) map[string]any {
	return map[string]any{"runtime": runtime, "model": model, "input_tokens": in, "output_tokens": out, "reasoning_tokens": 0,
		"cache_read_tokens": cacheRead, "cache_write_tokens": 0, "cost_usd": cost, "cost_kind": kind, "turns": 3, "tool_calls": 2,
		"fresh": fresh, "fresh_reason": map[bool]string{true: "no_session", false: ""}[fresh], "session_turns": 0, "session_chars": 0,
		"prompt_chars": 4000, "prompt_parts": map[string]int{"system": 3000, "user": 1000, "context_messages": 2}, "duration_ms": 12000}
}

func close6(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

// A run's usage is stored with its finish, shown to the agent's owner on
// its runs and the activity page (never to other room members), and summed
// by GET /api/v1/usage (0097).
func TestRunUsage(t *testing.T) {
	x := newTaskRunEnv(t)
	alex := x.e.Member("alex")
	x.b.Do("POST", "/api/v1/rooms/"+x.room.Slug+"/members", map[string]string{"member": "alex"}).Expect(t, http.StatusOK)
	a := x.e.As(alex)

	// A mention in the room: elliot replies, on a subscription.
	x.b.Post(x.room.Slug, "@elliot what's the plan?")
	c := x.claim(t)
	reply := x.e.Bearer(c.Run.Token).Post(x.room.Slug, "The plan is to ship on Tuesday.")
	// Bad usage is refused, and the run stays running.
	for _, bad := range []map[string]any{
		usageReport("claude", "m", -1, 1, 0, 0.1, "billed", true),
		usageReport("claude", "m", 1, 1, 0, 0.1, "free", true),
		usageReport("claude", "m", 1, 1, 0, -2, "billed", true),
	} {
		x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done", "usage": bad}).Expect(t, http.StatusBadRequest)
	}
	x.runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done", "reply_message_id": reply.ID,
		"usage": usageReport("claude", "claude-haiku-5-5", 1000, 200, 3000, 0.0046, "api_equivalent", true)}).Expect(t, http.StatusOK)

	// A task run: paige, billed, no reply.
	task := newTask(t, x.b, map[string]any{"room": x.room.Slug, "title": "Write the launch notes"})
	x.b.Post(x.room.Slug, "@paige please take this one", map[string]any{"thread_id": task.MessageID})
	c2 := x.claim(t)
	x.runner.Do("POST", "/api/v1/runner/runs/"+c2.Run.ID+"/finish", map[string]any{"status": "done",
		"usage": usageReport("opencode", "openrouter/deepseek/deepseek-v4.1-flash", 5000, 500, 0, 0.5, "billed", false)}).Expect(t, http.StatusOK)

	// A run without a price: tokens only, the kind forced to unknown.
	x.b.Post(x.room.Slug, "@elliot and the budget?")
	c3 := x.claim(t)
	x.runner.Do("POST", "/api/v1/runner/runs/"+c3.Run.ID+"/finish", map[string]any{"status": "failed", "error": "boom",
		"usage": usageReport("codex", "gpt-someday", 100, 10, 0, nil, "api_equivalent", true)}).Expect(t, http.StatusOK)

	// The owner sees the usage on the agent's runs.
	var runs struct {
		Runs []store.Run `json:"runs"`
	}
	x.b.Do("GET", "/api/v1/agents/elliot/runs", nil).Expect(t, http.StatusOK).JSON(t, &runs)
	var got *store.RunUsage
	for _, r := range runs.Runs {
		if r.ID == c.Run.ID {
			got = r.Usage
		}
	}
	if got == nil || got.Model != "claude-haiku-5-5" || got.Tokens != 4200 || got.CostUSD == nil || !close6(*got.CostUSD, 0.0046) ||
		got.CostKind != "api_equivalent" || got.Fresh == nil || !*got.Fresh || got.FreshReason != "no_session" || got.PromptParts["system"] != 3000 || got.Turns != 3 {
		t.Fatalf("elliot's run usage %+v", got)
	}

	// Room runs: the owner sees usage, another member does not.
	var rr struct {
		Runs []store.RoomRun `json:"runs"`
	}
	x.b.Do("GET", "/api/v1/rooms/"+x.room.Slug+"/runs", nil).Expect(t, http.StatusOK).JSON(t, &rr)
	if len(rr.Runs) < 3 || rr.Runs[0].Usage == nil {
		t.Fatalf("owner's room runs %+v", rr.Runs)
	}
	rr.Runs = nil
	a.Do("GET", "/api/v1/rooms/"+x.room.Slug+"/runs", nil).Expect(t, http.StatusOK).JSON(t, &rr)
	for _, r := range rr.Runs {
		if r.Usage != nil {
			t.Fatalf("alex sees brennan's agents' usage: %+v", r)
		}
	}

	// The activity page lists the recent runs with their usage.
	var act store.Activity
	x.b.Do("GET", "/api/v1/agents/activity", nil).Expect(t, http.StatusOK).JSON(t, &act)
	if len(act.Recent) != 3 || act.Recent[0].ID != c3.Run.ID || act.Recent[0].Usage == nil || act.Recent[0].Usage.CostUSD != nil ||
		act.Recent[0].Usage.CostKind != "unknown" || act.Recent[0].Agent != "elliot" {
		t.Fatalf("recent %+v", act.Recent)
	}

	// The summary: by agent, with costs split by kind.
	var sum struct {
		Usage store.UsageSummary `json:"usage"`
	}
	x.b.Do("GET", "/api/v1/usage?group_by=agent", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	tot := sum.Usage.Total
	if tot.Runs != 3 || tot.WithUsage != 3 || tot.Replies != 1 || tot.NoReply != 1 || tot.Failed != 1 || tot.Fresh != 2 ||
		!close6(tot.BilledUSD, 0.5) || !close6(tot.APIEquivalentUSD, 0.0046) || !close6(tot.CostUSD, 0.5046) || tot.RunsWithoutCost != 1 ||
		tot.Tokens != 4200+5500+110 || tot.CacheReadTokens != 3000 || tot.TokensPerReply != float64(tot.Tokens) || tot.PromptChars != 4000 || tot.DurationSec != 12 {
		t.Fatalf("total %+v", tot)
	}
	if want := 3000.0 / (1000 + 3000 + 5000 + 100); !close6(tot.CacheHitRate, math.Round(want*1e4)/1e4) {
		t.Fatalf("cache hit rate %v, want %v", tot.CacheHitRate, want)
	}
	if len(sum.Usage.Groups) != 2 || sum.Usage.Groups[0].Key != "elliot" || sum.Usage.Groups[0].Runs != 2 || sum.Usage.Groups[1].Key != "paige" {
		t.Fatalf("groups %+v", sum.Usage.Groups)
	}
	// Filters: a task (its thread's runs), a reason, fresh, a room.
	sum = struct {
		Usage store.UsageSummary `json:"usage"`
	}{}
	x.b.Do("GET", "/api/v1/usage?task="+task.ID, nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 1 || !close6(sum.Usage.Total.BilledUSD, 0.5) {
		t.Fatalf("task %+v", sum.Usage.Total)
	}
	x.b.Do("GET", "/api/v1/usage?fresh=false", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 1 {
		t.Fatalf("fresh=false %+v", sum.Usage.Total)
	}
	x.b.Do("GET", "/api/v1/usage?reason=mention&group_by=runtime", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 3 || len(sum.Usage.Groups) != 3 || sum.Usage.Groups[0].Key != "claude" || sum.Usage.Groups[0].CacheHitRate != 0.75 {
		t.Fatalf("reason %+v", sum.Usage)
	}
	x.b.Do("GET", "/api/v1/usage?reason=assignment", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 0 {
		t.Fatalf("reason assignment %+v", sum.Usage.Total)
	}
	x.b.Do("GET", "/api/v1/usage?runtime=opencode&group_by=model", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 1 || sum.Usage.Groups[0].Key != "openrouter/deepseek/deepseek-v4.1-flash" {
		t.Fatalf("runtime %+v", sum.Usage)
	}
	x.b.Do("GET", "/api/v1/usage?room=%23"+x.room.Slug+"&period=24h&group_by=day&tz=America/Los_Angeles", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 3 || len(sum.Usage.Groups) < 1 {
		t.Fatalf("room by day %+v", sum.Usage)
	}
	x.b.Do("GET", "/api/v1/usage?room=nowhere", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 0 {
		t.Fatalf("another room %+v", sum.Usage.Total)
	}
	// Bad parameters.
	for _, q := range []string{"group_by=colour", "period=3x", "since=yesterday", "fresh=maybe", "tz=Mars/Base", "since=2026-01-01&until=2025-01-01"} {
		x.b.Do("GET", "/api/v1/usage?"+q, nil).Expect(t, http.StatusBadRequest)
	}
	// Someone else's agents never count.
	a.Do("GET", "/api/v1/usage", nil).Expect(t, http.StatusOK).JSON(t, &sum)
	if sum.Usage.Total.Runs != 0 {
		t.Fatalf("alex's usage %+v", sum.Usage.Total)
	}
}
