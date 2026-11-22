package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// A person's own key names the session a message comes from (0058); it is
// stored and returned, and ignored from a hosted agent's run token and a
// runner key.
func TestViaSessionFromAPersonsKey(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Lab")
	_, key := e.AgentKey(brennan, "mini")
	k := e.Bearer(key)
	const via = "claude-code:0193aa00-0000-7000-8000-000000000001:5f1c2d3e-aaaa-bbbb-cccc-0123456789ab"

	// In the body.
	var got struct {
		Message store.Message `json:"message"`
	}
	k.Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "from my session", "via_session": via}).
		Expect(t, http.StatusCreated).JSON(t, &got)
	if got.Message.ViaSession != via || got.Message.Via == nil || got.Message.Via.Label != "mini" {
		t.Fatalf("posted %+v", got.Message)
	}
	// In the header, on a reply.
	h := http.Header{api.ViaSessionHeader: {"codex::0123abcd"}}
	var reply struct {
		Message store.Message `json:"message"`
	}
	k.DoHeader("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "a reply", "thread_id": got.Message.ID}, h).
		Expect(t, http.StatusCreated).JSON(t, &reply)
	if reply.Message.ViaSession != "codex::0123abcd" {
		t.Fatalf("reply %+v", reply.Message)
	}
	// Returned when read back.
	var one struct {
		Message store.Message `json:"message"`
	}
	e.As(brennan).Do("GET", "/api/v1/messages/"+got.Message.ID, nil).Expect(t, http.StatusOK).JSON(t, &one)
	if one.Message.ViaSession != via {
		t.Fatalf("read back %+v", one.Message)
	}
	var th msgList
	e.As(brennan).Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages?thread="+got.Message.ID, nil).Expect(t, http.StatusOK).JSON(t, &th)
	if len(th.Messages) != 1 || th.Messages[0].ViaSession != "codex::0123abcd" {
		t.Fatalf("thread %+v", th.Messages)
	}

	// Not a session name: refused from a person's key.
	for _, bad := range []string{"has space", "semi;colon", strings.Repeat("a", 101), "slash/x"} {
		r := k.Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "x", "via_session": bad})
		if r.Status != http.StatusBadRequest || !strings.Contains(string(r.Body), "via_session") {
			t.Errorf("via_session %q: %d %s", bad, r.Status, r.Body)
		}
	}

	// A browser session (no key) names none.
	plain := e.As(brennan).Post(rm.Slug, "typed in the web", map[string]any{"via_session": via})
	if plain.ViaSession != "" {
		t.Errorf("web post kept %q", plain.ViaSession)
	}

	// A hosted agent's run token: ignored, the message is still posted.
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "worker", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "worker"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	b.Post(rm.Slug, "@worker hi")
	c := claim(t, e.Bearer(rs))
	if c == nil {
		t.Fatal("no run")
	}
	var fromAgent struct {
		Message store.Message `json:"message"`
	}
	e.Bearer(c.Run.Token).DoHeader("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "agent here", "via_session": "bad name ok?"}, h).
		Expect(t, http.StatusCreated).JSON(t, &fromAgent)
	if fromAgent.Message.ViaSession != "" {
		t.Errorf("agent's message kept %q", fromAgent.Message.ViaSession)
	}
	// A runner key can't post at all, and names nothing.
	if r := e.Bearer(rs).DoHeader("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "runner"}, h); r.Status == http.StatusCreated {
		t.Errorf("runner key posted: %s", r.Body)
	}
}
