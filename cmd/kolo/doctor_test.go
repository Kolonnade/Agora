package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/skills"
	"github.com/Kolonnade/Klimax/update"
)

// fakeAgora answers what kolo doctor asks: /me per key, teams, rooms,
// runtimes, and the skill.
type fakeAgora struct {
	mu          sync.Mutex
	pipeRunners []string
	duties      map[string]string
	leadWarning string
	pmWarning   string // a server from before 0069 sends only this
	methods     []string
	agents      []any // GET /api/v1/agents

}

const (
	runnerKey   = "agora_RunnerKey0123456789"
	personalKey = "agora_PersonKey0123456789"
)

func (f *fakeAgora) serve(skillH http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.methods = append(f.methods, r.Method)
		f.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/skills/") {
			skillH.ServeHTTP(w, r)
			return
		}
		js := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
		auth := r.Header.Get("Authorization")
		var scopes []string
		switch auth {
		case "Bearer " + runnerKey:
			scopes = []string{"agents:run"}
		case "Bearer " + personalKey:
			scopes = []string{"rooms:read", "messages:write", "tasks:write", "teams:manage"}
		default:
			w.WriteHeader(401)
			js(map[string]any{"error": map[string]string{"code": "unauthorized", "message": "invalid key"}})
			return
		}
		if r.URL.Path != "/api/v1/me" && !slices.Contains(scopes, "rooms:read") {
			w.WriteHeader(403)
			js(map[string]any{"error": map[string]string{"code": "missing_scope", "message": "this key lacks the rooms:read scope"}})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/me":
			js(map[string]any{"member": map[string]any{"handle": "brennan"}, "key": map[string]any{"label": "k", "scopes": scopes}})
		case "/api/v1/teams":
			js(map[string]any{"teams": []any{map[string]any{"slug": "app", "role": "owner", "pipeline": true, "rooms": []any{map[string]any{"slug": "dev"}}}}})
		case "/api/v1/teams/app":
			js(map[string]any{"team": map[string]any{"slug": "app", "pipeline": true}, "duties": f.duties, "lead_warning": f.leadWarning, "pm_warning": f.pmWarning})
		case "/api/v1/rooms":
			js(map[string]any{"rooms": []any{map[string]any{"slug": "dev", "repo": map[string]any{"remote": "github.com/you/app"}}}})
		case "/api/v1/agents":
			js(map[string]any{"agents": f.agents})
		case "/api/v1/agents/runtimes":
			var rs []any
			for _, n := range f.pipeRunners {
				rs = append(rs, map[string]any{"name": n, "online": true, "kinds": []string{"git_status", "task_job"}})
			}
			rs = append(rs, map[string]any{"name": "laptop", "online": true, "kinds": []string{"git_status"}})
			js(map[string]any{"runtimes": []any{}, "runners": rs})
		default:
			http.NotFound(w, r)
		}
	}
}

type doctorFixture struct {
	ta   *testApp
	fa   *fakeAgora
	url  string
	repo string
	home string
}

