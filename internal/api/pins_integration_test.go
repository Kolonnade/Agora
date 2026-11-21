package api_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type pinOut struct {
	Pin  store.Pin   `json:"pin"`
	Pins []store.Pin `json:"pins"`
}

func latest(t *testing.T, c *tu.Client, room string) store.Message {
	t.Helper()
	var out struct {
		Messages []store.Message `json:"messages"`
	}
	c.Do("GET", "/api/v1/rooms/"+room+"/messages?limit=1", nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Messages) == 0 {
		t.Fatal("no messages")
	}
	return out.Messages[0]
}

func TestPins(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake, carol := e.Member("brennan"), e.Member("blake"), e.Member("carol")
	rm := e.Room(brennan, "Studio", blake)
	b, bl := e.As(brennan), e.As(blake)
	base := "/api/v1/rooms/" + rm.Slug + "/pins"

	// Blake pins Brennan's message. The room is told, and the notice wakes
	// nobody, though it quotes a mention.
	msg := b.Post(rm.Slug, "Decision: billing uses Postgres 16. @blake please note")
	var inbox struct {
		Items []map[string]any `json:"items"`
	}
	bl.Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inbox)
	before := len(inbox.Items)
	var out pinOut
	bl.Do("POST", base, map[string]any{"message_id": msg.ID}).Expect(t, http.StatusCreated).JSON(t, &out)
	if out.Pin.Kind != "message" || out.Pin.MessageID == nil || *out.Pin.MessageID != msg.ID || out.Pin.Author.Handle != "brennan" ||
		out.Pin.PinnedBy.Handle != "blake" || !strings.Contains(out.Pin.Body, "Postgres 16") || out.Pin.MessageAt == nil {
		t.Fatalf("pin %+v", out.Pin)
	}
	msgPin := out.Pin
	n := latest(t, b, rm.Slug)
	if n.Author.Handle != "blake" || !strings.HasPrefix(n.Body, "**Pinned a message** from Brennan: Decision: billing uses Postgres 16.") {
		t.Fatalf("notice %+v", n)
	}
	b.Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inbox)
	bl.Do("GET", "/api/v1/inbox", nil).Expect(t, http.StatusOK).JSON(t, &inbox)
	if len(inbox.Items) != before {
		t.Fatalf("the notice delivered a mention: %d → %d", before, len(inbox.Items))
	}
	// Pinning it again conflicts; a message of another room is not found.
	bl.Do("POST", base, map[string]any{"message_id": msg.ID}).Expect(t, http.StatusConflict)
	other := e.Room(brennan, "Other")
	om := b.Post(other.Slug, "elsewhere")
	b.Do("POST", base, map[string]any{"message_id": om.ID}).Expect(t, http.StatusBadRequest)

	// Notes: text required, at most MaxNote characters, not both.
	b.Do("POST", base, map[string]any{"body": "  "}).Expect(t, http.StatusBadRequest)
	b.Do("POST", base, map[string]any{"body": strings.Repeat("x", store.MaxNote+1)}).Expect(t, http.StatusBadRequest)
	b.Do("POST", base, map[string]any{"body": "x", "message_id": msg.ID}).Expect(t, http.StatusBadRequest)
	b.Do("POST", base, map[string]any{"body": "Deploys happen on Tuesdays only."}).Expect(t, http.StatusCreated).JSON(t, &out)
	note := out.Pin
	if note.Kind != "note" || note.MessageID != nil || note.Author.Handle != "brennan" {
		t.Fatalf("note %+v", note)
	}
	if n := latest(t, b, rm.Slug); n.Body != "**Pinned a note:** Deploys happen on Tuesdays only." {
		t.Fatalf("note notice %q", n.Body)
	}

	// Any member edits a note; a pinned message is edited as a message.
	bl.Do("PATCH", "/api/v1/pins/"+note.ID, map[string]any{"body": "Deploys happen on Tuesdays and Thursdays."}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Pin.Body != "Deploys happen on Tuesdays and Thursdays." {
		t.Fatalf("edited %+v", out.Pin)
	}
	if n := latest(t, b, rm.Slug); n.Author.Handle != "blake" || !strings.HasPrefix(n.Body, "**Edited a pinned note:**") {
		t.Fatalf("edit notice %q", n.Body)
	}
	bl.Do("PATCH", "/api/v1/pins/"+msgPin.ID, map[string]any{"body": "x"}).Expect(t, http.StatusConflict)
	bl.Do("PATCH", "/api/v1/pins/"+note.ID, map[string]any{"body": ""}).Expect(t, http.StatusBadRequest)

	// Listing: oldest first. Strangers see nothing and change nothing.
	b.Do("GET", base, nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Pins) != 2 || out.Pins[0].ID != msgPin.ID || out.Pins[1].ID != note.ID {
		t.Fatalf("pins %+v", out.Pins)
	}
	c := e.As(carol)
	c.Do("GET", base, nil).Expect(t, http.StatusNotFound)
	c.Do("PATCH", "/api/v1/pins/"+note.ID, map[string]any{"body": "mine"}).Expect(t, http.StatusNotFound)
	c.Do("DELETE", "/api/v1/pins/"+note.ID, nil).Expect(t, http.StatusNotFound)

	// A read-only key can list but not pin; an agent key can pin.
	_, ro := e.Key(brennan, api.KeyRequest{Label: "ro", Preset: "read-only"})
	e.Bearer(ro).Do("GET", base, nil).Expect(t, http.StatusOK)
	e.Bearer(ro).Do("POST", base, map[string]any{"body": "x"}).Expect(t, http.StatusForbidden)
	_, ak := e.AgentKey(brennan, "bot")
	e.Bearer(ak).Do("POST", base, map[string]any{"body": "Staging is at staging.example.com"}).Expect(t, http.StatusCreated).JSON(t, &out)
	if n := latest(t, b, rm.Slug); n.Via == nil || n.Via.Label != "bot" {
		t.Fatalf("a key's notice is not via its label: %+v", n)
	}
	e.Bearer(ak).Do("DELETE", "/api/v1/pins/"+out.Pin.ID, nil).Expect(t, http.StatusOK)

	// Unpinning keeps the message; a deleted message's pin disappears.
	bl.Do("DELETE", "/api/v1/pins/"+note.ID, nil).Expect(t, http.StatusOK)
	if n := latest(t, b, rm.Slug); n.Body != "**Unpinned:** Deploys happen on Tuesdays and Thursdays." {
		t.Fatalf("unpin notice %q", n.Body)
	}
	bl.Do("DELETE", "/api/v1/pins/"+note.ID, nil).Expect(t, http.StatusNotFound)
	b.Do("DELETE", "/api/v1/messages/"+msg.ID, nil).Expect(t, http.StatusNoContent)
	b.Do("GET", base, nil).Expect(t, http.StatusOK).JSON(t, &out)
	if len(out.Pins) != 0 {
		t.Fatalf("pins after delete %+v", out.Pins)
	}

	// Every change was an event for open pages.
	var events int
	if err := e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE type LIKE 'pin.%'`).Scan(&events); err != nil || events != 6 {
		t.Fatalf("pin events %d %v", events, err)
	}

	// A room holds at most MaxPins.
	for i := range store.MaxPins {
		b.Do("POST", base, map[string]any{"body": fmt.Sprintf("note %d", i)}).Expect(t, http.StatusCreated)
	}
	r := b.Do("POST", base, map[string]any{"body": "one too many"})
	r.Expect(t, http.StatusConflict)
	if !strings.Contains(string(r.Body), "too_many_pins") {
		t.Fatalf("over the limit: %s", r.Body)
	}
}

type ctxClaim struct {
	Run struct {
		ID        string          `json:"id"`
		Trigger   *store.Message  `json:"trigger"`
		Context   []store.Message `json:"context"`
		Selection struct {
			Method  string         `json:"method"`
			Window  int            `json:"window"`
			Kept    int            `json:"kept"`
			Omitted map[string]int `json:"omitted"`
		} `json:"context_selection"`
		Pins []store.Pin `json:"pins"`
	} `json:"run"`
}

func claimCtx(t *testing.T, runner *tu.Client) *ctxClaim {
	t.Helper()
	r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0})
	r.Expect(t, http.StatusOK)
	var c ctxClaim
	r.JSON(t, &c)
	runner.Do("POST", "/api/v1/runner/runs/"+c.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	return &c
}

func TestRunContextSelection(t *testing.T) {
	var fail error
	var gotThread bool
	var gotBefore int
	sel := func(ctx context.Context, trigger store.Message, before []store.Message, thread bool) ([]bool, error) {
		if fail != nil {
			return nil, fail
		}
		gotThread, gotBefore = thread, len(before)
		keep := make([]bool, len(before))
		for i, m := range before {
			keep[i] = strings.Contains(m.Body, "keep")
		}
		return keep, nil
	}
	e := tu.NewEnv(t, tu.Options{SelectContext: sel, ContextWindow: 100, ContextRecent: 10})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "@elliot"}).Expect(t, http.StatusOK)
	_, runnerSecret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(runnerSecret)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/pins", map[string]any{"body": "Billing uses Postgres."}).Expect(t, http.StatusCreated)

	// 120 messages: the selection reads the latest 100 before the trigger
	// and keeps two of them.
	for i := range 120 {
		body := fmt.Sprintf("chatter %d", i)
		if i == 30 || i == 90 {
			body = fmt.Sprintf("keep this %d", i)
		}
		b.Post(rm.Slug, body)
	}
	trigger := b.Post(rm.Slug, "@elliot what did we decide?")
	c := claimCtx(t, runner)
	s := c.Run.Selection
	if c.Run.Trigger == nil || c.Run.Trigger.ID != trigger.ID || s.Method != "system1" || gotThread {
		t.Fatalf("claim %+v", c.Run)
	}
	// The window is the latest 100 messages, counting the trigger:
	// chatter 21 to 119.
	if gotBefore != 99 || s.Window != 99 || s.Kept != 2 || len(c.Run.Context) != 3 || c.Run.Context[2].ID != trigger.ID || c.Run.Context[0].Body != "keep this 30" || c.Run.Context[1].Body != "keep this 90" {
		t.Fatalf("selection %+v (read %d), context %d", s, gotBefore, len(c.Run.Context))
	}
	if s.Omitted[c.Run.Context[0].ID] != 9 || s.Omitted[c.Run.Context[1].ID] != 59 || s.Omitted[trigger.ID] != 29 {
		t.Fatalf("omitted %v", s.Omitted)
	}
	if len(c.Run.Pins) != 1 || c.Run.Pins[0].Body != "Billing uses Postgres." {
		t.Fatalf("pins %+v", c.Run.Pins)
	}

	// When selection fails, the plain recent window: the latest 10,
	// counting the trigger, with what came before it marked.
	fail = errors.New("laya is down")
	trigger = b.Post(rm.Slug, "@elliot again?")
	c = claimCtx(t, runner)
	s = c.Run.Selection
	if s.Method != "recent" || len(c.Run.Context) != 10 || s.Kept != 9 || s.Omitted[c.Run.Context[0].ID] != 90 {
		t.Fatalf("fallback %+v, context %d", s, len(c.Run.Context))
	}

	// In a thread: the root and the replies; the fallback keeps the root.
	root := b.Post(rm.Slug, "Thread root: requirements are Okta SSO")
	for i := range 30 {
		b.Post(rm.Slug, fmt.Sprintf("reply %d", i), map[string]any{"thread_id": root.ID})
	}
	b.Post(rm.Slug, "@elliot which IdP?", map[string]any{"thread_id": root.ID})
	c = claimCtx(t, runner)
	s = c.Run.Selection
	if s.Method != "recent" || len(c.Run.Context) != 11 || c.Run.Context[0].ID != root.ID || s.Omitted[c.Run.Context[1].ID] != 21 {
		t.Fatalf("thread fallback %+v, context %d", s, len(c.Run.Context))
	}
	fail = nil
	b.Post(rm.Slug, "@elliot keep going", map[string]any{"thread_id": root.ID})
	c = claimCtx(t, runner)
	if c.Run.Selection.Method != "system1" || !gotThread || gotBefore != 32 {
		t.Fatalf("thread selection %+v read %d", c.Run.Selection, gotBefore)
	}

	// A message posted after the trigger, while the run waited, is always
	// sent.
	b.Post(rm.Slug, "@elliot one more")
	b.Post(rm.Slug, "and also this")
	c = claimCtx(t, runner)
	last := c.Run.Context[len(c.Run.Context)-1]
	if last.Body != "and also this" {
		t.Fatalf("later message missing: %+v", c.Run.Context)
	}
}

// Without System 1, a run gets the plain window, as before selection.
func TestRunContextWithoutSystem1(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	rm := e.Room(brennan, "Studio")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "@elliot"}).Expect(t, http.StatusOK)
	_, runnerSecret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(runnerSecret)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2"}}}).
		Expect(t, http.StatusOK)
	for i := range 50 {
		b.Post(rm.Slug, fmt.Sprintf("chatter %d", i))
	}
	b.Post(rm.Slug, "@elliot hi")
	c := claimCtx(t, runner)
	if c.Run.Selection.Method != "recent" || len(c.Run.Context) != 40 || c.Run.Selection.Window != 39 || len(c.Run.Pins) != 0 {
		t.Fatalf("plain window %+v, context %d", c.Run.Selection, len(c.Run.Context))
	}
}
