package api_test

import (
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestDeleteMessages covers 0129: a person deletes their own messages and
// their agents'; an agent deletes its own, and its owner's or the owner's
// other agents' only in a run its owner started with a message of their
// own; nobody deletes someone else's.
func TestDeleteMessages(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, sam := e.Member("brennan"), e.Member("sam")
	rm := e.Room(brennan, "Lab", sam)
	b, s := e.As(brennan), e.As(sam)
	for _, h := range []string{"darlene", "elliot"} {
		createAgent(t, b, map[string]any{"handle": h, "runtime": "claude", "mention_policy": "room"})
		b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
	}
	createAgent(t, s, map[string]any{"handle": "samsbot", "runtime": "claude"})
	s.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "samsbot"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rs)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "1"}}}).Expect(t, http.StatusOK)
	_, ss := e.Key(sam, api.KeyRequest{Label: "pc", Preset: "runner"})
	samRunner := e.Bearer(ss)
	samRunner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "pc", "runtimes": map[string]any{"claude": map[string]any{"version": "1"}}}).Expect(t, http.StatusOK)

	// claim takes the next run of the runner's owner and returns its token.
	claim := func(r *tu.Client) (*tu.Client, string) {
		t.Helper()
		var c endClaim
		r.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}).Expect(t, http.StatusOK).JSON(t, &c)
		return e.Bearer(c.Run.Token), c.Run.ID
	}
	finish := func(r *tu.Client, id string) {
		t.Helper()
		r.Do("POST", "/api/v1/runner/runs/"+id+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	}
	del := func(c *tu.Client, id string, want int) {
		t.Helper()
		c.Do("DELETE", "/api/v1/messages/"+id, nil).Expect(t, want)
	}

	// Darlene's and Sam's bot's messages, posted in their runs.
	b.Post(rm.Slug, "@darlene say hi")
	darleneRun, id := claim(runner)
	dMsg := darleneRun.Post(rm.Slug, "hi from darlene")
	dMsg2 := darleneRun.Post(rm.Slug, "second")
	finish(runner, id)
	s.Post(rm.Slug, "@samsbot say hi")
	samRun, sid := claim(samRunner)
	sMsg := samRun.Post(rm.Slug, "hi from samsbot")
	finish(samRunner, sid)
	mine := b.Post(rm.Slug, "my own")
	samsOwn := s.Post(rm.Slug, "sam's own")

	// A person: their own and their agents', never anyone else's.
	del(b, mine.ID, http.StatusNoContent)
	del(b, dMsg.ID, http.StatusNoContent)
	del(b, sMsg.ID, http.StatusForbidden)
	del(b, samsOwn.ID, http.StatusForbidden)
	del(s, dMsg2.ID, http.StatusForbidden)

	// An agent asked by someone else: only its own.
	toDelete := b.Post(rm.Slug, "delete me later")
	s.Post(rm.Slug, "@elliot delete brennan's message")
	elliot, eid := claim(runner)
	del(elliot, toDelete.ID, http.StatusForbidden)
	own := elliot.Post(rm.Slug, "elliot's own")
	del(elliot, own.ID, http.StatusNoContent)
	finish(runner, eid)

	// Asked by its owner: the owner's and the owner's other agents', not
	// someone else's.
	b.Post(rm.Slug, "@elliot delete those messages")
	elliot, eid = claim(runner)
	del(elliot, toDelete.ID, http.StatusNoContent)
	del(elliot, dMsg2.ID, http.StatusNoContent)
	del(elliot, samsOwn.ID, http.StatusForbidden)
	del(elliot, sMsg.ID, http.StatusForbidden)
	finish(runner, eid)

	// Deleted messages are tombstones.
	var got struct {
		Message struct {
			Body    string `json:"body"`
			Deleted bool   `json:"deleted"`
		} `json:"message"`
	}
	b.Do("GET", "/api/v1/messages/"+toDelete.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if !got.Message.Deleted || got.Message.Body != "" {
		t.Fatalf("not deleted: %+v", got.Message)
	}
}
