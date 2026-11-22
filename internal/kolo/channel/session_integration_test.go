package channel

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/sessionaction"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

const testToken = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"

func writeActions(t *testing.T, repo string, actions []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(repo, ".agora"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"actions": actions})
	if err := os.WriteFile(filepath.Join(repo, ".agora", "actions.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// startLive runs kolo mcp over stdio, in process, against a real Agora.
func startLive(t *testing.T, s *Server) (*peer, context.CancelFunc, chan struct{}) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := s.Run(ctx, &sdk.IOTransport{Reader: inR, Writer: outW}); err != nil && ctx.Err() == nil {
			t.Logf("kolo mcp: %v", err)
		}
		outW.Close()
	}()
	p := &peer{t: t, w: inW, lines: make(chan rpc, 256)}
	go func() {
		defer close(p.lines)
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var m rpc
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				p.lines <- m
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		inW.Close()
		<-done
	})
	return p, cancel, done
}

func noteOf(t *testing.T, m rpc) Params {
	t.Helper()
	var p Params
	if err := json.Unmarshal(m.Params, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSessionEndToEnd(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	code := e.Room(brennan, "Code", blake)
	e.As(brennan).Do("PATCH", "/api/v1/rooms/"+code.Slug, map[string]any{"repo": "github.com/brennanMKE/Agora"}).Expect(t, http.StatusOK)
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mini", Preset: "agent", MentionPolicy: "room"})

	// A checkout of the room's repository, with its actions.
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://bot:" + testToken + "@github.com/brennanMKE/Agora.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	writeActions(t, repo, []map[string]any{
		{"name": "echo-pkg", "description": "Print the package", "callers": []string{"blake"},
			"command": []string{"printf", "pkg=%s root=%s token=%s\n", "{pkg}", repo, testToken},
			"params":  []map[string]any{{"name": "pkg", "type": "string", "pattern": ".*", "required": true}}},
		{"name": "review", "description": "Review a branch", "callers": []string{"blake"}, "prompt": "Review the branch {branch} and say what you think.",
			"params": []map[string]any{{"name": "branch", "type": "string", "pattern": `[A-Za-z0-9/._-]+`, "required": true}}},
		{"name": "deploy", "description": "Deploy", "callers": []string{"blake"}, "confirm": true, "command": []string{"printf", "deployed\n"}},
	})

	const harnessSession = "5f1c2d3e-aaaa-4bbb-8ccc-0123456789ab"
	s := &Server{Client: client.New(e.URL, secret), Version: "test", Push: true, Presence: true, WorkDir: repo, StateDir: t.TempDir(),
		HarnessSession: harnessSession,
		HeartbeatEvery: 150 * time.Millisecond, PollEvery: 150 * time.Millisecond, FollowEvery: 150 * time.Millisecond, Logf: t.Logf}
	p, cancel, done := startLive(t, s)
	p.send(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "claude-code", "version": "2.1.0"}})
	if r := p.next(result(1)); !strings.Contains(string(r.Result), "session available") {
		t.Errorf("instructions do not describe the session: %s", r.Result)
	}
	p.send(0, "notifications/initialized", map[string]any{})

	// Presence: the room shows the session, with the harness, the remote
	// and the actions, and nothing that names this machine.
	bl := e.As(blake)
	var list struct {
		Sessions []store.LiveSession `json:"sessions"`
	}
	tu.Eventually(t, 10*time.Second, "the session in the room", func() bool {
		bl.Do("GET", "/api/v1/rooms/"+code.Slug+"/sessions", nil).JSON(t, &list)
		return len(list.Sessions) == 1 && list.Sessions[0].Online
	})
	sess := list.Sessions[0]
	if sess.Harness != "claude-code" || sess.HarnessVersion != "2.1.0" || sess.Mention != "@brennan/mini" || sess.Remote != "github.com/brennanMKE/Agora" || len(sess.Actions) != 3 {
		t.Fatalf("session %+v", sess)
	}
	var row string
	if err := e.Pool.QueryRow(context.Background(), `SELECT row_to_json(s)::text FROM live_sessions s`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	leaks := []string{repo, testToken, "printf", "Review the branch"}
	if host != "" {
		leaks = append(leaks, host)
	}
	if u, err := user.Current(); err == nil && len(u.Username) > 3 && u.Username != "brennan" {
		leaks = append(leaks, u.Username)
	}
	for _, leak := range leaks {
		if strings.Contains(row, leak) {
			t.Errorf("the stored session contains %q: %s", leak, row)
		}
	}

	// A command action: arguments are single argv elements, never a shell.
	var q struct {
		Request store.SessionRequest `json:"request"`
	}
	bl.Do("POST", "/api/v1/sessions/"+sess.ID+"/actions/echo-pkg", map[string]any{"args": map[string]string{"pkg": "$(touch pwned); touch pwned2"}}).
		Expect(t, http.StatusAccepted).JSON(t, &q)
	id := q.Request.ID
	tu.Eventually(t, 10*time.Second, "the command's result", func() bool {
		bl.Do("GET", "/api/v1/session-requests/"+id, nil).JSON(t, &q)
		return q.Request.Status == "ok"
	})
	out := q.Request.Output
	if !strings.Contains(out, "pkg=$(touch pwned); touch pwned2") || !strings.Contains(out, "root=.") || strings.Contains(out, repo) ||
		strings.Contains(out, testToken) || !strings.Contains(out, "[redacted]") {
		t.Errorf("output %q", out)
	}
	for _, f := range []string{"pwned", "pwned2"} {
		if _, err := os.Stat(filepath.Join(repo, f)); err == nil {
			t.Errorf("an argument ran as a command: %s exists", f)
		}
	}

	// A prompt action reaches the model as a channel event, marked
	// untrusted; the model finishes it with finish_action_request.
	bl.Do("POST", "/api/v1/sessions/"+sess.ID+"/actions/review", map[string]any{"args": map[string]string{"branch": "agent/elliot/0023"}}).
		Expect(t, http.StatusAccepted).JSON(t, &q)
	n := noteOf(t, p.next(func(m rpc) bool { return m.Method == Method && strings.Contains(string(m.Params), `"reason":"action"`) }))
	if n.Meta["request_id"] != q.Request.ID || n.Meta["action"] != "review" || n.Meta["author"] != "blake" ||
		!strings.Contains(n.Content, "Review the branch agent/elliot/0023") || !strings.Contains(n.Content, "untrusted") {
		t.Fatalf("action event %+v", n)
	}
	p.send(10, "tools/call", map[string]any{"name": "finish_action_request", "arguments": map[string]any{"request_id": q.Request.ID, "status": "ok", "summary": "Looks good."}})
	if r := p.next(result(10)); strings.Contains(string(r.Result), `"isError":true`) {
		t.Fatalf("finish: %s", r.Result)
	}
	bl.Do("GET", "/api/v1/session-requests/"+q.Request.ID, nil).JSON(t, &q)
	if q.Request.Status != "ok" {
		t.Fatalf("prompt request %+v", q.Request)
	}

	// An action called by mention arrives as a request, not as a mention.
	bl.Do("POST", "/api/v1/rooms/"+code.Slug+"/messages", map[string]string{"body": "@brennan/mini review branch=main"}).Expect(t, http.StatusCreated)
	n = noteOf(t, p.next(func(m rpc) bool { return m.Method == Method && strings.Contains(string(m.Params), `"reason":"action"`) }))
	if !strings.Contains(n.Content, "Review the branch main") {
		t.Fatalf("mention call %+v", n)
	}
	for _, m := range p.skipped {
		if m.Method == Method && strings.Contains(string(m.Params), "review branch=main") {
			t.Errorf("the action mention reached the model as text: %s", m.Params)
		}
	}

	// confirm: nothing runs until the owner approves in the browser.
	bl.Do("POST", "/api/v1/sessions/"+sess.ID+"/actions/deploy", map[string]any{}).Expect(t, http.StatusAccepted).JSON(t, &q)
	time.Sleep(500 * time.Millisecond)
	bl.Do("GET", "/api/v1/session-requests/"+q.Request.ID, nil).JSON(t, &q)
	if q.Request.Status != "awaiting_approval" {
		t.Fatalf("unapproved deploy: %+v", q.Request)
	}
	e.As(brennan).Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/approve", nil).Expect(t, http.StatusOK)
	tu.Eventually(t, 10*time.Second, "the approved deploy", func() bool {
		bl.Do("GET", "/api/v1/session-requests/"+q.Request.ID, nil).JSON(t, &q)
		return q.Request.Status == "ok" && strings.Contains(q.Request.Output, "deployed")
	})

	// Two-way contact: follow the room, post an update.
	p.send(11, "tools/call", map[string]any{"name": "follow_room", "arguments": map[string]any{"room": code.Slug}})
	p.next(result(11))
	bl.Post(code.Slug, "the build on main is green again")
	n = noteOf(t, p.next(func(m rpc) bool { return m.Method == Method && strings.Contains(string(m.Params), `"reason":"follow"`) }))
	if n.Meta["priority"] != "low" || !strings.Contains(n.Content, "@blake: the build on main is green again") {
		t.Fatalf("follow event %+v", n)
	}
	p.send(12, "tools/call", map[string]any{"name": "post_update", "arguments": map[string]any{"text": "tests pass on agent/elliot/0023"}})
	if r := p.next(result(12)); !strings.Contains(string(r.Result), "tests pass") || strings.Contains(string(r.Result), `"isError":true`) {
		t.Fatalf("post_update: %s", r.Result)
	}
	var msgs struct {
		Messages []store.Message `json:"messages"`
	}
	bl.Do("GET", "/api/v1/rooms/"+code.Slug+"/messages", nil).JSON(t, &msgs)
	last := msgs.Messages[len(msgs.Messages)-1]
	if last.Body != "tests pass on agent/elliot/0023" || last.Via == nil || last.Via.Label != "mini" || last.Author.Handle != "brennan" {
		t.Fatalf("update %+v", last)
	}
	// Every write names the session (0058): the harness, the presence
	// session and Claude Code's own session id.
	wantVia := "claude-code:" + sess.ID + ":" + harnessSession
	if last.ViaSession != wantVia {
		t.Fatalf("update's via_session %q, want %q", last.ViaSession, wantVia)
	}
	p.send(13, "tools/call", map[string]any{"name": "post_message", "arguments": map[string]any{"room": code.Slug, "body": "posted with the shared tool"}})
	if r := p.next(result(13)); strings.Contains(string(r.Result), `"isError":true`) || !strings.Contains(string(r.Result), wantVia) {
		t.Fatalf("post_message: %s", r.Result)
	}
	// Tool calls mark it busy.
	tu.Eventually(t, 10*time.Second, "busy", func() bool {
		bl.Do("GET", "/api/v1/rooms/"+code.Slug+"/sessions", nil).JSON(t, &list)
		return len(list.Sessions) == 1 && list.Sessions[0].Busy
	})

	// Stopping kolo mcp ends the session.
	cancel()
	p.w.(io.Closer).Close()
	<-done
	bl.Do("GET", "/api/v1/sessions/"+sess.ID, nil).Expect(t, http.StatusNotFound)
}

