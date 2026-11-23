package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

func TestRunnersPage(t *testing.T) {
	dir := t.TempDir()
	bin := []byte("#!fake kolo for darwin/arm64\n")
	if err := os.WriteFile(filepath.Join(dir, "kolo-darwin-arm64"), bin, 0o644); err != nil {
		t.Fatal(err)
	}
	// Files that are not kolo builds are never served.
	if err := os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bin)
	hexSum := hex.EncodeToString(sum[:])
	e := newEnvWith(t, envOpts{DownloadsDir: dir})

	// Linked from the agents page.
	expect(t, e.get("/agents", e.alex), 200, `href="/agents/runners"`, "Run your agents")

	body := expect(t, e.get("/agents/runners", e.alex), 200, "Run your agents", "Agora never connects to your computer",
		"Create a runner key", "kolo-darwin-arm64", hexSum, "macOS, Apple silicon",
		"kolo config set --profile agora --url http://agora.test --key -", "kolo runner --profile agora",
		"--print-launchd &gt; ~/Library/LaunchAgents/dev.kolonnade.kolo.runner.plist", "--print-systemd", "up to 15 minutes",
		"No runner has reported in yet.")
	if strings.Contains(body, "kolo-linux-amd64") {
		t.Error("lists a build that is not there")
	}

	// Downloads need no sign-in.
	w := e.get("/downloads/kolo-darwin-arm64", store.Member{})
	if w.Code != 200 || w.Body.String() != string(bin) || w.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(w.Header().Get("Content-Disposition"), "kolo-darwin-arm64") {
		t.Fatalf("download: %d %q %v", w.Code, clip(w.Body.String()), w.Header())
	}
	expect(t, e.get("/downloads/SHA256SUMS", store.Member{}), 200, hexSum+"  kolo-darwin-arm64\n")
	for _, p := range []string{"/downloads/secret.txt", "/downloads/kolo-linux-amd64", "/downloads/..%2Fsecret.txt"} {
		if w := e.get(p, store.Member{}); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
	}

	// One click makes a runner key, shown once.
	w = e.post("/agents/runners/key", e.alex, url.Values{})
	body = expect(t, w, 200, `Runner key “runner” created.`, "agora_")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("the page with the secret may be cached")
	}
	// A second one gets the next free label.
	expect(t, e.post("/agents/runners/key", e.alex, url.Values{}), 200, `Runner key “runner-2” created.`)
	if regexp.MustCompile(`agora_[A-Za-z0-9_-]{20,}`).FindString(body) == "" {
		t.Error("no secret on the page")
	}

	// The runner reports in, and shows with its CLIs and version.
	ks, _ := e.st.ListKeys(context.Background(), e.alex.ID)
	var keyID string
	for _, k := range ks {
		if k.Label == "runner" {
			keyID = k.ID
			if len(k.Scopes) != 1 || k.Scopes[0] != string(authz.AgentsRun) || k.ExpiresAt != nil {
				t.Fatalf("runner key %+v", k)
			}
		}
	}
	if err := e.st.RunnerHeartbeat(context.Background(), keyID, e.alex.ID, "studio-mac", "studio-mac.lan", "kolo v1.2.3",
		[]byte(`{"claude":{"version":"2.1.4"},"codex":{"version":"0.9"}}`)); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/agents/runners", e.alex), 200, "studio-mac", "studio-mac.lan", "claude 2.1.4", "codex 0.9", "kolo v1.2.3",
		`action="/agents/runners/`+keyID+`/revoke"`)
	// Mina sees none of it.
	if b := expect(t, e.get("/agents/runners", e.mina), 200); strings.Contains(b, "studio-mac") {
		t.Error("another member's runner is listed")
	}
	expect(t, e.post("/agents/runners/"+keyID+"/revoke", e.mina, url.Values{}), 404)

	// Revoke.
	w = e.post("/agents/runners/"+keyID+"/revoke", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/runners?done=revoked" {
		t.Fatalf("revoke: %d %s", w.Code, clip(w.Body.String()))
	}
	if b := expect(t, e.get("/agents/runners?done=revoked", e.alex), 200, "Runner key revoked."); strings.Contains(b, "studio-mac") {
		t.Error("a revoked runner is still listed")
	}
}

func TestRunnersPageWithoutDownloads(t *testing.T) {
	e := newEnv(t)
	expect(t, e.get("/agents/runners", e.alex), 200, "This server has no kolo downloads yet.")
	expect(t, e.get("/downloads/kolo-darwin-arm64", store.Member{}), 404)
	expect(t, e.get("/downloads/SHA256SUMS", store.Member{}), 404)
}

