package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func roomStatusEntries(t *testing.T, c *tu.Client, room string) ([]store.StatusEntry, []map[string]any) {
	t.Helper()
	var raw struct {
		Entries []json.RawMessage `json:"entries"`
	}
	c.Do("GET", "/api/v1/rooms/"+room+"/status", nil).Expect(t, http.StatusOK).JSON(t, &raw)
	entries := make([]store.StatusEntry, len(raw.Entries))
	maps := make([]map[string]any, len(raw.Entries))
	for i, b := range raw.Entries {
		if err := json.Unmarshal(b, &entries[i]); err != nil {
			t.Fatalf("unmarshal status entry: %v", err)
		}
		if err := json.Unmarshal(b, &maps[i]); err != nil {
			t.Fatalf("unmarshal status map: %v", err)
		}
	}
	return entries, maps
}

// System status entries (0101): live working row, queued wait reasons,
// step visibility (owner default + per-agent share_steps), stop permissions
// (agent owner + room owner, not other members), fast stop via /steps,
// cancelled-run usage recording, and complete separation from messages.
func TestRoomStatusLifecycleAndAuth(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	mina := e.Member("mina")
	carlos := e.Member("carlos")
	// Mina owns Lab; Brennan and Carlos are members. Brennan owns @elliot.
	lab := e.Room(mina, "Lab", brennan, carlos)
	b, m, ca := e.As(brennan), e.As(mina), e.As(carlos)

	createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude", "mention_policy": "room"})
	createAgent(t, b, map[string]any{"handle": "joey", "name": "Joey", "runtime": "claude", "mention_policy": "room"})
	b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "joey"}).Expect(t, http.StatusOK)

	// Mark rooms read before triggering a run, so we can check unread counts stay 0 for status entries.
	m.Do("POST", "/api/v1/rooms/"+lab.Slug+"/read", map[string]int64{"seq": 0}).Expect(t, http.StatusNoContent)

	// 1. Queued with no runner online.
	trigger := b.Post(lab.Slug, "@elliot check the build")
	bEntries, rawMaps := roomStatusEntries(t, b, lab.Slug)
	if len(bEntries) != 1 {
		t.Fatalf("expected 1 status entry after mention, got %d: %+v", len(bEntries), bEntries)
	}
	if _, hasAuthor := rawMaps[0]["author"]; hasAuthor {
		t.Fatalf("status entry must not have an author field: %+v", rawMaps[0])
	}
	if bEntries[0].State != "queued" || bEntries[0].WaitReason != store.WaitNoRunner || bEntries[0].Subject == nil || bEntries[0].Subject.Handle != "elliot" {
		t.Fatalf("queued entry = %+v", bEntries[0])
	}
	if !bEntries[0].CanStop || !bEntries[0].CanSeeSteps {
		t.Errorf("owner should see can_stop and can_see_steps: %+v", bEntries[0])
	}
	// Carlos (regular member) sees queued + wait_reason, NOT can_stop or can_see_steps.
	cEntries, _ := roomStatusEntries(t, ca, lab.Slug)
	if len(cEntries) != 1 || cEntries[0].State != "queued" || cEntries[0].CanStop || cEntries[0].CanSeeSteps {
		t.Fatalf("regular member view = %+v", cEntries)
	}
	// Mina (room owner) sees can_stop=true, can_see_steps=false.
	mEntries, _ := roomStatusEntries(t, m, lab.Slug)
	if len(mEntries) != 1 || !mEntries[0].CanStop || mEntries[0].CanSeeSteps {
		t.Fatalf("room owner view = %+v", mEntries)
	}

	// 2. Runner comes online and claims the run.
	_, runnerSecret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(runnerSecret)
	beat(t, runner, 2)
	claimed := claim(t, runner)
	if claimed == nil || claimed.Run.Agent.Handle != "elliot" {
		t.Fatalf("claimed = %+v", claimed)
	}

	// 3. Runner sends live steps (including text mentioning @joey to prove status entries never wake agents).
	var stepResp struct {
		OK   bool `json:"ok"`
		Stop bool `json:"stop"`
	}
	runner.Do("POST", "/api/v1/runner/runs/"+claimed.Run.ID+"/steps", map[string]any{
		"steps": []map[string]any{
			{"text": "Reading internal/web/web.go", "tool": "read"},
			{"text": "Running go test ./... @joey", "tool": "bash"},
		},
	}).Expect(t, http.StatusOK).JSON(t, &stepResp)
	if !stepResp.OK || stepResp.Stop {
		t.Fatalf("stepResp = %+v", stepResp)
	}

	// Owner sees steps and current_step.
	bEntries, _ = roomStatusEntries(t, b, lab.Slug)
	if len(bEntries) != 1 || bEntries[0].State != "running" || !bEntries[0].CanSeeSteps ||
		bEntries[0].CurrentStep != "Running go test ./... @joey" || len(bEntries[0].Steps) != 2 {
		t.Fatalf("owner running entry = %+v", bEntries)
	}
	// Regular member and room owner do NOT see steps while share_steps=false.
	for name, cl := range map[string]*tu.Client{"carlos": ca, "mina": m} {
		es, _ := roomStatusEntries(t, cl, lab.Slug)
		if len(es) != 1 || es[0].State != "running" || es[0].CanSeeSteps || es[0].CurrentStep != "" || len(es[0].Steps) != 0 {
			t.Fatalf("%s should not see steps: %+v", name, es)
		}
	}

	// 4. Enable share_steps: now room members see the steps too.
	// First verify a hosted agent with agents:manage is refused from enabling share_steps.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"scopes": []string{"rooms:read", "messages:write", "agents:manage"}}).Expect(t, http.StatusOK)
	// Use a fresh run token on joey with agents:manage? Simpler: check agent refusal via joey's run token or dedicated test below.
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"share_steps": true}).Expect(t, http.StatusOK)
	cEntries, _ = roomStatusEntries(t, ca, lab.Slug)
	if len(cEntries) != 1 || !cEntries[0].CanSeeSteps || cEntries[0].CurrentStep != "Running go test ./... @joey" || len(cEntries[0].Steps) != 2 {
		t.Fatalf("carlos after share_steps=true = %+v", cEntries)
	}
	if cEntries[0].CanStop {
		t.Errorf("carlos still must not see can_stop even with share_steps=true")
	}

	// 5. Stop permissions: Carlos gets 404; Mina (room owner) CAN stop Elliot's run in her room!
	ca.Do("POST", "/api/v1/runs/"+claimed.Run.ID+"/cancel", nil).Expect(t, http.StatusNotFound)
	m.Do("POST", "/api/v1/runs/"+claimed.Run.ID+"/cancel", nil).Expect(t, http.StatusOK)

	// Next /steps poll tells runner stop=true promptly!
	runner.Do("POST", "/api/v1/runner/runs/"+claimed.Run.ID+"/steps", map[string]any{}).Expect(t, http.StatusOK).JSON(t, &stepResp)
	if stepResp.OK || !stepResp.Stop {
		t.Fatalf("expected stop=true after cancel, got %+v", stepResp)
	}

	// Settled status entry shows stopped by Mina and survives reload (GET /status).
	bEntries, _ = roomStatusEntries(t, b, lab.Slug)
	if len(bEntries) != 1 || bEntries[0].State != "stopped" || bEntries[0].CanStop || bEntries[0].Actor == nil || bEntries[0].Actor.Handle != "mina" || bEntries[0].SettledAt == nil {
		t.Fatalf("stopped entry = %+v", bEntries)
	}

	// 6. Runner reports partial usage on the cancelled run via /finish status=cancelled.
	cost := 0.0042
	runner.Do("POST", "/api/v1/runner/runs/"+claimed.Run.ID+"/finish", map[string]any{
		"status": "cancelled",
		"usage": map[string]any{
			"runtime": "claude", "model": "claude-sonnet-5-5",
			"input_tokens": 500, "output_tokens": 120,
			"cost_usd": cost, "cost_kind": "billed",
			"turns": 1, "tool_calls": 2,
		},
	}).Expect(t, http.StatusOK)

	// Cancelled run usage is recorded and visible in /agents/elliot/runs and /usage.
	var runsOut struct {
		Runs []store.Run `json:"runs"`
	}
	b.Do("GET", "/api/v1/agents/elliot/runs", nil).Expect(t, http.StatusOK).JSON(t, &runsOut)
	if len(runsOut.Runs) != 1 || runsOut.Runs[0].Status != "cancelled" || runsOut.Runs[0].Usage == nil || runsOut.Runs[0].Usage.InputTokens != 500 {
		t.Fatalf("cancelled run usage not recorded: %+v", runsOut.Runs)
	}

	// 7. Non-input guarantees & events log retention:
	// - Step text is NEVER persisted in the events table (only {action, id, run_id, thread_id}).
	rows, err := e.Pool.Query(context.Background(), `SELECT data::text FROM events WHERE type = 'status'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, "internal/web/web.go") || strings.Contains(raw, "go test") || strings.Contains(raw, `"steps"`) {
			t.Fatalf("status event persisted step text in events table: %s", raw)
		}
	}
	// - @joey was NOT woken by the step text mentioning @joey.
	var joeyRuns struct {
		Runs []store.Run `json:"runs"`
	}
	b.Do("GET", "/api/v1/agents/joey/runs", nil).Expect(t, http.StatusOK).JSON(t, &joeyRuns)
	if len(joeyRuns.Runs) != 0 {
		t.Fatalf("status step text woke @joey: %+v", joeyRuns.Runs)
	}
	// - No status entry appears in read_room (GET /rooms/{room}/messages).
	var msgsOut struct {
		Messages []store.Message `json:"messages"`
	}
	b.Do("GET", "/api/v1/rooms/"+lab.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &msgsOut)
	if len(msgsOut.Messages) != 1 || msgsOut.Messages[0].ID != trigger.ID {
		t.Fatalf("read_room returned unexpected messages: %+v", msgsOut.Messages)
	}
	// - No status entry appears in get_thread.
	var threadOut struct {
		Replies []store.Message `json:"replies"`
	}
	b.Do("GET", "/api/v1/messages/"+trigger.ID+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &threadOut)
	if len(threadOut.Replies) != 0 {
		t.Fatalf("get_thread returned unexpected replies: %+v", threadOut.Replies)
	}
	// - No status entry appears in search.
	var searchOut struct {
		Results []map[string]any `json:"results"`
	}
	b.Do("GET", "/api/v1/search?q=internal/web/web.go", nil).Expect(t, http.StatusOK).JSON(t, &searchOut)
	if len(searchOut.Results) != 0 {
		t.Fatalf("search matched status step: %+v", searchOut.Results)
	}
	// - No unread count bump beyond the single trigger message, and no inbox/notifications for Mina from status entries.
	var rmOut struct {
		Room store.Room `json:"room"`
	}
	m.Do("GET", "/api/v1/rooms/"+lab.Slug, nil).Expect(t, http.StatusOK).JSON(t, &rmOut)
	if rmOut.Room.LastSeq != trigger.Seq || rmOut.Room.Unread != 1 {
		t.Fatalf("status entries bumped seq/unread: last_seq=%d unread=%d trigger.seq=%d", rmOut.Room.LastSeq, rmOut.Room.Unread, trigger.Seq)
	}
	var inboxOut struct {
		Items []map[string]any `json:"items"`
	}
	m.Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inboxOut)
	if len(inboxOut.Items) != 0 {
		t.Fatalf("status entries created inbox items: %+v", inboxOut.Items)
	}

	// 8. A finished run (done) removes its status entry, and a subsequent run's context has no status entries.
	b.Post(lab.Slug, "@joey hello")
	joeyClaim := claim(t, runner)
	if joeyClaim == nil || joeyClaim.Run.Agent.Handle != "joey" {
		t.Fatalf("joey claim = %+v", joeyClaim)
	}
	for _, cm := range joeyClaim.Run.Context {
		if strings.Contains(cm.Body, "Reading internal/web/web.go") || strings.Contains(cm.Body, "stopped by") {
			t.Fatalf("status entry leaked into agent context: %+v", cm)
		}
	}
	// Verify a hosted agent run token with agents:manage CANNOT enable share_steps on itself or another agent.
	b.Do("PATCH", "/api/v1/agents/joey", map[string]any{"scopes": []string{"rooms:read", "messages:write", "agents:manage"}}).Expect(t, http.StatusOK)
	runner.Do("POST", "/api/v1/runner/runs/"+joeyClaim.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	// Joey's done entry must be removed, leaving only Elliot's settled stopped entry.
	bEntries, _ = roomStatusEntries(t, b, lab.Slug)
	if len(bEntries) != 1 || bEntries[0].Subject.Handle != "elliot" {
		t.Fatalf("expected done entry removed, got %+v", bEntries)
	}

	// Next claim for joey has agents:manage scope on its token: verify share_steps widening is refused.
	b.Post(lab.Slug, "@joey try widening")
	joeyClaim2 := claim(t, runner)
	joeyTok := e.Bearer(joeyClaim2.Run.Token)
	joeyTok.Do("PATCH", "/api/v1/agents/joey", map[string]any{"share_steps": true}).Expect(t, http.StatusForbidden)
	joeyTok.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"share_steps": false}).Expect(t, http.StatusOK)
	joeyTok.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"share_steps": true}).Expect(t, http.StatusForbidden)
	joeyTok.Do("POST", "/api/v1/agents", map[string]any{"handle": "sub", "runtime": "claude", "share_steps": true}).Expect(t, http.StatusForbidden)
	runner.Do("POST", "/api/v1/runner/runs/"+joeyClaim2.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	// 9. Requeued run clears steps from the failed attempt, and PruneStatusEntries drops expired settled rows.
	b.Post(lab.Slug, "@joey attempt one")
	requeueClaim := claim(t, runner)
	runner.Do("POST", "/api/v1/runner/runs/"+requeueClaim.Run.ID+"/steps", map[string]any{
		"steps": []map[string]any{{"text": "Reading stale_attempt.go", "tool": "read"}},
	}).Expect(t, http.StatusOK)
	// Expire lease so the next claim requeues it.
	if _, err := e.Pool.Exec(context.Background(), `UPDATE agent_runs SET lease_until = now() - interval '1 minute' WHERE id = $1`, requeueClaim.Run.ID); err != nil {
		t.Fatal(err)
	}
	requeueClaim2 := claim(t, runner)
	if requeueClaim2 == nil || requeueClaim2.Run.ID != requeueClaim.Run.ID {
		t.Fatalf("expected requeued run %s, got %+v", requeueClaim.Run.ID, requeueClaim2)
	}
	bEntries, _ = roomStatusEntries(t, b, lab.Slug)
	for _, ent := range bEntries {
		if ent.RunID != nil && *ent.RunID == requeueClaim.Run.ID && len(ent.Steps) != 0 {
			t.Fatalf("requeued run kept stale steps from earlier attempt: %+v", ent.Steps)
		}
	}
	runner.Do("POST", "/api/v1/runner/runs/"+requeueClaim.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	// Backdate Elliot's settled entry past retention and verify PruneStatusEntries removes it.
	if _, err := e.Pool.Exec(context.Background(), `UPDATE room_status_entries SET settled_at = now() - interval '25 hours' WHERE run_id = $1`, claimed.Run.ID); err != nil {
		t.Fatal(err)
	}
	pruned, err := e.Store.PruneStatusEntries(context.Background())
	if err != nil || pruned != 1 {
		t.Fatalf("PruneStatusEntries = %d, %v; want 1", pruned, err)
	}
	bEntries, _ = roomStatusEntries(t, b, lab.Slug)
	if len(bEntries) != 0 {
		t.Fatalf("expected pruned settled entry gone, got %+v", bEntries)
	}
}