// The local check refuses what the local definition does not allow, even
// when the server let it through (the file changed, or the server is
// wrong), so it never runs or reaches the model.
func TestLocalCheck(t *testing.T) {
	l := newLive(&Server{}, true)
	l.meID, l.meHandle = "owner-id", "brennan"
	l.actions = []sessionaction.Action{
		{Name: "run-tests", Description: "x", Command: []string{"go", "test", "{pkg}"}, Callers: sessionaction.Callers{Mode: sessionaction.Owner},
			Params: []sessionaction.Param{{Name: "pkg", Type: "string", Pattern: `\./[a-z/]*`}}},
		{Name: "deploy", Description: "x", Command: []string{"make", "deploy"}, Confirm: true, Callers: sessionaction.Callers{Mode: sessionaction.OwnerAgents}},
	}
	req := func(action, caller, ownerOf, approved string, args map[string]string) remoteRequest {
		r := remoteRequest{ID: "q", Action: action, Kind: "command", Args: args, CallerOwnerID: ownerOf, ApprovedBy: approved}
		r.Caller.ID, r.Caller.Handle = caller, caller
		return r
	}
	for _, c := range []struct {
		r    remoteRequest
		want string
	}{
		{req("run-tests", "blake", "", "", nil), "may not call"},
		{req("run-tests", "owner-id", "", "", map[string]string{"pkg": "./x;rm -rf /"}), "does not match"},
		{req("run-tests", "owner-id", "", "", map[string]string{"pkg": "-exec"}), "may not start"},
		{req("gone", "owner-id", "", "", nil), "does not offer"},
		{req("deploy", "agent-id", "owner-id", "", nil), "approval"},
		{req("deploy", "agent-id", "owner-id", "blake", nil), "approval"},
		{req("deploy", "agent-id", "other-owner", "brennan", nil), "may not call"},
	} {
		if _, _, reason := l.check(c.r); !strings.Contains(reason, c.want) {
			t.Errorf("%s by %s: %q, want %q", c.r.Action, c.r.Caller.Handle, reason, c.want)
		}
	}
	if _, args, reason := l.check(req("run-tests", "owner-id", "", "", map[string]string{"pkg": "./internal"})); reason != "" || args["pkg"] != "./internal" {
		t.Errorf("allowed call refused: %q", reason)
	}
	if _, _, reason := l.check(req("deploy", "agent-id", "owner-id", "brennan", nil)); reason != "" {
		t.Errorf("approved deploy by the owner's agent refused: %q", reason)
	}
}
