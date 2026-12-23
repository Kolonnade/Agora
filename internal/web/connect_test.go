package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// connectJSONReq posts JSON to a connect endpoint, signed out, with no key.
func (e *env) connectJSONReq(path string, body any) (*httptest.ResponseRecorder, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, testBase+path, strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = "192.0.2.7:4321"
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func (e *env) newConnect(runtimes ...string) (device, code string) {
	e.t.Helper()
	w, out := e.connectJSONReq("/api/v1/connect", map[string]any{"name": "studio-mac", "hostname": "Studio-Mac.local", "runtimes": runtimes})
	if w.Code != http.StatusCreated {
		e.t.Fatalf("connect: %d %s", w.Code, w.Body.String())
	}
	device, _ = out["device_code"].(string)
	code, _ = out["user_code"].(string)
	if len(device) < 40 || !regexp.MustCompile(`^[B-Z]{4}-[B-Z]{4}$`).MatchString(code) {
		e.t.Fatalf("codes %q %q", device, code)
	}
	if out["verify_url"] != testBase+"/connect?code="+code || out["interval"] == nil || out["expires_in"] != float64(600) {
		e.t.Fatalf("answer %v", out)
	}
	return device, code
}

func (e *env) poll(device string) (int, map[string]any) {
	e.t.Helper()
	w, out := e.connectJSONReq("/api/v1/connect/poll", map[string]any{"device_code": device})
	return w.Code, out
}

func TestConnectApprove(t *testing.T) {
	e := newEnv(t)
	device, code := e.newConnect("claude", "codex", "bogus")

	if st, out := e.poll(device); st != http.StatusPreconditionRequired || out["status"] != "pending" {
		t.Fatalf("pending poll: %d %v", st, out)
	}

	// The page and the form need a signed-in person.
	if w := e.get("/connect?code="+code, store.Member{}); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
		t.Fatalf("signed out page: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := e.post("/connect", store.Member{}, url.Values{"code": {code}, "action": {"approve"}}); w.Code != http.StatusFound {
		t.Fatalf("signed out approve: %d", w.Code)
	}

	body := expect(t, e.get("/connect?code="+strings.ToLower(strings.ReplaceAll(code, "-", "")), e.alex), 200,
		"Connect this computer?", "Studio-Mac.local", code, "Claude Code", "Codex", `name="name_claude"`, `value="Claude"`)
	if strings.Contains(body, "bogus") {
		t.Error("offers an unknown runtime")
	}

	// Another site cannot approve for you.
	form := url.Values{"code": {code}, "action": {"approve"}, "agent": {"claude"}, "name_claude": {"Claude"}, "name_codex": {"Codex"}}
	if w := e.req(http.MethodPost, "/connect", e.alex, form, "https://evil.example"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin approve: %d", w.Code)
	}
	w := e.post("/connect", e.alex, form)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("approve: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/connect?code="+code, e.alex), 200, "Connected", "@claude", "Go back to the terminal")
	// Someone else sees only that it was handled.
	expect(t, e.get("/connect?code="+code, e.mina), 200, "already handled")
	// It cannot be approved twice.
	if w := e.post("/connect", e.alex, form); w.Code != http.StatusConflict {
		t.Fatalf("second approve: %d", w.Code)
	}

	st, out := e.poll(device)
	if st != http.StatusOK || out["status"] != "approved" {
		t.Fatalf("approved poll: %d %v", st, out)
	}
	key, _ := out["key"].(string)
	if !strings.HasPrefix(key, "agora_") || out["label"] != "runner-studio-mac-local" || out["url"] != testBase {
		t.Fatalf("answer %v", out)
	}
	if ag, _ := out["agents"].([]any); len(ag) != 1 || ag[0] != "claude" {
		t.Fatalf("agents %v", out["agents"])
	}
	if m, _ := out["member"].(map[string]any); m["handle"] != e.alex.Handle {
		t.Fatalf("member %v", out["member"])
	}

	// The key is a runner key of alex's.
	r := httptest.NewRequest(http.MethodGet, testBase+"/api/v1/me", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	mw := httptest.NewRecorder()
	e.h.ServeHTTP(mw, r)
	if mw.Code != 200 || !strings.Contains(mw.Body.String(), `"agents:run"`) || !strings.Contains(mw.Body.String(), e.alex.Handle) {
		t.Fatalf("me with the key: %d %s", mw.Code, mw.Body.String())
	}

	// Exactly once.
	if st, out := e.poll(device); st != http.StatusGone || out["status"] != "used" {
		t.Fatalf("second pickup: %d %v", st, out)
	}

	// The starter agent exists, runs on claude, and is alex's; codex was not ticked.
	expect(t, e.get("/api/v1/agents/claude", e.alex), 200, `"runtime":"claude"`, `"mention_policy":"owner"`)
	if w := e.get("/api/v1/agents/codex", e.alex); w.Code != http.StatusNotFound {
		t.Errorf("codex agent made: %d", w.Code)
	}

	// The next computer is offered claude unticked (alex has one), and its
	// key label does not collide.
	device2, code2 := e.newConnect("claude")
	body = expect(t, e.get("/connect?code="+code2, e.alex), 200, "you already have @claude")
	if strings.Contains(body, `value="claude" checked`) {
		t.Error("claude ticked again")
	}
	e.post("/connect", e.alex, url.Values{"code": {code2}, "action": {"approve"}})
	if st, out := e.poll(device2); st != 200 || out["label"] != "runner-studio-mac-local-2" {
		t.Fatalf("second computer: %d %v", st, out)
	}
}

func TestConnectDenyExpireUnknown(t *testing.T) {
	e := newEnv(t)
	device, code := e.newConnect()
	expect(t, e.get("/connect?code="+code, e.alex), 200, "found no Claude Code, Codex or OpenCode")
	if w := e.post("/connect", e.alex, url.Values{"code": {code}, "action": {"deny"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("deny: %d", w.Code)
	}
	expect(t, e.get("/connect?code="+code, e.alex), 200, "Not connected.")
	if st, out := e.poll(device); st != http.StatusForbidden || out["status"] != "denied" {
		t.Fatalf("denied poll: %d %v", st, out)
	}

	device, code = e.newConnect("codex")
	if _, err := e.st.Pool.Exec(context.Background(), `UPDATE connect_requests SET expires_at = now() - interval '1 second' WHERE user_code = $1`, code); err != nil {
		t.Fatal(err)
	}
	expect(t, e.get("/connect?code="+code, e.alex), 200, "That code has expired.", "/install | sh")
	if w := e.post("/connect", e.alex, url.Values{"code": {code}, "action": {"approve"}}); w.Code != http.StatusConflict {
		t.Fatalf("approve expired: %d", w.Code)
	}
	if st, out := e.poll(device); st != http.StatusGone || out["status"] != "expired" {
		t.Fatalf("expired poll: %d %v", st, out)
	}

	if st, out := e.poll("not-a-real-device-code"); st != http.StatusGone || out["status"] != "expired" {
		t.Fatalf("unknown poll: %d %v", st, out)
	}
	expect(t, e.get("/connect?code=BBBB-BBBB", e.alex), 200, "No computer is waiting with that code.")
	expect(t, e.get("/connect", e.alex), 200, "Enter the code from your terminal")
	if w := e.post("/connect", e.alex, url.Values{"code": {"nope"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad code: %d", w.Code)
	}
	if w := e.post("/connect", e.alex, url.Values{"code": {strings.ToLower(code)}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/connect?code="+code {
		t.Fatalf("code entry: %d %q", w.Code, w.Header().Get("Location"))
	}
}

func TestConnectRateLimit(t *testing.T) {
	e := newEnv(t)
	for i := range connectPerIP {
		if w, _ := e.connectJSONReq("/api/v1/connect", map[string]any{"name": "x"}); w.Code != http.StatusCreated {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	if w, _ := e.connectJSONReq("/api/v1/connect", map[string]any{"name": "x"}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: %d", w.Code)
	}
	if w, _ := e.connectJSONReq("/api/v1/connect", "not an object"); w.Code != http.StatusBadRequest && w.Code != http.StatusTooManyRequests {
		t.Fatalf("bad body: %d", w.Code)
	}
}

func TestInstallScript(t *testing.T) {
	e := newEnv(t)
	w := e.get("/install", store.Member{})
	body := expect(t, w, 200, "BASE='http://agora.test'", `"$BASE/downloads/SHA256SUMS"`, "shasum -a 256", "sha256sum",
		"checksum mismatch", `"$dir/kolo" connect "$BASE" "$@" </dev/tty`, "set -eu", `$HOME/.local/bin`)
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content type %q", ct)
	}
	if sh, err := exec.LookPath("sh"); err == nil {
		f := filepath.Join(t.TempDir(), "install.sh")
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(sh, "-n", f).CombinedOutput(); err != nil {
			t.Fatalf("sh -n: %v\n%s", err, out)
		}
	}

	// The runners page leads with it, and the sidebar points there until a
	// runner reports in.
	expect(t, e.get("/agents/runners", e.alex), 200, "Connect a computer", "curl -fsSL http://agora.test/install | sh", "Manual setup")
	expect(t, e.get("/settings/keys", e.alex), 200, "Connect your computer with one command")

	// Run it for real against a server (a fresh env, so last): it installs
	// the build for this computer and execs kolo connect; a tampered build
	// installs nothing.
	if _, err := exec.LookPath("curl"); err == nil && (runtime.GOOS == "darwin" || runtime.GOOS == "linux") {
		runInstall(t, body)
	}
}

func runInstall(t *testing.T, script string) {
	t.Helper()
	arch := runtime.GOARCH
	dl := t.TempDir()
	name := "kolo-" + runtime.GOOS + "-" + arch
	fake := []byte("#!/bin/sh\necho \"FAKE KOLO: $*\"\n")
	if err := os.WriteFile(filepath.Join(dl, name), fake, 0o755); err != nil {
		t.Fatal(err)
	}
	e := newEnvWith(t, envOpts{DownloadsDir: dl})
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	script = strings.ReplaceAll(script, testBase, srv.URL)
	home := t.TempDir()
	shell := "SHELL="
	run := func() (string, error) {
		cmd := exec.Command("sh", "-s", "--", "--no-service")
		cmd.Stdin = strings.NewReader(script)
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", shell}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run()
	if err != nil || !strings.Contains(out, "FAKE KOLO: connect "+srv.URL+" --no-service") || !strings.Contains(out, "is not on your PATH") {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if fi, err := os.Stat(filepath.Join(home, ".local", "bin", "kolo")); err != nil || fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed kolo: %v", err)
	}
	// It puts kolo on the PATH of the shell in use, once (0213).
	shell = "SHELL=/bin/bash"
	for range 2 {
		if out, err := run(); err != nil || !strings.Contains(out, "in "+home+"/.bashrc. Open a new terminal") {
			t.Fatalf("install with bash: %v\n%s", err, out)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".bashrc")); strings.Count(string(b), `export PATH="`+home+`/.local/bin:$PATH"`) != 1 {
		t.Fatalf(".bashrc:\n%s", b)
	}
	// Tampered after the sums were taken: refuse.
	os.Remove(filepath.Join(home, ".local", "bin", "kolo"))
	e.ui.sums.sums = nil
	sum := sha256.Sum256(fake)
	if err := os.WriteFile(filepath.Join(dl, name), append(fake, '#'), 0o755); err != nil {
		t.Fatal(err)
	}
	// The server recomputes its sums from the file, so serve a stale list
	// the way a swapped download would look: SHA256SUMS for the old bytes.
	tampered := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
			_, _ = w.Write([]byte(hex.EncodeToString(sum[:]) + "  " + name + "\n"))
			return
		}
		e.h.ServeHTTP(w, r)
	}))
	defer tampered.Close()
	script = strings.ReplaceAll(script, srv.URL, tampered.URL)
	out, err = run()
	if err == nil || !strings.Contains(out, "checksum mismatch") || strings.Contains(out, "FAKE KOLO") {
		t.Fatalf("tampered install: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "kolo")); err == nil {
		t.Fatal("installed a tampered build")
	}
}
