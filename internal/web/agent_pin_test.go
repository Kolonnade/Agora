package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// The "Run on" choice on the new-agent form and the agent page pins an
// agent to one of the owner's runners (0067); the agent page, the Agents
// list and Activity say "pinned to yoyo, offline", and the Runners page
// shows each runner's computer, notes and pinned agents.
func TestAgentRunnerPinPages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	keys := map[string]string{}
	for i, rn := range []struct {
		name, runtimes string
		env            *store.RunnerEnvironment
		notes          string
	}{
		{"studio-mac", `{"claude":{"version":"2"}}`, &store.RunnerEnvironment{OS: "darwin", OSVersion: "macOS 15.1", Arch: "arm64", CPUs: 10, MemoryMB: 32768,
			Sandbox: "seatbelt", Network: "allow-list", Tools: []string{"git", "go", "node"}, Postgres: true, Browser: "Google Chrome"}, ""},
		{"yoyo", `{"opencode":{"version":"1"}}`, &store.RunnerEnvironment{OS: "linux", OSVersion: "Debian GNU/Linux 12 (bookworm)", Arch: "arm64",
			Hardware: "Raspberry Pi 5 Model B Rev 1.0", CPUs: 4, MemoryMB: 8192, Sandbox: "bwrap", Network: "open", Tools: []string{"git", "python3"}},
			"Raspberry Pi 5, 8 GB; no Postgres; OpenRouter models only"},
	} {
		k, err := e.st.CreateKey(ctx, store.NewKey{MemberID: e.alex.ID, Label: rn.name, Hash: []byte("h-" + rn.name + "-0123456789abcdef0123456789"),
			Hint: "agora_" + string(rune('a'+i)), Scopes: []string{"agents:run"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.st.RunnerReport(ctx, k.ID, e.alex.ID, rn.name, rn.name+".lan", "kolo v1", []byte(rn.runtimes),
			store.RunnerLoad{Environment: rn.env, Notes: rn.notes}); err != nil {
			t.Fatal(err)
		}
		keys[rn.name] = k.ID
	}

	// The new-agent form lists the runners with their CLIs.
	expect(t, e.get("/agents/new", e.alex), 200, `name="runner"`, "Run on", "Any runner of yours with its runtime",
		`<option value="`+keys["yoyo"]+`">yoyo · online · opencode</option>`, `<option value="`+keys["studio-mac"]+`">studio-mac · online · claude</option>`)
	// Pinned to a runner without the runtime: refused, the form kept.
	expect(t, e.post("/agents", e.alex, url.Values{"name": {"Dennis"}, "handle": {"dennis"}, "runtime": {"claude"}, "runner": {keys["yoyo"]}}),
		422, `id="agent-runner-error"`, "yoyo doesn&#39;t report claude")
	w := e.post("/agents", e.alex, url.Values{"name": {"Dennis"}, "handle": {"dennis"}, "runtime": {"opencode"}, "runner": {keys["yoyo"]},
		"access": {"workspace"}, "mention_policy": {"owner"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	body := expect(t, e.get("/agents/dennis", e.alex), 200, "pinned to yoyo, online", `<option value="`+keys["yoyo"]+`" selected>yoyo · online · has opencode</option>`,
		`studio-mac · online · no opencode</option>`, "Runs on yoyo", "Debian GNU/Linux 12 (bookworm), arm64 (Raspberry Pi 5 Model B Rev 1.0) · 4 CPUs, 8 GB · bubblewrap, network open · git, python3 · no Postgres · no headless browser",
		"Notes: Raspberry Pi 5, 8 GB; no Postgres; OpenRouter models only")
	if strings.Contains(body, "data-runner-offline") {
		t.Error("offline notice while yoyo is online")
	}
	expect(t, e.get("/agents", e.alex), 200, "pinned to yoyo, online")
	expect(t, e.get("/agents/runners", e.alex), 200, "macOS 15.1, arm64 · 10 CPUs, 32 GB · Seatbelt, network allow-list · git, go, node · Postgres reachable · browser: Google Chrome",
		"Notes: Raspberry Pi 5, 8 GB; no Postgres; OpenRouter models only", `Pinned here: <a class="mono" href="/agents/dennis">@dennis</a>`)

	// yoyo goes offline: the runs wait, and every page says so.
	if _, err := e.st.Pool.Exec(ctx, `UPDATE runners SET seen_at = now() - interval '10 minutes' WHERE key_id = $1`, keys["yoyo"]); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/agents/dennis", e.alex), 200, "pinned to yoyo, offline", "data-runner-offline", "Its runner, yoyo, is offline.")
	expect(t, e.get("/agents", e.alex), 200, "pinned to yoyo, offline")
	expect(t, e.get("/agents/activity", e.alex), 200, "Pinned to <strong>yoyo</strong>, offline: its runs wait for it.")

	// Back to any runner from the agent page.
	w = e.post("/agents/dennis", e.alex, url.Values{"name": {"Dennis"}, "handle": {"dennis"}, "runner": {""}, "access": {"workspace"}, "mention_policy": {"owner"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("unpin: %d %s", w.Code, clip(w.Body.String()))
	}
	body = expect(t, e.get("/agents/dennis", e.alex), 200, `<option value="" selected>Any runner of yours with its runtime</option>`)
	if strings.Contains(body, "pinned to") {
		t.Error("still pinned")
	}
	// And pinned again from it.
	w = e.post("/agents/dennis", e.alex, url.Values{"name": {"Dennis"}, "handle": {"dennis"}, "runner": {keys["yoyo"]}, "access": {"workspace"}, "mention_policy": {"owner"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("pin: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/agents/dennis", e.alex), 200, "pinned to yoyo, offline")
}