func TestAgentFormSpendProtection(t *testing.T) {
	e := newEnv(t)
	// New agents default to "Only me"; sharing is not offered when off.
	body := expect(t, e.get("/agents/new", e.alex), 200, `name="mention_policy" value="owner" checked`, "spend it", `name="max_runs_per_day"`)
	if strings.Contains(body, `name="shared"`) {
		t.Error("sharing offered with ALLOW_SHARED_AGENTS off")
	}
	expect(t, e.post("/agents", e.alex, url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "max_runs_per_day": {"lots"}}),
		422, "Enter a whole number of runs a day", `id="agent-max-runs-error"`, `value="lots"`)
	w := e.post("/agents", e.alex, url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "max_runs_per_day": {"20"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, clip(w.Body.String()))
	}
	a, err := e.st.AgentByRef(context.Background(), "elliot")
	if err != nil || a.MentionPolicy != "owner" || a.MaxRunsPerDay != 20 {
		t.Fatalf("agent %+v %v", a, err)
	}
	// No runner: the page says so and links to the runners page.
	expect(t, e.get("/agents/elliot", e.alex), 200, `value="20"`, "0 of 20 runs today", "data-runner-offline", `href="/agents/runners"`)
	expect(t, e.get("/agents", e.alex), 200, "Some of your agents have no runner online")
	// Saving without the limit clears it.
	w = e.post("/agents/elliot", e.alex, url.Values{"name": {"Elliot"}, "handle": {"elliot"}, "runtime": {"claude"}, "mention_policy": {"room"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("update: %d %s", w.Code, clip(w.Body.String()))
	}
	a, _ = e.st.AgentByRef(context.Background(), "elliot")
	if a.MentionPolicy != "room" || a.MaxRunsPerDay != 0 {
		t.Fatalf("agent %+v", a)
	}
	_ = api.MaxRunsPerDay
}

// Remove next to Revoke (0088): an offline runner is forgotten and its key
// revoked at once; an online one leaves the list and is told to remove
// itself at its next heartbeat.
func TestRunnersPageRemove(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mk := func(label, name string) string {
		expect(t, e.post("/agents/runners/key", e.alex, url.Values{"label": {label}}), 200)
		ks, _ := e.st.ListKeys(ctx, e.alex.ID)
		for _, k := range ks {
			if k.Label == label {
				if err := e.st.RunnerHeartbeat(ctx, k.ID, e.alex.ID, name, name+".lan", "kolo v1", []byte(`{"claude":{"version":"2"}}`)); err != nil {
					t.Fatal(err)
				}
				return k.ID
			}
		}
		t.Fatalf("no key %s", label)
		return ""
	}
	online, offline := mk("runner-a", "studio-mac"), mk("runner-b", "old-laptop")
	if _, err := e.st.Pool.Exec(ctx, `UPDATE runners SET seen_at = now() - interval '2 hours' WHERE key_id = $1`, offline); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/agents/runners", e.alex), 200,
		`action="/agents/runners/`+online+`/removal"`, `action="/agents/runners/`+online+`/revoke"`, "Remove runner", "Revoke key",
		"It is online, so it is told to remove itself", "It is offline, so Agora forgets it")
	// Not someone else's.
	expect(t, e.post("/agents/runners/"+offline+"/removal", e.mina, url.Values{}), 404)

	w := e.post("/agents/runners/"+offline+"/removal", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/runners?done=removed" {
		t.Fatalf("remove offline: %d %s %s", w.Code, w.Header().Get("Location"), clip(w.Body.String()))
	}
	if b := expect(t, e.get("/agents/runners?done=removed", e.alex), 200, "Runner removed.", "revoked its runner key"); strings.Contains(b, "old-laptop") {
		t.Error("a removed runner is still listed")
	}
	if ks, _ := e.st.ListKeys(ctx, e.alex.ID); !keyRevoked(ks, offline) {
		t.Error("the offline runner's key still works")
	}

	w = e.post("/agents/runners/"+online+"/removal", e.alex, url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/agents/runners?done=removing" {
		t.Fatalf("remove online: %d %s", w.Code, w.Header().Get("Location"))
	}
	if b := expect(t, e.get("/agents/runners?done=removing", e.alex), 200, "Runner removed.", "told to remove itself"); strings.Contains(b, "studio-mac") {
		t.Error("a runner told to remove itself is still listed")
	}
	if ks, _ := e.st.ListKeys(ctx, e.alex.ID); keyRevoked(ks, online) {
		t.Error("the online runner's key was revoked before it could unload its service")
	}
	if asked, err := e.st.RunnerRemoveRequested(ctx, online); err != nil || !asked {
		t.Errorf("remove requested %v %v", asked, err)
	}
}

func keyRevoked(ks []store.APIKey, id string) bool {
	for _, k := range ks {
		if k.ID == id {
			return k.RevokedAt != nil
		}
	}
	return true
}
