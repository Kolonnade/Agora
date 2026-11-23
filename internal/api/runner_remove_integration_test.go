package api_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type removal struct {
	KeyID      string   `json:"key_id"`
	KeyLabel   string   `json:"key_label"`
	Name       string   `json:"name"`
	Removed    bool     `json:"removed"`
	Pending    bool     `json:"pending"`
	RunnerKey  bool     `json:"runner_key"`
	KeyRevoked bool     `json:"key_revoked"`
	Unpinned   []string `json:"unpinned"`
}

func runnerNames(t *testing.T, c *tu.Client) []string {
	t.Helper()
	var rt struct {
		Runners []store.Runner `json:"runners"`
	}
	c.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &rt)
	var out []string
	for _, u := range rt.Runners {
		out = append(out, u.Name)
	}
	slices.Sort(out)
	return out
}

func auditActions(t *testing.T, e *tu.Env, memberID string) []string {
	t.Helper()
	es, err := e.Store.AuditFor(context.Background(), memberID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range es {
		out = append(out, a.Action)
	}
	return out
}

// A runner key disconnects only its own runner (0088): Agora forgets it,
// unpins its agents, revokes the key; never another key.
func TestRunnerSelfRevoke(t *testing.T) {
	x := newHomeEnv(t) // brennan's runners mac (x.runner) and studio
	x.pinAgent(t, "vera", "studio", http.StatusOK)
	if got := runnerNames(t, x.b); !slices.Equal(got, []string{"mac", "studio"}) {
		t.Fatalf("runners %v", got)
	}

	// The plan changes nothing.
	var plan removal
	x.studio.Do("GET", "/api/v1/runner/self", nil).Expect(t, http.StatusOK).JSON(t, &plan)
	if !plan.Removed || plan.Pending || !plan.RunnerKey || !plan.KeyRevoked || plan.Name != "studio" || plan.KeyLabel != "studio" ||
		!slices.Equal(plan.Unpinned, []string{"vera"}) {
		t.Fatalf("plan %+v", plan)
	}
	x.beat(t, x.studio, "studio")
	if got := runnerNames(t, x.b); len(got) != 2 {
		t.Fatalf("the plan removed something: %v", got)
	}

	// A person can't use the runner endpoint with a browser session, and a
	// person's own key is never revoked by it.
	x.b.Do("DELETE", "/api/v1/runner/self", nil).Expect(t, http.StatusForbidden)
	_, personal := x.e.Key(x.e.Member("brennan"), api.KeyRequest{Label: "laptop", Scopes: []string{"rooms:read", "agents:run"}})
	pc := x.e.Bearer(personal)
	var kept removal
	pc.Do("DELETE", "/api/v1/runner/self", nil).Expect(t, http.StatusNotFound) // no runner on it: nothing to do
	x.beat(t, pc, "laptop")
	pc.Do("DELETE", "/api/v1/runner/self", nil).Expect(t, http.StatusOK).JSON(t, &kept)
	if !kept.Removed || kept.RunnerKey || kept.KeyRevoked {
		t.Fatalf("person's key %+v", kept)
	}
	pc.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK) // still works

	// studio disconnects itself; mac is untouched.
	var out removal
	x.studio.Do("DELETE", "/api/v1/runner/self", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Removed || !out.KeyRevoked || !slices.Equal(out.Unpinned, []string{"vera"}) {
		t.Fatalf("removed %+v", out)
	}
	x.studio.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "studio"}).Expect(t, http.StatusUnauthorized)
	if got := runnerNames(t, x.b); !slices.Equal(got, []string{"mac"}) {
		t.Fatalf("after: runners %v", got)
	}
	if ag := x.agent(t, "vera"); ag.Runner.Pinned {
		t.Fatalf("vera still pinned: %+v", ag.Runner)
	}
	x.beat(t, x.runner, "mac")
	// Again: the key no longer works, so there's nothing to do.
	x.studio.Do("DELETE", "/api/v1/runner/self", nil).Expect(t, http.StatusUnauthorized)
	if a := auditActions(t, x.e, x.e.Member("brennan").ID); !slices.Contains(a, "runner.disconnect") {
		t.Errorf("audit %v", a)
	}
}