func newDoctorFixture(t *testing.T) *doctorFixture {
	t.Helper()
	fa := &fakeAgora{duties: map[string]string{"elliot": "coder", "vera": "reviewer"}}
	srv := httptest.NewServer(fa.serve(skills.Handler("test")))
	t.Cleanup(srv.Close)
	ta := newTestApp(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	writeRepo(t, repo, "#!/bin/sh\necho ok\n")
	file := &config.File{Default: "agora", Profiles: map[string]*config.Profile{
		"agora": {URL: srv.URL, Runner: &config.Runner{Flags: map[string][]string{"pipeline": {"true"}}}, Git: &config.Git{RepoPaths: map[string]string{"github.com/you/app": repo}}},
		"me":    {URL: srv.URL},
	}}
	if err := ta.store.Save(file); err != nil {
		t.Fatal(err)
	}
	ta.store.Keys.Set("agora", runnerKey)
	ta.store.Keys.Set("me", personalKey)

	pathDir := t.TempDir()
	exe := filepath.Join(pathDir, "kolo")
	os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755)
	old := doctorEnv
	t.Cleanup(func() { doctorEnv = old })
	doctorEnv = doctorDeps{
		exe:      func() (string, error) { return exe, nil },
		pathEnv:  func() string { return pathDir },
		lookPath: func(n string) (string, error) { return "/opt/bin/" + n, nil },
		version:  func(string) (string, error) { return "2.6.7", nil },
		services: func(string) []service {
			return []service{{Name: "dev.kolonnade.kolo.runner", File: "/x.plist", Installed: true, Loaded: true, Running: true, Exe: exe}}
		},
		parents: func() ([]runner.ParentStatus, error) {
			return []runner.ParentStatus{{Pid: 10, Name: "studio", Profile: "", Workers: []runner.WorkerStatus{{Pid: 11, State: runner.WorkerActive,
				WorkerInfo: runner.WorkerInfo{Version: versionString(), Concurrency: 3, Timeout: "3h0m0s", Budget: "1h0m0s", Stall: "15m0s",
					Flags: map[string][]string{"pipeline": {"true"}}}}}}}, nil
		},
		check: func(context.Context, *update.Source) (*update.Status, error) {
			return &update.Status{Have: "a", Want: "a"}, nil
		},
		home:    func() (string, error) { return home, nil },
		belfry:  func(context.Context, string) error { return nil },
		timeout: 5 * time.Second,
	}
	return &doctorFixture{ta: ta, fa: fa, url: srv.URL, repo: repo, home: home}
}

func (x *doctorFixture) run(t *testing.T) (int, []finding) {
	t.Helper()
	code := x.ta.do("doctor", "--json")
	var out struct {
		Findings []finding      `json:"findings"`
		Summary  map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(x.ta.out.Bytes(), &out); err != nil {
		t.Fatalf("doctor --json: %v\n%s\n%s", err, x.ta.out, x.ta.errb)
	}
	all := x.ta.out.String() + x.ta.errb.String()
	if strings.Contains(all, runnerKey) || strings.Contains(all, personalKey) || strings.Contains(all, "Key0123456789") {
		t.Fatalf("doctor printed a key: %s", all)
	}
	return code, out.Findings
}

func find(fs []finding, check, status string) *finding {
	for i, f := range fs {
		if f.Check == check && f.Status == status {
			return &fs[i]
		}
	}
	return nil
}

// snapshot lists every file under dirs with its content hash.
func snapshot(t *testing.T, dirs ...string) map[string]string {
	out := map[string]string{}
	for _, d := range dirs {
		filepath.Walk(d, func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() {
				b, _ := os.ReadFile(p)
				s := sha256.Sum256(b)
				out[p] = hex.EncodeToString(s[:]) + fi.ModTime().String()
			}
			return nil
		})
	}
	return out
}

