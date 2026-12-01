package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/sessionaction"
	"github.com/Kolonnade/Agora/internal/store"
)

// TestSessionChips shows a live session in the header and member list of
// a room linked to its repository, calls its actions from the menu, and
// lets its owner approve a confirm action (0035).
func TestSessionChips(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "code")
	e.addMember(slug, e.alex, e.mina)
	other := e.createRoom(e.alex, "elsewhere")
	e.linkRepo(slug, "github.com/brennanMKE/Agora")
	// No session yet: no strip.
	if body := expect(t, e.get("/r/"+slug, e.mina), 200); strings.Contains(body, "session-strip") {
		t.Fatal("strip without sessions")
	}
	key, err := e.st.CreateKey(ctx, store.NewKey{MemberID: e.alex.ID, Label: "mini", Hash: []byte("h-mini-0123456789abcdef0123456789"), Hint: "agora_x", Scopes: []string{"rooms:read", "messages:write"}})
	if err != nil {
		t.Fatal(err)
	}
	acts := []sessionaction.Public{
		{Name: "run-tests", Description: "Run <the> tests", Kind: "command", Callers: sessionaction.Callers{Mode: sessionaction.Handles, Handles: []string{"mina"}},
			Params: []sessionaction.Param{{Name: "pkg", Type: "string", Pattern: `\./[a-z/]*`}}},
		{Name: "deploy", Description: "Deploy", Kind: "command", Confirm: true, Callers: sessionaction.Callers{Mode: sessionaction.Handles, Handles: []string{"mina"}}, Params: []sessionaction.Param{}},
	}
	sess, err := e.st.SessionHeartbeat(ctx, store.SessionBeat{MemberID: e.alex.ID, KeyID: key.ID, Instance: "0123456789abcdef", Harness: "claude-code",
		HarnessVersion: "2.1.0", Remote: "github.com/brennanMKE/Agora", StartedAt: time.Now(), Busy: true, Actions: acts})
	if err != nil {
		t.Fatal(err)
	}

	body := expect(t, e.get("/r/"+slug, e.mina), 200, "Claude Code session available", "@alex/mini", "Run run-tests", "Run &lt;the&gt; tests",
		"needs approval", "[pkg=…]")
	if bad := regexp.MustCompile(`(?i)<script>|\son[a-z]+=|\sstyle=`).FindString(body); bad != "" {
		t.Errorf("inline code: %q", bad)
	}
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "Claude Code session available", "@alex/mini", "2 actions")
	if body := expect(t, e.get("/r/"+other, e.alex), 200); strings.Contains(body, "session available") {
		t.Fatal("session shown in a room on another repository")
	}

	// 0132: a session with no actions is presence only: listed with the
	// members, never in the room's header, and the header never says
	// "idle · seen …".
	key2, err := e.st.CreateKey(ctx, store.NewKey{MemberID: e.alex.ID, Label: "air", Hash: []byte("h-air-0123456789abcdef01234567890"), Hint: "agora_y", Scopes: []string{"rooms:read", "messages:write"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.SessionHeartbeat(ctx, store.SessionBeat{MemberID: e.alex.ID, KeyID: key2.ID, Instance: "fedcba9876543210", Harness: "mcp-client",
		Remote: "github.com/brennanMKE/Agora", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	head := expect(t, e.get("/r/"+slug, e.mina), 200, "@alex/mini")
	if strings.Contains(head, "@alex/air") || strings.Contains(head, "idle ·") || strings.Contains(head, "· seen") {
		t.Error("header shows a session without actions, or its idle state")
	}
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "@alex/air")

	// Mina runs an action from the menu: it lands in a thread.
	w := e.post("/r/"+slug+"/sessions/"+sess.ID+"/run", e.mina, url.Values{"action": {"run-tests"}, "args": {"pkg=./internal"}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "/r/"+slug+"/t/") {
		t.Fatalf("run: %d %s %s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	// Bad arguments are refused with the reason.
	expect(t, e.post("/r/"+slug+"/sessions/"+sess.ID+"/run", e.mina, url.Values{"action": {"run-tests"}, "args": {"pkg=/etc"}}), 400, "does not match")
	// A confirm action waits for Alex, who sees Approve and Deny; Mina doesn't.
	if w := e.post("/r/"+slug+"/sessions/"+sess.ID+"/run", e.mina, url.Values{"action": {"deploy"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	if body := expect(t, e.get("/r/"+slug, e.mina), 200); strings.Contains(body, ">Approve<") {
		t.Fatal("Mina may approve Alex's session's request")
	}
	body = expect(t, e.get("/r/"+slug, e.alex), 200, "awaits your approval", ">Approve<", ">Deny<")
	m := regexp.MustCompile(`action="(/r/[^"]+/session-requests/[^"]+/approve)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no approve form")
	}
	if w := e.post(m[1], e.mina, nil); w.Code < 400 {
		t.Fatalf("Mina approved: %d", w.Code)
	}
	if w := e.post(m[1], e.alex, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("approve: %d %s", w.Code, w.Body.String())
	}
	qs, err := e.st.SessionRequests(ctx, sess.ID, "pending")
	if err != nil || len(qs) != 2 {
		t.Fatalf("pending after approval: %+v %v", qs, err)
	}
	if body := expect(t, e.get("/r/"+slug, e.alex), 200); strings.Contains(body, "awaits your approval") {
		t.Fatal("approved request still offered for approval")
	}

	// The owner sees it on their profile.
	expect(t, e.get("/settings/profile", e.alex), 200, "Your sessions", "@alex/mini", "github.com/brennanMKE/Agora")

	// Offline: gone from the header, dimmed in the member list.
	if _, err := e.st.Pool.Exec(ctx, `UPDATE live_sessions SET last_seen = now() - interval '5 minutes'`); err != nil {
		t.Fatal(err)
	}
	if body := expect(t, e.get("/r/"+slug, e.mina), 200); strings.Contains(body, "session available") {
		t.Fatal("offline session in the header")
	}
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "offline", "session-row is-offline")
}
