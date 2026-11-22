package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// A message posted from a person's interactive session shows "via Claude
// Code · <short id>" by the author, linking to the session while it is
// live in the room (0058).
func TestViaSessionLabel(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "code")
	e.addMember(slug, e.alex, e.mina)
	if w := e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"repo"}, "remote": {"github.com/brennanMKE/Agora"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("link repo: %d", w.Code)
	}
	key, err := e.st.CreateKey(ctx, store.NewKey{MemberID: e.alex.ID, Label: "mini", Hash: []byte("h-mini-via-0123456789abcdef012345"), Hint: "agora_x", Scopes: []string{"rooms:read", "messages:write"}})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := e.st.SessionHeartbeat(ctx, store.SessionBeat{MemberID: e.alex.ID, KeyID: key.ID, Instance: "0123456789abcdef", Harness: "claude-code",
		HarnessVersion: "2.1.0", Remote: "github.com/brennanMKE/Agora", StartedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	rm, err := e.st.RoomFor(ctx, slug, e.alex.ID)
	if err != nil {
		t.Fatal(err)
	}
	post := func(body, via string) {
		t.Helper()
		if _, err := e.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: e.alex.ID, KeyID: key.ID, KeyLabel: key.Label, Body: body, ViaSession: via}, store.DefaultLimits); err != nil {
			t.Fatal(err)
		}
	}
	post("from the live session", "claude-code:"+sess.ID+":5f1c2d3e-aaaa-4bbb-8ccc-0123456789ab")
	post("from a session that has gone", "codex::0123abcd4567")
	post("no session named", "")

	body := expect(t, e.get("/r/"+slug, e.mina), 200,
		`id="session-`+sess.ID+`"`,
		`<a class="via via-session" href="#session-`+sess.ID+`" title="Claude Code session 5f1c2d3e-aaaa-4bbb-8ccc-0123456789ab">via Claude Code · 5f1c2d3e</a>`,
		`<span class="via via-session" title="Codex session 0123abcd4567">via Codex · 0123abcd</span>`)
	if n := strings.Count(body, "via-session"); n != 2 {
		t.Errorf("%d session labels, want 2", n)
	}
}

// kolo mcp setup's sign-in: the same device flow, minting a person's key
// for their sessions (rooms, messages, tasks; never agents:run) and no
// starter agents (0058).
func TestConnectForSessions(t *testing.T) {
	e := newEnv(t)
	w, out := e.connectJSONReq("/api/v1/connect", map[string]any{"name": "mini", "hostname": "Mini.local", "runtimes": []string{"claude"}, "purpose": "mcp"})
	if w.Code != http.StatusCreated {
		t.Fatalf("connect: %d %s", w.Code, w.Body.String())
	}
	device, _ := out["device_code"].(string)
	code, _ := out["user_code"].(string)
	if w, _ := e.connectJSONReq("/api/v1/connect", map[string]any{"name": "x", "purpose": "root"}); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown purpose: %d", w.Code)
	}

	body := expect(t, e.get("/connect?code="+code, e.alex), 200, "Sign in your coding sessions?", "Mini.local", "kolo mcp setup", "Sign in my sessions")
	if strings.Contains(body, "starter agent") {
		t.Error("offers starter agents for a session key")
	}
	form := url.Values{"code": {code}, "action": {"approve"}, "agent": {"claude"}, "name_claude": {"Claude"}}
	if w := e.post("/connect", e.alex, form); w.Code != http.StatusSeeOther {
		t.Fatalf("approve: %d %s", w.Code, clip(w.Body.String()))
	}
	expect(t, e.get("/connect?code="+code, e.alex), 200, "Signed in", "registers Agora with your coding agent")

	st, res := e.poll(device)
	if st != http.StatusOK || res["status"] != "approved" || res["purpose"] != "mcp" || res["label"] != "mini" {
		t.Fatalf("poll: %d %v", st, res)
	}
	if ag, _ := res["agents"].([]any); len(ag) != 0 {
		t.Fatalf("made agents %v", ag)
	}
	key, _ := res["key"].(string)
	r := httptest.NewRequest(http.MethodGet, testBase+"/api/v1/me", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	mw := httptest.NewRecorder()
	e.h.ServeHTTP(mw, r)
	me := mw.Body.String()
	if mw.Code != 200 || !strings.Contains(me, `"rooms:read"`) || !strings.Contains(me, `"messages:write"`) || !strings.Contains(me, `"tasks:write"`) ||
		strings.Contains(me, `"agents:run"`) || !strings.Contains(me, "@"+e.alex.Handle+"/mini") {
		t.Fatalf("me with the key: %d %s", mw.Code, me)
	}
	if w := e.get("/api/v1/agents/claude", e.alex); w.Code != http.StatusNotFound {
		t.Errorf("starter agent made: %d", w.Code)
	}
}