func TestDoctorFindings(t *testing.T) {
	x := newDoctorFixture(t)
	before := snapshot(t, x.ta.dir, x.repo, x.home)

	// Not approved, and no runner takes pipeline jobs: two fails, exit 1.
	code, fs := x.run(t)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	// The runner's budget, stall window and backstop (0064).
	if rf := find(fs, "runner", statusOK); rf == nil || !strings.Contains(rf.Message, "budget 1h, stall 15m, backstop 3h") {
		t.Errorf("runner finding %+v", rf)
	}
	ap := find(fs, "approval", statusFail)
	if ap == nil || !ap.NeedsApproval || ap.Fix != "read .agora/config.json and its scripts with the owner, then: kolo broker allow "+x.repo {
		t.Errorf("approval finding %+v", ap)
	}
	pf := find(fs, "pipeline", statusFail)
	if pf == nil || !pf.NeedsApproval || !strings.Contains(pf.Fix, "kolo config set --runner-pipeline && kolo runner reload") {
		t.Errorf("pipeline finding %+v", pf)
	}
	sc := find(fs, "scopes", statusOK)
	if sc == nil || !strings.Contains(sc.Message, "runner key") {
		t.Errorf("runner key scopes %+v", fs)
	}
	for _, want := range []string{"kolo", "path", "service", "runner", "clis", "key", "build", "runners", "repo"} {
		if find(fs, want, statusOK) == nil {
			t.Errorf("no ok %s finding in %+v", want, fs)
		}
	}
	if after := snapshot(t, x.ta.dir, x.repo, x.home); !maps_equal(before, after) {
		t.Errorf("doctor changed files:\nbefore %v\nafter  %v", before, after)
	}
	for _, m := range x.fa.methods {
		if m != "GET" {
			t.Errorf("doctor sent a %s request", m)
		}
	}

	// Approved, one pipeline runner: all ok or warn, exit 0.
	x.ta.do("broker", "allow", x.repo)
	x.fa.pipeRunners = []string{"studio"}
	if code, fs = x.run(t); code != 0 {
		t.Errorf("exit %d: %+v", code, fs)
	}
	if f := find(fs, "approval", statusOK); f == nil || !strings.Contains(f.Message, "kolo pipeline check") {
		t.Errorf("approval ok %+v", fs)
	}

	// Several pipeline runners are fine since 0055; a stale approval fails.
	x.fa.pipeRunners = []string{"studio", "laptop2"}
	os.WriteFile(filepath.Join(x.repo, "scripts", "verify.sh"), []byte("#!/bin/sh\necho changed\n"), 0o700)
	code, fs = x.run(t)
	if code != 1 || !strings.Contains(x.ta.out.String(), "pipeline jobs go to studio, laptop2") || find(fs, "pipeline", statusWarn) != nil {
		t.Errorf("several runners: %d %+v", code, fs)
	}
	if f := find(fs, "approval", statusFail); f == nil || !strings.Contains(f.Message, "stale") || !f.NeedsApproval {
		t.Errorf("stale approval %+v", f)
	}

	// No duties, saved settings not applied, a build behind, two kolos.
	x.ta.do("broker", "allow", x.repo)
	x.fa.duties = map[string]string{}
	x.fa.pmWarning = "no_pm" // and a team without a lead (0063), from a server before 0069
	f, _ := x.ta.store.Load()
	f.Profiles["agora"].Runner.Flags["concurrency"] = []string{"6"}
	x.ta.store.Save(f)
	doctorEnv.check = func(context.Context, *update.Source) (*update.Status, error) {
		return &update.Status{Have: "aaaaaaaaaaaaaaaa", Want: "bbbbbbbbbbbbbbbb"}, nil
	}
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "kolo"), []byte("#!/bin/sh\n"), 0o755)
	path := doctorEnv.pathEnv()
	doctorEnv.pathEnv = func() string { return path + string(os.PathListSeparator) + other }
	_, fs = x.run(t)
	for check, fix := range map[string]string{"pipeline": "kolo team pipeline app --duty", "runner": "kolo runner reload", "build": "kolo update", "path": "rm ",
		"lead": "/teams/app#s-team-lead"} {
		w := find(fs, check, statusWarn)
		if w == nil || !strings.Contains(w.Fix, fix) {
			t.Errorf("%s warn with fix %q: %+v", check, fix, w)
		}
	}
	if w := find(fs, "runner", statusWarn); w == nil || !strings.Contains(w.Message, "--concurrency") {
		t.Errorf("stale settings %+v", w)
	}

	// An OpenCode agents can't run on.
	doctorEnv.version = func(string) (string, error) { return "3.0.0", nil }
	_, fs = x.run(t)
	if w := find(fs, "clis", statusFail); w == nil || !strings.Contains(w.Message, "OpenCode 3.0.0 isn't supported") {
		t.Errorf("unsupported OpenCode: %+v", w)
	}

	// A revoked key fails with how to replace it; text output marks the
	// fixes that need the owner's approval.
	x.ta.store.Keys.Set("me", "agora_Revoked00000000000")
	x.fa.pipeRunners = nil
	code = x.ta.do("doctor")
	out := x.ta.out.String()
	if code != 1 || !strings.Contains(out, "fail  key me") || !strings.Contains(out, "kolo config set --profile me --key -") ||
		!strings.Contains(out, "read-only") {
		t.Errorf("text output %d:\n%s", code, out)
	}
	if _, fs = x.run(t); find(fs, "scopes", statusWarn) == nil {
		t.Errorf("no personal key: want a scopes warning: %+v", fs)
	}
}

