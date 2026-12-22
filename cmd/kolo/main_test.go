package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
	"github.com/Kolonnade/Klimax/secrets"
)

func TestFlagsInterspersed(t *testing.T) {
	cases := []struct {
		args   []string
		thread string
		attach []string
		pos    []string
	}{
		{[]string{"general", "hello", "world"}, "", nil, []string{"general", "hello", "world"}},
		{[]string{"general", "--thread", "T1", "hello"}, "T1", nil, []string{"general", "hello"}},
		{[]string{"--thread=T2", "general", "-"}, "T2", nil, []string{"general", "-"}},
		{[]string{"general", "--attach", "a.png", "hi", "--attach", "b.pdf"}, "", []string{"a.png", "b.pdf"}, []string{"general", "hi"}},
		{[]string{"general", "--", "--thread", "is", "text"}, "", nil, []string{"general", "--thread", "is", "text"}},
		{[]string{"general", "-x-is-not-a-flag"}, "", nil, nil},
	}
	for _, c := range cases {
		f := newFlags("post")
		thread := f.String("thread", "", "")
		var attach list
		f.Var(&attach, "attach", "")
		pos, err := f.parse(c.args)
		if c.pos == nil {
			if err == nil {
				t.Errorf("%q: want an error", c.args)
			} else if _, ok := err.(usageError); !ok {
				t.Errorf("%q: want a usage error, got %T", c.args, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.args, err)
			continue
		}
		if *thread != c.thread || !reflect.DeepEqual([]string(attach), c.attach) || !reflect.DeepEqual(pos, c.pos) {
			t.Errorf("%q: thread %q attach %q pos %q", c.args, *thread, attach, pos)
		}
	}
}

func TestSplitGlobal(t *testing.T) {
	p, rest, err := splitGlobal([]string{"--profile", "work", "rooms", "--json"})
	if err != nil || p != "work" || !reflect.DeepEqual(rest, []string{"rooms", "--json"}) {
		t.Errorf("%q %q %v", p, rest, err)
	}
	p, rest, _ = splitGlobal([]string{"--profile=x", "whoami"})
	if p != "x" || rest[0] != "whoami" {
		t.Errorf("%q %q", p, rest)
	}
	if _, _, err := splitGlobal([]string{"--profile"}); err == nil {
		t.Error("missing value accepted")
	}
}

func TestParseTimeout(t *testing.T) {
	for in, want := range map[string]time.Duration{"0": 0, "": 0, "30": 30 * time.Second, "1.5": 1500 * time.Millisecond, "90s": 90 * time.Second, "5m": 5 * time.Minute} {
		if got, err := parseTimeout(in); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"-1", "soon", "-5s"} {
		if _, err := parseTimeout(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

type testApp struct {
	*app
	out, errb *bytes.Buffer
	dir       string
}

func newTestApp(t *testing.T) *testApp {
	t.Helper()
	for _, k := range []string{"AGORA_URL", "AGORA_KEY", "KOLO_PROFILE"} {
		t.Setenv(k, "")
	}
	dir := t.TempDir()
	out, errb := &bytes.Buffer{}, &bytes.Buffer{}
	return &testApp{
		app: &app{stdin: strings.NewReader(""), stdout: out, stderr: errb, ctx: context.Background(),
			store: &config.Store{Dir: dir, Keys: &secrets.File{Path: filepath.Join(dir, "credentials.json")}}},
		out: out, errb: errb, dir: dir,
	}
}

func (ta *testApp) do(args ...string) int {
	ta.out.Reset()
	ta.errb.Reset()
	ta.app.profile = ""
	return ta.run(args)
}

func configured(t *testing.T, srv *kolotest.Server) *testApp {
	t.Helper()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	return ta
}

func TestConfigSetShowNeverPrintsKey(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := configured(t, srv)
	if !strings.Contains(ta.out.String(), "@brennan/fizz") {
		t.Errorf("config set did not verify the key: %s", ta.out)
	}
	if code := ta.do("config", "show"); code != 0 {
		t.Fatalf("show: %d %s", code, ta.errb)
	}
	if !strings.Contains(ta.out.String(), srv.URL) || !strings.Contains(ta.out.String(), "stored (file)") {
		t.Errorf("show: %s", ta.out)
	}
	if code := ta.do("config", "set", "--profile", "fizz", "--url", srv.URL, "--key", kolotest.Key, "--run", "echo hi", "--ack-on-success", "--no-verify"); code != 0 {
		t.Fatalf("set fizz: %d %s", code, ta.errb)
	}
	ta.do("config", "show")
	all := ta.out.String() + ta.errb.String()
	if strings.Contains(all, kolotest.Key) || strings.Contains(all, "TestKey") {
		t.Errorf("the key was printed: %s", all)
	}
	if !strings.Contains(all, `run "echo hi"`) || !strings.Contains(all, "ack_on_success=true") {
		t.Errorf("daemon settings missing: %s", all)
	}
	if code := ta.do("config", "set", "--key", "nope"); code == 0 {
		t.Error("a malformed key was accepted")
	}
	if code := ta.do("config", "delete", "--profile", "fizz"); code != 0 {
		t.Errorf("delete: %d %s", code, ta.errb)
	}
	if code := ta.do("--profile", "fizz", "whoami"); code != 1 || !strings.Contains(ta.errb.String(), "not configured") {
		t.Errorf("deleted profile still works: %d %s", code, ta.errb)
	}
}

func TestEnvOverride(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := newTestApp(t)
	t.Setenv("AGORA_URL", srv.URL)
	t.Setenv("AGORA_KEY", kolotest.Key)
	if code := ta.do("whoami"); code != 0 || !strings.Contains(ta.out.String(), "@brennan/fizz") {
		t.Fatalf("whoami with env: %d %s %s", code, ta.out, ta.errb)
	}
}

func TestUsageErrors(t *testing.T) {
	ta := newTestApp(t)
	for _, args := range [][]string{{}, {"nope"}, {"read"}, {"post", "general"}, {"ack", "x"}, {"wait", "--timeout", "soon"}, {"task"}, {"upload", "general"}} {
		if code := ta.do(args...); code != exitUsage {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if code := ta.do("help", "post"); code != 0 || !strings.Contains(ta.out.String(), "--attach") {
		t.Errorf("help post: %d %s", code, ta.out)
	}
	if code := ta.do("post", "--help"); code != 0 || !strings.Contains(ta.out.String(), "--attach") {
		t.Errorf("post --help: %d %s", code, ta.out)
	}
}

func TestPostFromStdinWithAttachment(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := configured(t, srv)
	f := filepath.Join(ta.dir, "out.diff")
	if err := os.WriteFile(f, []byte("--- a\n+++ b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ta.stdin = strings.NewReader("line one\nline two\n")
	if code := ta.do("post", "general", "--thread", "T9", "--attach", f, "-"); code != 0 {
		t.Fatalf("post: %d %s", code, ta.errb)
	}
	reqs := srv.Recorded()
	last := reqs[len(reqs)-1]
	var body map[string]any
	_ = json.Unmarshal(last.Body, &body)
	if last.Path != "/api/v1/rooms/general/messages" || body["body"] != "line one\nline two" || body["thread_id"] != "T9" {
		t.Errorf("post request %s %v", last.Path, body)
	}
	if att, _ := body["attachments"].([]any); len(att) != 1 {
		t.Errorf("attachments %v", body["attachments"])
	}
	var put *kolotest.Request
	for i := range reqs {
		if reqs[i].Method == "PUT" {
			put = &reqs[i]
		}
	}
	if put == nil || !strings.HasPrefix(put.ContentType, "text/x-diff") {
		t.Errorf("upload type: %+v", put)
	}
}

func TestWaitPendingNewAndTimeout(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := configured(t, srv)

	// Nothing arrives: exit 3.
	start := time.Now()
	if code := ta.do("wait", "--timeout", "0.3"); code != exitTimeout {
		t.Fatalf("timeout: exit %d %s", code, ta.errb)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("timeout took too long")
	}

	// An item already waiting is printed at once.
	srv.AddItem(kolotest.Item(4, "mention", "general", "waiting"))
	if code := ta.do("wait", "--timeout", "5"); code != 0 {
		t.Fatalf("pending: %d %s", code, ta.errb)
	}
	var it map[string]any
	if err := json.Unmarshal(ta.out.Bytes(), &it); err != nil || it["id"] != float64(4) {
		t.Fatalf("pending output %q %v", ta.out, err)
	}
	if strings.Count(strings.TrimSpace(ta.out.String()), "\n") != 0 {
		t.Error("wait should print one line of JSON")
	}

	// --new ignores it and waits for the next delivery.
	streams := srv.StreamCount()
	go func() {
		for srv.StreamCount() == streams {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		srv.Deliver(kolotest.Item(8, "assignment", "ops", "do the thing"))
	}()
	if code := ta.do("wait", "--new", "--timeout", "5", "--json"); code != 0 {
		t.Fatalf("new: %d %s", code, ta.errb)
	}
	it = nil
	if err := json.Unmarshal(ta.out.Bytes(), &it); err != nil || it["id"] != float64(8) || it["reason"] != "assignment" {
		t.Fatalf("new output %q %v", ta.out, err)
	}
}

func TestWaitReconnects(t *testing.T) {
	srv := kolotest.New()
	srv.DropFirst = true
	defer srv.Close()
	ta := configured(t, srv)
	go func() {
		for srv.StreamCount() < 2 {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		srv.Deliver(kolotest.Item(11, "reply", "general", "after the drop"))
	}()
	if code := ta.do("wait", "--timeout", "10"); code != 0 {
		t.Fatalf("wait: %d %s", code, ta.errb)
	}
	if !strings.Contains(ta.out.String(), `"id":11`) {
		t.Errorf("output %s", ta.out)
	}
	if srv.Streams[1] != "100" {
		t.Errorf("reconnect did not resume from the cursor: %v", srv.Streams)
	}
}

func TestInboxAndAck(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := configured(t, srv)
	srv.AddItem(kolotest.Item(21, "mention", "general", "first line\nsecond"))
	if code := ta.do("inbox"); code != 0 || !strings.Contains(ta.out.String(), "@alex via helper") || !strings.Contains(ta.out.String(), "first line") {
		t.Fatalf("inbox: %d %s %s", code, ta.out, ta.errb)
	}
	if code := ta.do("ack", "21"); code != 0 {
		t.Fatalf("ack: %d %s", code, ta.errb)
	}
	if code := ta.do("ack", "21"); code != 1 {
		t.Errorf("acking twice: %d", code)
	}
	if got := srv.AckedIDs(); len(got) != 1 || got[0] != 21 {
		t.Errorf("acked %v", got)
	}
}

func TestPlainHTTPWarning(t *testing.T) {
	for raw, warn := range map[string]bool{
		"https://agora.sstools.co": false,
		"http://localhost:8090":    false,
		"http://127.0.0.1:8090":    false,
		"http://[::1]:8090":        false,
		"http://agora.sstools.co":  true,
		"http://192.168.1.5:8090":  true,
	} {
		if got := plainHTTPWarning(raw) != ""; got != warn {
			t.Errorf("%s: warning %v", raw, got)
		}
	}
}

func TestRunnerRefusesSecretEnv(t *testing.T) {
	ta := newTestApp(t)
	if code := ta.do("runner", "--env", "GITHUB_TOKEN"); code != exitUsage || !strings.Contains(ta.errb.String(), "--pass-env GITHUB_TOKEN") {
		t.Errorf("exit %d: %s", code, ta.errb.String())
	}
	if code := ta.do("runner", "--print-systemd", "--pass-env", "GITHUB_TOKEN", "--unsandboxed-shell"); code != exitOK || !strings.Contains(ta.out.String(), "runner --pass-env GITHUB_TOKEN --unsandboxed-shell") {
		t.Errorf("exit %d: %s %s", code, ta.out.String(), ta.errb.String())
	}
}

func TestConfigWorkspace(t *testing.T) {
	ta := newTestApp(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	home, _ = filepath.EvalSymlinks(home)
	os.MkdirAll(filepath.Join(home, "Developer", "app"), 0o700)
	if code := ta.do("config", "set", "--workspace", "~/Developer", "--workspace-for", "elliot=~/Developer/app", "--workspace-deny", "~/Developer/AWS/**", "--codex-network"); code != exitOK {
		t.Fatalf("exit %d: %s", code, ta.errb.String())
	}
	file, _ := ta.store.Load()
	rs := file.Profiles["default"].Runner
	if rs == nil || rs.Workspace != filepath.Join(home, "Developer") || rs.WorkspaceFor["elliot"] != filepath.Join(home, "Developer", "app") ||
		!reflect.DeepEqual(rs.WorkspaceDeny, []string{"~/Developer/AWS/**"}) || !rs.CodexNetwork {
		t.Fatalf("runner settings %+v", rs)
	}
	ta.do("config", "show")
	if !strings.Contains(ta.out.String(), "runner: workspace "+filepath.Join(home, "Developer")) {
		t.Errorf("show:\n%s", ta.out.String())
	}
	for _, bad := range []string{"~", "/", "~/missing"} {
		if code := ta.do("config", "set", "--workspace", bad); code != exitUsage {
			t.Errorf("--workspace %s: exit %d", bad, code)
		}
	}
	if code := ta.do("config", "set", "--no-workspace"); code != exitOK {
		t.Fatal(ta.errb.String())
	}
	file, _ = ta.store.Load()
	if file.Profiles["default"].Runner != nil {
		t.Error("--no-workspace kept the settings")
	}
}

func TestConfigSetTasksFolder(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ta := configured(t, srv)
	dir := filepath.Join(t.TempDir(), "tasks")
	// A daemon may mirror tasks with no command.
	if code := ta.do("config", "set", "--tasks", dir, "--tasks-team", "core"); code != 0 {
		t.Fatalf("set --tasks: %d %s", code, ta.errb)
	}
	ta.do("config", "show")
	if !strings.Contains(ta.out.String(), "tasks copied to "+dir+" (team core)") || strings.Contains(ta.out.String(), "run \"") {
		t.Errorf("show: %s", ta.out)
	}
	if code := ta.do("config", "set", "--tasks", filepath.Join(t.TempDir(), "no", "such", "tasks")); code == 0 {
		t.Error("a tasks folder with no parent was accepted")
	}
	// Turning the copy off leaves nothing for the daemon to do.
	if code := ta.do("config", "set", "--tasks", ""); code == 0 || !strings.Contains(ta.errb.String(), "--run, --tasks or --issues") {
		t.Errorf("emptied daemon accepted: %d %s", code, ta.errb)
	}
}