// Remove on the web or kolo runner remove (0088): an offline runner goes at
// once; an online one is told to remove itself and claims nothing.
func TestRunnerRemoveByOwner(t *testing.T) {
	x := newHomeEnv(t)
	brennan := x.e.Member("brennan")
	ids := map[string]string{}
	var rt struct {
		Runners []store.Runner `json:"runners"`
	}
	x.b.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &rt)
	for _, u := range rt.Runners {
		ids[u.Name] = u.KeyID
	}
	x.pinAgent(t, "vera", "studio", http.StatusOK)

	// Only the owner: another person gets 404, a runner key 403.
	mina := x.e.Member("mina")
	x.e.As(mina).Do("DELETE", "/api/v1/runners/"+ids["studio"], nil).Expect(t, http.StatusNotFound)
	x.runner.Do("DELETE", "/api/v1/runners/"+ids["studio"], nil).Expect(t, http.StatusForbidden)

	// studio is online: it's asked to remove itself.
	var out removal
	x.b.Do("DELETE", "/api/v1/runners/"+ids["studio"], nil).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Pending || out.KeyRevoked || !slices.Equal(out.Unpinned, []string{"vera"}) {
		t.Fatalf("online removal %+v", out)
	}
	if got := runnerNames(t, x.b); !slices.Equal(got, []string{"mac"}) {
		t.Fatalf("a removed runner is still listed: %v", got)
	}
	if ag := x.agent(t, "vera"); ag.Runner.Pinned {
		t.Fatalf("vera still pinned: %+v", ag.Runner)
	}
	// Its next heartbeat says remove, and it claims nothing.
	var hb struct {
		Remove bool        `json:"remove"`
		Agents []agentStub `json:"agents"`
	}
	x.beat(t, x.studio, "studio").JSON(t, &hb)
	if !hb.Remove || len(hb.Agents) != 0 {
		t.Fatalf("heartbeat %+v", hb)
	}
	x.say(t, "@vera hello")
	x.none(t, x.studio, "a removed runner claims")
	x.claimAgent(t, x.runner, "vera")
	var mhb struct {
		Remove bool `json:"remove"`
	}
	x.beat(t, x.runner, "mac").JSON(t, &mhb)
	if mhb.Remove {
		t.Fatal("mac told to remove itself")
	}
	// It disconnects itself with its own key.
	x.studio.Do("DELETE", "/api/v1/runner/self", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Removed || !out.KeyRevoked {
		t.Fatalf("self after removal %+v", out)
	}

	// mac goes offline: removing it revokes its key at once.
	if _, err := x.e.Store.Pool.Exec(context.Background(), `UPDATE runners SET seen_at = now() - interval '1 hour' WHERE key_id = $1`, ids["mac"]); err != nil {
		t.Fatal(err)
	}
	x.b.Do("DELETE", "/api/v1/runners/"+ids["mac"], nil).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Pending || !out.Removed || !out.KeyRevoked {
		t.Fatalf("offline removal %+v", out)
	}
	x.runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac"}).Expect(t, http.StatusUnauthorized)
	if got := runnerNames(t, x.b); len(got) != 0 {
		t.Fatalf("runners %v", got)
	}
	a := auditActions(t, x.e, brennan.ID)
	if !slices.Contains(a, "runner.remove_requested") || !slices.Contains(a, "runner.remove") {
		t.Errorf("audit %v", a)
	}
}

// A runner asked to remove itself that goes offline instead is forgotten,
// and its key revoked, when its owner's runners are next listed.
func TestRunnerRemovalFinishedWhenOffline(t *testing.T) {
	x := newHomeEnv(t)
	var rt struct {
		Runners []store.Runner `json:"runners"`
	}
	x.b.Do("GET", "/api/v1/agents/runtimes", nil).Expect(t, http.StatusOK).JSON(t, &rt)
	var studio string
	for _, u := range rt.Runners {
		if u.Name == "studio" {
			studio = u.KeyID
		}
	}
	var out removal
	x.b.Do("DELETE", "/api/v1/runners/"+studio, nil).Expect(t, http.StatusOK).JSON(t, &out)
	if !out.Pending {
		t.Fatalf("%+v", out)
	}
	x.beat(t, x.studio, "studio") // still works while pending
	if _, err := x.e.Store.Pool.Exec(context.Background(), `UPDATE runners SET seen_at = now() - interval '1 hour' WHERE key_id = $1`, studio); err != nil {
		t.Fatal(err)
	}
	runnerNames(t, x.b)
	x.studio.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "studio"}).Expect(t, http.StatusUnauthorized)
}

type agentStub struct {
	Handle string `json:"handle"`
}