func maps_equal(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// A checkout given on the command line is checked even with no server.
func TestDoctorCheckoutArgument(t *testing.T) {
	x := newDoctorFixture(t)
	bare, _ := filepath.EvalSymlinks(t.TempDir())
	x.ta.do("doctor", "--json", bare)
	var out struct {
		Findings []finding `json:"findings"`
	}
	json.Unmarshal(x.ta.out.Bytes(), &out)
	var hit *finding
	for i, f := range out.Findings {
		if f.Check == "repo" && f.Subject == bare {
			hit = &out.Findings[i]
		}
	}
	if hit == nil || hit.Status != statusFail || !hit.NeedsApproval || !strings.Contains(hit.Message, ".agora/config.json") {
		t.Errorf("checkout without config: %+v", hit)
	}
}

func gitRepo(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// kolo pipeline check runs the approved verify script through the runner's
// verify, and refuses an unapproved one without running it (0056).
func TestPipelineCheck(t *testing.T) {
	ta := newTestApp(t)
	t.Setenv("HOME", t.TempDir())
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	marker := filepath.Join(t.TempDir(), "ran")
	writeRepo(t, repo, "#!/bin/sh\necho \"pipeline=$AGORA_PIPELINE ci=$CI repo=$AGORA_REPO\"\ntouch "+marker+"\ntest -f ok || { echo '--- FAIL: TestThing'; exit 3; }\n")
	gitRepo(t, repo)
	// The outer sandbox may not nest under the test's; the check uses the
	// profile's saved settings, as the runner does.
	ta.do("config", "set", "--url", "https://agora.example", "--no-verify", "--runner-outer-sandbox=false")

	if code := ta.do("pipeline", "check", repo); code != 1 || !strings.Contains(ta.errb.String(), "not approved") || !strings.Contains(ta.errb.String(), "kolo broker allow "+repo) {
		t.Errorf("unapproved: %d %s %s", code, ta.out, ta.errb)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("an unapproved script ran")
	}
	ta.do("broker", "allow", repo)

	// Fails: the committed tree has no ok file.
	code := ta.do("pipeline", "check", "--json", repo)
	var out struct {
		Check    runner.VerifyCheck `json:"check"`
		Approved bool               `json:"approved"`
	}
	if err := json.Unmarshal(ta.out.Bytes(), &out); err != nil {
		t.Fatalf("%v: %s %s", err, ta.out, ta.errb)
	}
	if code != 1 || out.Check.Passed || !out.Approved || !slices.Contains(out.Check.Failures, "--- FAIL: TestThing") ||
		!strings.Contains(out.Check.Output, "pipeline=1 ci=1 repo=") || strings.Contains(out.Check.Output, "repo="+repo+"\n") {
		t.Errorf("failing check %d: %+v", code, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Error("the approved script did not run")
	}

	// Uncommitted work is not built; committed work is.
	os.WriteFile(filepath.Join(repo, "ok"), nil, 0o600)
	if code := ta.do("pipeline", "check", repo); code != 1 {
		t.Errorf("uncommitted ok file was built: %d %s", code, ta.out)
	}
	cmd := exec.Command("git", "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qam", "ok")
	cmd.Dir = repo
	exec.Command("git", "-C", repo, "add", "ok").Run()
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	if code := ta.do("pipeline", "check", repo); code != 0 || !strings.Contains(ta.out.String(), "verify passed") || !strings.Contains(ta.out.String(), "no outer sandbox") {
		t.Errorf("passing check: %d %s %s", code, ta.out, ta.errb)
	}
	wts, _ := exec.Command("git", "-C", repo, "worktree", "list").Output()
	if strings.Count(string(wts), "\n") != 1 {
		t.Errorf("worktrees left behind: %s", wts)
	}
}

// kolo skill install puts the server's skill where each harness reads it,
// and update and status keep it in step (0056).
func TestSkillInstall(t *testing.T) {
	srv := httptest.NewServer(skills.Handler("test"))
	defer srv.Close()
	ta := newTestApp(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	ta.do("config", "set", "--url", srv.URL, "--no-verify")
	want, _ := skills.Files(skills.Name)

	if code := ta.do("skill", "install"); code != 0 {
		t.Fatalf("install: %d %s", code, ta.errb)
	}
	dir := filepath.Join(home, ".claude", "skills", "agora")
	for p, b := range want {
		got, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil || string(got) != string(b) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, skillMarker)); err != nil {
		t.Error("no marker")
	}

	// Codex: the files and one pointer line, kept once over reinstalls.
	agents := filepath.Join(home, ".codex", "AGENTS.md")
	os.MkdirAll(filepath.Dir(agents), 0o700)
	os.WriteFile(agents, []byte("# Mine\n\nkeep this\n"), 0o600)
	for range 2 {
		if code := ta.do("skill", "install", "--codex"); code != 0 {
			t.Fatalf("install --codex: %d %s", code, ta.errb)
		}
	}
	b, _ := os.ReadFile(agents)
	if strings.Count(string(b), skillPointerMark) != 1 || !strings.Contains(string(b), "keep this") ||
		!strings.Contains(string(b), filepath.Join(home, ".codex", "skills", "agora", "SKILL.md")) {
		t.Errorf("AGENTS.md:\n%s", b)
	}

	// --dir and --project.
	other := t.TempDir()
	if code := ta.do("skill", "install", "--dir", other); code != 0 {
		t.Errorf("--dir: %d %s", code, ta.errb)
	}
	if _, err := os.Stat(filepath.Join(other, "agora", "SKILL.md")); err != nil {
		t.Error(err)
	}
	proj, _ := filepath.EvalSymlinks(t.TempDir())
	os.WriteFile(filepath.Join(proj, "README"), []byte("x"), 0o600)
	gitRepo(t, proj)
	t.Chdir(proj)
	if code := ta.do("skill", "install", "--project", "--opencode"); code != 0 {
		t.Fatalf("--project --opencode: %d %s", code, ta.errb)
	}
	pb, _ := os.ReadFile(filepath.Join(proj, "AGENTS.md"))
	if _, err := os.Stat(filepath.Join(proj, ".opencode", "skills", "agora", "SKILL.md")); err != nil || !strings.Contains(string(pb), ".opencode/skills/agora/SKILL.md") {
		t.Errorf("project install: %v %s", err, pb)
	}

	// status: current; an older copy is out of date and update refreshes it;
	// a hand-edited one is left alone.
	ta.do("skill", "status", "--json")
	if strings.Count(ta.out.String(), `"state": "current"`) != 3 {
		t.Errorf("status: %s", ta.out)
	}
	old := map[string][]byte{"SKILL.md": []byte("old")}
	os.RemoveAll(dir)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), old["SKILL.md"], 0o644)
	sum, _ := skills.Digest(old)
	mk, _ := json.Marshal(skillMark{Name: "agora", SHA256: sum})
	os.WriteFile(filepath.Join(dir, skillMarker), mk, 0o644)
	codexSkill := filepath.Join(home, ".codex", "skills", "agora", "SKILL.md")
	os.WriteFile(codexSkill, []byte("my edits"), 0o644)
	ta.do("skill", "status")
	if !strings.Contains(ta.out.String(), "out_of_date") || !strings.Contains(ta.out.String(), "modified") {
		t.Errorf("status: %s", ta.out)
	}
	if code := ta.do("skill", "update"); code != 0 || !strings.Contains(ta.out.String(), dir+": updated") || !strings.Contains(ta.out.String(), "changed by hand") {
		t.Errorf("update: %d %s %s", code, ta.out, ta.errb)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "SKILL.md")); string(b) != string(want["SKILL.md"]) {
		t.Error("update did not refresh the copy")
	}
	if b, _ := os.ReadFile(codexSkill); string(b) != "my edits" {
		t.Error("update replaced a hand-edited copy")
	}

	// A copy kolo did not install, or a symlink to one, is left alone.
	mine := t.TempDir()
	os.WriteFile(filepath.Join(mine, "SKILL.md"), []byte("mine"), 0o644)
	os.RemoveAll(dir)
	os.Symlink(mine, dir)
	if code := ta.do("skill", "install"); code == 0 || !strings.Contains(ta.errb.String(), "symlink") {
		t.Errorf("replaced a symlink: %d %s", code, ta.errb)
	}
	if b, _ := os.ReadFile(filepath.Join(mine, "SKILL.md")); string(b) != "mine" {
		t.Error("wrote through the symlink")
	}
}

