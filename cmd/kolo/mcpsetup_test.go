package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/config"
)

const (
	setupRunnerKey  = "agora_RunnerKey0123456789abcdefghijklmnopqrstu"
	setupSessionKey = "agora_SessionKey0123456789abcdefghijklmnopqrs"
)

// fakeSetupServer is Agora's connect flow and /api/v1/me for kolo mcp
// setup: the runner key reads nothing, the session key it hands out is a
// person's (unless old: then it hands out a runner key, as a server from
// before kolo mcp setup would).
type fakeSetupServer struct {
	*httptest.Server
	mu    sync.Mutex
	start map[string]any
	old   bool
}

func newFakeSetupServer(t *testing.T) *fakeSetupServer {
	f := &fakeSetupServer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		switch r.URL.Path {
		case "/api/v1/connect":
			f.start = in
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "dev-1", "user_code": "BCDF-GHJK",
				"verify_url": f.URL + "/connect?code=BCDF-GHJK", "interval": 0, "expires_in": 600})
		case "/api/v1/connect/poll":
			key := setupSessionKey
			if f.old {
				key = setupRunnerKey
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "approved", "purpose": "mcp", "key": key, "label": "mini",
				"member": map[string]any{"handle": "brennan", "name": "Brennan"}, "agents": []string{}})
		case "/api/v1/me":
			me := map[string]any{"member": map[string]any{"id": "m1", "handle": "brennan", "name": "Brennan"}}
			switch r.Header.Get("Authorization") {
			case "Bearer " + setupRunnerKey:
				me["key"] = map[string]any{"id": "k1", "label": "runner-mac", "scopes": []string{"agents:run"}}
			case "Bearer " + setupSessionKey:
				me["key"] = map[string]any{"id": "k2", "label": "mini", "scopes": []string{"rooms:read", "messages:write", "tasks:write", "assets:read", "assets:write"}}
			default:
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(me)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// fakeHarnesses puts fake claude, codex and kolo binaries first on PATH.
// claude and codex log their arguments; claude mcp add also writes
// ~/.claude.json as Claude Code would, so a second run sees it.
func fakeHarnesses(t *testing.T, home string) (log string) {
	t.Helper()
	bin := t.TempDir()
	log = filepath.Join(t.TempDir(), "calls.log")
	claude := `#!/bin/sh
echo "claude $*" >> "` + log + `"
if [ "$1 $2" = "mcp add" ]; then
  shift 6
  cmd=$1; shift
  args=""
  for a in "$@"; do args="$args${args:+,}\"$a\""; done
  printf '{"mcpServers":{"agora":{"type":"stdio","command":"%s","args":[%s]}}}' "$cmd" "$args" > "` + home + `/.claude.json"
fi
`
	codex := "#!/bin/sh\necho \"codex $*\" >> \"" + log + "\"\n"
	for name, src := range map[string]string{"claude": claude, "codex": codex, "kolo": "#!/bin/sh\nexit 0\n"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(src), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := mcpExecutable
	mcpExecutable = func() (string, error) { return filepath.Join(bin, "kolo"), nil }
	t.Cleanup(func() { mcpExecutable = old })
	return log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return slices.DeleteFunc(strings.Split(strings.TrimSpace(string(b)), "\n"), func(s string) bool { return s == "" })
}

func TestMCPSetupSignsInAndRegisters(t *testing.T) {
	stubConnect(t, nil)
	srv := newFakeSetupServer(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	log := fakeHarnesses(t, home)
	ta := newTestApp(t)
	// This computer has a runner profile only: its key can't read rooms.
	if err := ta.store.Save(&config.File{Default: "agora", Profiles: map[string]*config.Profile{"agora": {URL: srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	if err := ta.store.Keys.Set("agora", setupRunnerKey); err != nil {
		t.Fatal(err)
	}

	if code := ta.do("mcp", "setup", "--no-open"); code != 0 {
		t.Fatalf("setup: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	out := ta.out.String()
	for _, want := range []string{"BCDF-GHJK", "Approved by Brennan (@brennan)", `Saved profile "me"`,
		"Registered Agora with Claude Code (user scope): claude mcp add --scope user agora -- kolo mcp --profile me",
		"@brennan/mini", "claude --dangerously-load-development-channels server:agora", "check_messages", "reply"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out+ta.errb.String(), setupSessionKey) || strings.Contains(out+ta.errb.String(), setupRunnerKey) {
		t.Error("printed a key")
	}
	if srv.start["purpose"] != "mcp" || srv.start["name"] == "" {
		t.Errorf("connect request %v", srv.start)
	}
	if got := calls(t, log); len(got) != 1 || got[0] != "claude mcp add --scope user agora -- kolo mcp --profile me" {
		t.Fatalf("calls %q", got)
	}
	file, err := ta.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if p := file.Profiles["me"]; p == nil || p.URL != srv.URL || file.Default != "agora" {
		t.Fatalf("profiles %+v default %q", file.Profiles, file.Default)
	}
	if k, err := ta.store.Keys.Get("me"); err != nil || k != setupSessionKey {
		t.Fatalf("key %q %v", k, err)
	}

	// Again: the personal profile is found, the registration is equal,
	// nothing runs.
	if code := ta.do("mcp", "setup"); code != 0 {
		t.Fatalf("second setup: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	if out := ta.out.String(); !strings.Contains(out, `Using profile "me"`) || !strings.Contains(out, "already registered") || strings.Contains(out, "BCDF-GHJK") {
		t.Errorf("second setup:\n%s", out)
	}
	if got := calls(t, log); len(got) != 1 {
		t.Fatalf("second setup ran %q", got)
	}

	// A runner profile is refused, and says why.
	if code := ta.do("mcp", "setup", "--profile", "agora"); code == 0 {
		t.Fatalf("setup with the runner profile succeeded:\n%s", ta.out)
	}
	if e := ta.errb.String(); !strings.Contains(e, "rooms:read") || !strings.Contains(e, "runner key") {
		t.Errorf("refusal: %s", e)
	}

	// kolo doctor reports the registration and that its profile reads rooms.
	d := &doctorRun{a: ta.app, ctx: context.Background(), home: home, file: file, store: ta.store,
		scopes: map[string][]string{"me": {"rooms:read", "messages:write"}, "agora": {"agents:run"}}}
	d.checkMCP()
	if len(d.out) != 1 || d.out[0].Status != statusOK || !strings.Contains(d.out[0].Message, `profile "me", which can read rooms`) || d.out[0].Subject != "claude user" {
		t.Fatalf("doctor %+v", d.out)
	}
	// A registration with the runner profile: doctor warns.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"mcpServers":{"agora":{"command":"kolo","args":["mcp","--profile","agora"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	d.out = nil
	d.checkMCP()
	if len(d.out) != 1 || d.out[0].Status != statusWarn || !strings.Contains(d.out[0].Message, "can't read rooms") || !strings.Contains(d.out[0].Fix, "kolo mcp setup") {
		t.Fatalf("doctor %+v", d.out)
	}
	// A different registration is replaced.
	if code := ta.do("mcp", "setup"); code != 0 {
		t.Fatalf("third setup: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	if got := calls(t, log); len(got) != 3 || got[1] != "claude mcp remove --scope user agora" || got[2] != "claude mcp add --scope user agora -- kolo mcp --profile me" {
		t.Fatalf("replace ran %q", got)
	}
	// None registered: doctor says how.
	os.Remove(filepath.Join(home, ".claude.json"))
	d.out = nil
	d.checkMCP()
	if len(d.out) != 1 || d.out[0].Status != statusOK || !strings.Contains(d.out[0].Fix, "kolo mcp setup") {
		t.Fatalf("doctor %+v", d.out)
	}
}

func TestMCPSetupCodexAndOpenCode(t *testing.T) {
	stubConnect(t, nil)
	srv := newFakeSetupServer(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", "")
	log := fakeHarnesses(t, home)
	ta := newTestApp(t)
	if err := ta.store.Save(&config.File{Default: "work", Profiles: map[string]*config.Profile{"work": {URL: srv.URL}}}); err != nil {
		t.Fatal(err)
	}
	if err := ta.store.Keys.Set("work", setupSessionKey); err != nil {
		t.Fatal(err)
	}

	if code := ta.do("mcp", "setup", "--harness", "codex"); code != 0 {
		t.Fatalf("codex: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	if got := calls(t, log); len(got) != 1 || got[0] != "codex mcp add agora -- kolo mcp --profile work --no-channel" {
		t.Fatalf("calls %q", got)
	}
	if !strings.Contains(ta.out.String(), "no push from Agora yet") {
		t.Errorf("codex output:\n%s", ta.out)
	}
	if code := ta.do("mcp", "setup", "--harness", "codex", "--scope", "project"); code == 0 {
		t.Error("codex took --scope project")
	}

	// OpenCode: its config file, keeping what is there.
	cfg := filepath.Join(home, ".config", "opencode", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(`{"theme":"dark","mcp":{"other":{"type":"remote","url":"https://x"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := ta.do("mcp", "setup", "--harness", "opencode"); code != 0 {
		t.Fatalf("opencode: %d\n%s\n%s", code, ta.out, ta.errb)
	}
	var doc struct {
		Theme string `json:"theme"`
		MCP   map[string]struct {
			Type    string   `json:"type"`
			Command []string `json:"command"`
			URL     string   `json:"url"`
		} `json:"mcp"`
	}
	b, _ := os.ReadFile(cfg)
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Theme != "dark" || doc.MCP["other"].URL != "https://x" || doc.MCP["agora"].Type != "local" ||
		!slices.Equal(doc.MCP["agora"].Command, []string{"kolo", "mcp", "--profile", "work", "--no-channel"}) {
		t.Fatalf("opencode.json %s", b)
	}
	if code := ta.do("mcp", "setup", "--harness", "opencode"); code != 0 || !strings.Contains(ta.out.String(), "already registered") {
		t.Fatalf("opencode again: %d\n%s", code, ta.out)
	}
	regs := findMCPRegistrations(home, home, "")
	var kinds []string
	for _, r := range regs {
		if ok, prof := r.Kolo(); ok {
			kinds = append(kinds, r.Harness+":"+prof)
		}
	}
	// codex's fake does not write config.toml; OpenCode's file is read.
	if !slices.Equal(kinds, []string{"opencode:work"}) {
		t.Fatalf("registrations %+v", regs)
	}

	// OpenCode 2 keeps its servers in mcp.servers (0216): Agora is found
	// there, and changed there, not registered a second time.
	const old = `{"mcp":{"timeout":5,"servers":{"other":{"type":"local","command":["x"]},"agora":{"type":"local","command":["kolo","mcp","--profile","old"]}}}}`
	if err := os.WriteFile(cfg, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	regs = findMCPRegistrations(home, home, "")
	if len(regs) != 2 || regs[0].Name != "agora" || regs[1].Name != "other" {
		t.Fatalf("OpenCode 2's registrations %+v", regs)
	}
	if ok, prof := regs[0].Kolo(); !ok || prof != "old" {
		t.Errorf("OpenCode 2's registration %+v", regs[0])
	}
	if err := writeOpenCodeMCP(cfg, []string{"kolo", "mcp", "--profile", "work"}); err != nil {
		t.Fatal(err)
	}
	var doc2 struct {
		MCP struct {
			Agora   any
			Timeout int
			Servers map[string]struct{ Command []string }
		}
	}
	b, _ = os.ReadFile(cfg)
	if err := json.Unmarshal(b, &doc2); err != nil || doc2.MCP.Agora != nil || doc2.MCP.Timeout != 5 || len(doc2.MCP.Servers) != 2 ||
		!slices.Contains(doc2.MCP.Servers["agora"].Command, "work") {
		t.Errorf("%v in %s", err, b)
	}
}

// A server from before kolo mcp setup hands out a runner key: it is not
// saved.
func TestMCPSetupRefusesARunnerKeyFromAnOldServer(t *testing.T) {
	stubConnect(t, nil)
	srv := newFakeSetupServer(t)
	srv.old = true
	home := t.TempDir()
	t.Setenv("HOME", home)
	log := fakeHarnesses(t, home)
	ta := newTestApp(t)
	if code := ta.do("mcp", "setup", "--url", srv.URL, "--no-open"); code == 0 {
		t.Fatalf("setup succeeded:\n%s", ta.out)
	}
	if e := ta.errb.String(); !strings.Contains(e, "rooms:read") || !strings.Contains(e, "nothing was saved") {
		t.Errorf("error: %s", e)
	}
	if file, _ := ta.store.Load(); file != nil && len(file.Profiles) != 0 {
		t.Errorf("saved %+v", file.Profiles)
	}
	if got := calls(t, log); len(got) != 0 {
		t.Errorf("registered: %q", got)
	}
}

func TestCodexServers(t *testing.T) {
	got := codexServers(`model = "o3"
[mcp_servers.agora]
command = "/usr/local/bin/kolo"
args = ["mcp", "--profile", "me", "--no-channel"]

[mcp_servers."agora-public"]
url = "https://x/mcp/public"

[profiles.fast]
command = "nope"
`)
	if got["agora"].Command != "/usr/local/bin/kolo" || !slices.Equal(got["agora"].Args, []string{"mcp", "--profile", "me", "--no-channel"}) {
		t.Fatalf("agora %+v", got["agora"])
	}
	if _, ok := got["agora-public"]; !ok || len(got) != 2 {
		t.Fatalf("servers %+v", got)
	}
	r := mcpRegistration{Command: "/usr/local/bin/kolo", Args: got["agora"].Args}
	if ok, prof := r.Kolo(); !ok || prof != "me" {
		t.Fatalf("kolo %v %q", ok, prof)
	}
	if ok, _ := (mcpRegistration{Command: "kolo", Args: []string{"mcp", "--public"}}).Kolo(); ok {
		t.Error("--public counted")
	}
}