// The server serves the skill: files, manifest and a tarball that matches it.
func TestSkillServed(t *testing.T) {
	srv := httptest.NewServer(skills.Handler("v1"))
	defer srv.Close()
	m, files, err := fetchSkill(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if m.Server != "v1" || len(files) < 7 || !strings.Contains(string(files["SKILL.md"]), "name: agora") {
		t.Errorf("manifest %+v, %d files", m, len(files))
	}
	res, err := http.Get(srv.URL + "/skills/agora/references/pipeline.md")
	if err != nil || res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/markdown") {
		t.Errorf("file: %v %v", err, res)
	}
	for _, bad := range []string{"/skills/agora/../skills.go", "/skills/agora/nope.md", "/skills/other.json"} {
		if res, _ := http.Get(srv.URL + bad); res == nil || res.StatusCode != 404 {
			t.Errorf("%s: %v", bad, res)
		}
	}
}

// kolo doctor warns about an owner's checkout that is off its default
// branch, dirty or has stashes (0116).
func TestDoctorCheckout(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=O", "GIT_AUTHOR_EMAIL=o@example.com", "GIT_COMMITTER_NAME=O",
			"GIT_COMMITTER_EMAIL=o@example.com", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "a")
	check := func() finding {
		d := &doctorRun{}
		d.checkCheckout(dir, "github.com/o/app", "main")
		if len(d.out) != 1 {
			t.Fatalf("findings %+v", d.out)
		}
		return d.out[0]
	}
	if f := check(); f.Status != statusOK {
		t.Errorf("clean main: %+v", f)
	}
	git("switch", "-q", "-c", "agent/elliot/x")
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o644)
	f := check()
	if f.Status != statusWarn || !strings.Contains(f.Message, "on branch agent/elliot/x, not main") || !strings.Contains(f.Message, "1 untracked") {
		t.Errorf("off main and dirty: %+v", f)
	}
}

// kolo doctor reports full-access warnings (0107), dismissed ones as
// dismissed until their date, and an ok line when there are none.
func TestDoctorFullAccessWarnings(t *testing.T) {
	x := newDoctorFixture(t)
	until := time.Now().Add(72 * time.Hour)
	x.fa.agents = []any{
		map[string]any{"handle": "elliot", "access": "full", "warnings": []any{
			map[string]any{"kind": "others_can_wake", "title": "Full access: other agents or people can direct this agent.", "message": "Your other agents can wake it.",
				"fixes": []any{map[string]any{"label": "Only I can wake it", "patch": map[string]any{"mention_policy": "owner_only"}}}},
			map[string]any{"kind": "small_model", "title": "Full access needs an Opus-level model.", "message": "It runs on haiku.", "dismissed": true, "dismissed_until": until},
		}},
		map[string]any{"handle": "vera", "access": "workspace"},
	}
	_, fs := x.run(t)
	var got []finding
	for _, f := range fs {
		if f.Check == "full access" {
			got = append(got, f)
		}
	}
	if len(got) != 2 {
		t.Fatalf("full access findings: %+v", got)
	}
	if got[0].Subject != "@elliot" || got[0].Status != statusWarn || !strings.Contains(got[0].Fix, `"Only I can wake it" (mention_policy owner_only)`) || got[0].NeedsApproval {
		t.Errorf("wake finding: %+v", got[0])
	}
	if !strings.Contains(got[1].Message, "Opus-level") || !strings.Contains(got[1].Message, "dismissed until "+until.Local().Format("Jan 2")) {
		t.Errorf("model finding: %+v", got[1])
	}

	x.fa.agents = []any{map[string]any{"handle": "elliot", "access": "full"}}
	x.ta.out.Reset()
	x.ta.errb.Reset()
	_, fs = x.run(t)
	if f := find(fs, "full access", statusOK); f == nil || !strings.Contains(f.Message, "1 full-access agent") {
		t.Errorf("no ok line for a safe full-access agent: %+v", fs)
	}
}

// TestDoctorBelfry (0196): with live runtimes on, doctor says when Belfry
// isn't running; with them off, or --belfry off, it doesn't look.
func TestDoctorBelfry(t *testing.T) {
	x := newDoctorFixture(t)
	flags := map[string][]string{"pipeline": {"true"}}
	doctorEnv.parents = func() ([]runner.ParentStatus, error) {
		return []runner.ParentStatus{{Pid: 10, Name: "studio", Workers: []runner.WorkerStatus{{Pid: 11, State: runner.WorkerActive,
			WorkerInfo: runner.WorkerInfo{Version: versionString(), Concurrency: 3, Timeout: "3h0m0s", Budget: "1h0m0s", Stall: "15m0s", Flags: flags}}}}}, nil
	}
	var asked []string
	running := false
	doctorEnv.belfry = func(_ context.Context, socket string) error {
		asked = append(asked, socket)
		if !running {
			return errors.New("no Belfry local-tier socket answers")
		}
		return nil
	}
	if _, fs := x.run(t); find(fs, "belfry", statusWarn) != nil || find(fs, "belfry", statusOK) != nil || len(asked) != 0 {
		t.Errorf("live runtimes off: no belfry finding wanted: %+v", fs)
	}
	flags["live-runtimes"] = []string{"true"}
	if runtime.GOOS != "darwin" { // no warning unless a socket is named (0210)
		if _, fs := x.run(t); find(fs, "belfry", statusWarn) != nil {
			t.Errorf("a Linux computer without Belfry was warned: %+v", fs)
		}
		flags["belfry-socket"] = []string{"/tmp/none.sock"}
	}
	_, fs := x.run(t)
	if w := find(fs, "belfry", statusWarn); w == nil || !strings.Contains(w.Message, "Belfry not running") || !strings.Contains(w.Message, "runner's children") {
		t.Errorf("Belfry down: %+v", fs)
	}
	running = true
	flags["belfry-socket"] = []string{"/tmp/b.sock"}
	if _, fs = x.run(t); find(fs, "belfry", statusOK) == nil || asked[len(asked)-1] != "/tmp/b.sock" {
		t.Errorf("Belfry up: %+v (asked %q)", fs, asked)
	}
	flags["belfry"] = []string{"off"}
	n := len(asked)
	if _, fs = x.run(t); find(fs, "belfry", statusOK) != nil || len(asked) != n {
		t.Errorf("--belfry off: %+v", fs)
	}
}

// No runner, because the agents' sandbox doesn't work (0214): doctor says how
// to get it working. A runner that runs needs no such check.
func TestDoctorSandbox(t *testing.T) {
	x := newDoctorFixture(t)
	doctorEnv.sandbox = func(context.Context) (string, error) {
		return "sudo apt-get install bubblewrap", errors.New("bwrap does not work here")
	}
	if _, fs := x.run(t); find(fs, "sandbox", statusFail) != nil {
		t.Errorf("a sandbox finding with a runner running: %+v", fs)
	}
	doctorEnv.parents = func() ([]runner.ParentStatus, error) { return nil, nil }
	code, fs := x.run(t)
	f := find(fs, "sandbox", statusFail)
	if code != 1 || f == nil || !strings.Contains(f.Message, "bwrap does not work here") || !strings.HasPrefix(f.Fix, "sudo apt-get install bubblewrap; ") {
		t.Errorf("exit %d, sandbox finding %+v", code, f)
	}
}
