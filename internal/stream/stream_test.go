package stream_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type event struct {
	Cursor int64           `json:"cursor"`
	Type   string          `json:"type"`
	Room   string          `json:"room"`
	Data   json.RawMessage `json:"data"`
	Build  string          `json:"build"`
}

// conn pumps frames into a channel: a websocket Read whose context expires
// closes the connection, so timeouts are applied to the channel instead.
type conn struct {
	t      *testing.T
	c      *websocket.Conn
	frames chan []byte
	err    chan error
}

func dial(t *testing.T, e *tu.Env, cl *tu.Client, query string) (*conn, event) {
	t.Helper()
	c, err := tryDial(e, cl, query)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	cn := &conn{t: t, c: c, frames: make(chan []byte, 1024), err: make(chan error, 1)}
	t.Cleanup(func() { c.CloseNow() })
	go func() {
		for {
			_, b, err := c.Read(context.Background())
			if err != nil {
				cn.err <- err
				return
			}
			cn.frames <- b
		}
	}()
	hello := cn.next()
	if hello.Type != "hello" {
		t.Fatalf("first frame %+v", hello)
	}
	return cn, hello
}

func tryDial(e *tu.Env, cl *tu.Client, query string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(e.URL, "http") + "/api/v1/stream" + query
	c, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: cl.Header()})
	return c, err
}

var errTimeout = fmt.Errorf("timeout")

func (c *conn) read(timeout time.Duration) (event, error) {
	deadline := time.After(timeout)
	for {
		select {
		case b := <-c.frames:
			var ev event
			if err := json.Unmarshal(b, &ev); err != nil {
				c.t.Fatalf("bad frame %s", b)
			}
			if ev.Type == "ping" {
				continue
			}
			return ev, nil
		case err := <-c.err:
			return event{}, err
		case <-deadline:
			return event{}, errTimeout
		}
	}
}

func (c *conn) next() event {
	c.t.Helper()
	ev, err := c.read(5 * time.Second)
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	return ev
}

// until reads until an event of type typ, returning everything seen.
func (c *conn) until(typ string) []event {
	c.t.Helper()
	var seen []event
	for {
		ev := c.next()
		seen = append(seen, ev)
		if ev.Type == typ {
			return seen
		}
	}
}

// quiet asserts nothing (but pings) arrives for d.
func (c *conn) quiet(d time.Duration) {
	c.t.Helper()
	ev, err := c.read(d)
	if err != errTimeout {
		c.t.Fatalf("unexpected event %+v (%v)", ev, err)
	}
}

func types(evs []event) []string {
	var out []string
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

// The hello names the running build, so an open tab that reconnects after a
// deploy learns it runs old code (0080).
func TestStreamHelloNamesTheBuild(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	e.Hub.Build = "abc1234"
	alex := e.Member("alex")
	_, secret := e.AgentKey(alex, "fizz")
	_, hello := dial(t, e, e.Bearer(secret), "")
	if hello.Build != "abc1234" {
		t.Fatalf("hello build %q, want abc1234", hello.Build)
	}
}

func TestStreamKeyInboxByDefaultAndFirehose(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "General")
	_, secret := e.AgentKey(alex, "fizz")
	k := e.Bearer(secret)

	inbox, _ := dial(t, e, k, "")
	fire, _ := dial(t, e, k, "?firehose=1")

	a := e.As(alex)
	a.Post(rm.Slug, "plain chatter")
	m := a.Post(rm.Slug, "@alex/fizz look")

	ev := inbox.next()
	if ev.Type != "inbox.item" || ev.Room != rm.ID {
		t.Fatalf("key default stream got %+v first (want only its inbox)", ev)
	}
	var d struct {
		KeyID     string `json:"key_id"`
		Reason    string `json:"reason"`
		MessageID string `json:"message_id"`
	}
	_ = json.Unmarshal(ev.Data, &d)
	if d.Reason != "mention" || d.MessageID != m.ID {
		t.Fatalf("inbox event %s", ev.Data)
	}
	inbox.quiet(300 * time.Millisecond)

	seen := fire.until("inbox.item")
	got := strings.Join(types(seen), ",")
	if !strings.HasPrefix(got, "message.created,message.created") && !strings.HasPrefix(got, "message.created,inbox.item") {
		t.Fatalf("firehose got %s", got)
	}
	var created store.Message
	_ = json.Unmarshal(seen[0].Data, &created)
	if created.Body != "plain chatter" {
		t.Fatalf("first firehose message %s", seen[0].Data)
	}

	// The member's own inbox items never reach the key's stream.
	e.Member("blake")
	e.As(alex).Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "blake"}).Expect(t, http.StatusOK)
	e.As(e.Member("blake")).Post(rm.Slug, "@alex hi")
	inbox.quiet(300 * time.Millisecond)

	// A key without rooms:read cannot subscribe.
	_, w := e.Key(alex, api.KeyRequest{Label: "writer", Scopes: []string{"messages:write"}})
	if _, err := tryDial(e, e.Bearer(w), ""); err == nil {
		t.Fatal("key without rooms:read subscribed")
	}
}

func TestStreamSessionResumeAndIsolation(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, eve := e.Member("alex"), e.Member("eve")
	rm := e.Room(alex, "General")
	eves := e.Room(eve, "Eves")
	a := e.As(alex)

	sa, hello := dial(t, e, a, "")
	se, _ := dial(t, e, e.As(eve), "")
	if hello.Cursor <= 0 {
		t.Fatalf("hello cursor %d", hello.Cursor)
	}
	m1 := a.Post(rm.Slug, "one")
	ev := sa.next()
	if ev.Type != "message.created" || ev.Room != rm.ID {
		t.Fatalf("session got %+v", ev)
	}
	cursor := ev.Cursor
	// Eve sees nothing of alex's room.
	se.quiet(300 * time.Millisecond)
	sa.c.Close(websocket.StatusNormalClosure, "")

	// While disconnected: more messages, and one in eve's room.
	a.Post(rm.Slug, "two")
	e.As(eve).Post(eves.Slug, "eve's own")
	a.Post(rm.Slug, "three", map[string]any{"thread_id": m1.ID})

	// Resume: replays from the cursor, only alex's rooms.
	sr, _ := dial(t, e, a, fmt.Sprintf("?since=%d", cursor))
	var bodies []string
	for len(bodies) < 2 {
		ev := sr.next()
		if ev.Room != rm.ID {
			t.Fatalf("replay leaked event from room %s: %+v", ev.Room, ev)
		}
		if ev.Type == "message.created" {
			var m store.Message
			_ = json.Unmarshal(ev.Data, &m)
			bodies = append(bodies, m.Body)
		}
		if ev.Cursor <= cursor {
			t.Fatalf("replayed old cursor %d <= %d", ev.Cursor, cursor)
		}
	}
	if bodies[0] != "two" || bodies[1] != "three" {
		t.Fatalf("replay bodies %v", bodies)
	}
	sr.until("thread.updated")

	// Eve's stream saw her own message.
	if evs := se.until("message.created"); evs[len(evs)-1].Room != eves.ID {
		t.Fatalf("eve got %+v", evs)
	}

	// Added to the room, eve starts seeing it.
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "eve"}).Expect(t, http.StatusOK)
	if evs := se.until("member.added"); evs[len(evs)-1].Room != rm.ID {
		t.Fatalf("member.added %+v", evs)
	}
	a.Post(rm.Slug, "welcome eve")
	// (Her feed hears about it too: feed.updated, 0030.)
	evs := se.until("message.created")
	ev = evs[len(evs)-1]
	var m store.Message
	_ = json.Unmarshal(ev.Data, &m)
	if ev.Type != "message.created" || m.Body != "welcome eve" {
		t.Fatalf("after join eve got %+v", ev)
	}
	// Removed, she stops seeing it (after the removal event).
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/eve", nil).Expect(t, http.StatusNoContent)
	se.until("member.removed")
	a.Post(rm.Slug, "eve is gone")
	se.quiet(300 * time.Millisecond)

	// Browser connections must come from the site.
	bad := e.As(alex)
	bad.Origin = "https://evil.example"
	if _, err := tryDial(e, bad, ""); err == nil {
		t.Fatal("cross-origin browser WebSocket accepted")
	}
}

func TestStreamRecheckDisconnects(t *testing.T) {
	var allowed atomic.Bool
	allowed.Store(true)
	e := tu.NewEnv(t, tu.Options{
		RecheckEvery: 100 * time.Millisecond,
		Recheck:      func(ctx context.Context, p *authz.Principal) bool { return allowed.Load() },
	})
	alex := e.Member("alex")
	e.Room(alex, "General")
	_, secret := e.AgentKey(alex, "fizz")
	c, _ := dial(t, e, e.Bearer(secret), "")
	c.quiet(300 * time.Millisecond)
	allowed.Store(false)
	_, err := c.read(3 * time.Second)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("expected policy close, got %v", err)
	}
}

// A room pending deletion (0032) drops out of its members' streams with
// room.deleted, and comes back with room.restored when it is cancelled.
func TestStreamPendingDeletion(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "General", blake)
	a := e.As(alex)
	sb, _ := dial(t, e, e.As(blake), "")
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"?confirm="+rm.Slug, nil).Expect(t, http.StatusAccepted)
	evs := sb.until("room.deleted")
	var d struct {
		DeleteAt *time.Time `json:"delete_at"`
	}
	_ = json.Unmarshal(evs[len(evs)-1].Data, &d)
	if evs[len(evs)-1].Room != rm.ID || d.DeleteAt == nil {
		t.Fatalf("room.deleted %+v", evs)
	}
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/restore", nil).Expect(t, http.StatusOK)
	if evs := sb.until("room.restored"); evs[len(evs)-1].Room != rm.ID {
		t.Fatalf("room.restored %+v", evs)
	}
	// The restore notice, and what follows, reach the member again.
	evs = sb.until("message.created")
	var m store.Message
	_ = json.Unmarshal(evs[len(evs)-1].Data, &m)
	if !strings.Contains(m.Body, "Deletion cancelled") {
		t.Fatalf("after restore got %+v", m)
	}
}

// An agent's run events reach its owner's browser even in a room the owner
// is not in, for the agents activity page (0038); nobody else outside the
// room gets them, and keys keep their inbox and room firehose.
func TestStreamAgentRunReachesItsOwner(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, mina, jonas := e.Member("brennan"), e.Member("mina"), e.Member("jonas")
	ops := e.Room(mina, "Ops", brennan)
	b := e.As(brennan)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+ops.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)
	e.As(mina).Do("DELETE", "/api/v1/rooms/"+ops.Slug+"/members/brennan", nil).Expect(t, http.StatusNoContent)
	// It left with its owner (0223); a shared agent can be there without.
	elliot, err := e.Store.AgentByRef(t.Context(), "elliot")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Store.AddRoomMember(t.Context(), ops.ID, elliot.ID); err != nil {
		t.Fatal(err)
	}

	sb, _ := dial(t, e, b, "")
	sj, _ := dial(t, e, e.As(jonas), "")
	_, secret := e.Key(brennan, api.KeyRequest{Label: "watch", Preset: "agent"})
	sk, _ := dial(t, e, e.Bearer(secret), "?firehose=1")
	e.As(mina).Post(ops.Slug, "@elliot please look")
	evs := sb.until("agent.run")
	run := evs[len(evs)-1]
	var d struct {
		Status string `json:"status"`
		Agent  struct {
			Handle  string `json:"handle"`
			OwnerID string `json:"owner_id"`
		} `json:"agent"`
	}
	_ = json.Unmarshal(run.Data, &d)
	if run.Room != ops.ID || d.Status != "queued" || d.Agent.Handle != "elliot" || d.Agent.OwnerID != brennan.ID {
		t.Fatalf("agent.run %+v %s", run, run.Data)
	}
	for _, ev := range evs {
		if ev.Type == "message.created" {
			t.Errorf("the owner got a message from a room they are not in: %s", ev.Data)
		}
	}
	sj.quiet(300 * time.Millisecond)
	sk.quiet(300 * time.Millisecond)
}

// System status events (0101) are tailored per connection: the agent's owner
// receives steps and can_stop; another room member receives the working state
// with steps stripped from the wire JSON until share_steps is turned on; and
// finishing done sends action=remove.
func TestStreamStatusVisibility(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, carlos := e.Member("brennan"), e.Member("carlos")
	lab := e.Room(brennan, "Lab", carlos)
	b, ca := e.As(brennan), e.As(carlos)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
	b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	_, rsec := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rsec)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2.1"}}}).Expect(t, http.StatusOK)

	sb, _ := dial(t, e, b, "")
	sc, _ := dial(t, e, ca, "")

	b.Post(lab.Slug, "@elliot inspect")
	var cl struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"runtimes": []string{"claude"}, "wait": 0}).Expect(t, http.StatusOK).JSON(t, &cl)
	runner.Do("POST", "/api/v1/runner/runs/"+cl.Run.ID+"/steps", map[string]any{
		"steps": []map[string]any{{"text": "Reading secret-free/path.go", "tool": "read"}},
	}).Expect(t, http.StatusOK)

	waitStatus := func(cn *conn, wantStep bool) store.StatusEventData {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			evs := cn.until("status")
			last := evs[len(evs)-1]
			var d store.StatusEventData
			_ = json.Unmarshal(last.Data, &d)
			if d.Action == "upsert" && d.Entry != nil && d.Entry.State == "running" {
				if !wantStep || d.Entry.CurrentStep != "" {
					if !wantStep && strings.Contains(string(last.Data), "secret-free/path.go") {
						t.Fatalf("non-owner wire payload leaked step text: %s", last.Data)
					}
					return d
				}
			}
		}
		t.Fatalf("timed out waiting for running status event")
		return store.StatusEventData{}
	}

	bEv := waitStatus(sb, true)
	if bEv.Entry.CurrentStep != "Reading secret-free/path.go" || !bEv.Entry.CanSeeSteps || !bEv.Entry.CanStop {
		t.Fatalf("owner status event = %+v", bEv.Entry)
	}
	// Carlos receives running status, never the step text or can_stop.
	// Wait specifically for the step-updated event (2nd running upsert after claim).
	deadline := time.Now().Add(5 * time.Second)
	sawCarlosRunning := false
	for time.Now().Before(deadline) {
		evs := sc.until("status")
		last := evs[len(evs)-1]
		if strings.Contains(string(last.Data), "secret-free/path.go") {
			t.Fatalf("non-owner wire payload leaked step text: %s", last.Data)
		}
		var d store.StatusEventData
		_ = json.Unmarshal(last.Data, &d)
		if d.Action == "upsert" && d.Entry != nil && d.Entry.State == "running" {
			if d.Entry.CanSeeSteps || d.Entry.CanStop || len(d.Entry.Steps) != 0 || d.Entry.CurrentStep != "" {
				t.Fatalf("non-owner got forbidden fields: %+v", d.Entry)
			}
			sawCarlosRunning = true
			break
		}
	}
	if !sawCarlosRunning {
		t.Fatal("non-owner never received running status event")
	}

	// Finish done -> action=remove arrives.
	runner.Do("POST", "/api/v1/runner/runs/"+cl.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	for {
		evs := sb.until("status")
		var d store.StatusEventData
		_ = json.Unmarshal(evs[len(evs)-1].Data, &d)
		if d.Action == "remove" && d.RunID == cl.Run.ID {
			break
		}
	}
}

// Watch links (0182) go on the wire only to the agent's owner: the owner's
// status upsert carries watch_url while the run is running; another member's
// live and replayed (?since=) frames never carry the link or the URL, even
// with share_steps on; and the run's end removes the entry.
func TestStreamStatusWatchURL(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, carlos := e.Member("brennan"), e.Member("carlos")
	lab := e.Room(brennan, "Lab", carlos)
	b, ca := e.As(brennan), e.As(carlos)
	b.Do("POST", "/api/v1/agents", map[string]any{"handle": "elliot", "runtime": "claude", "mention_policy": "room"}).Expect(t, http.StatusCreated)
	b.Do("PATCH", "/api/v1/agents/elliot", map[string]any{"share_steps": true}).Expect(t, http.StatusOK)
	b.Do("POST", "/api/v1/rooms/"+lab.Slug+"/members", map[string]string{"member": "elliot"}).Expect(t, http.StatusOK)

	_, rsec := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(rsec)
	runner.Do("POST", "/api/v1/runner/heartbeat", map[string]any{"name": "mac", "runtimes": map[string]any{"claude": map[string]any{"version": "2.1"}}}).Expect(t, http.StatusOK)

	sb, _ := dial(t, e, b, "")
	sc, helloC := dial(t, e, ca, "")

	b.Post(lab.Slug, "@elliot inspect")
	var cl struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"runtimes": []string{"claude"}, "wait": 0}).Expect(t, http.StatusOK).JSON(t, &cl)
	const watch = "https://gordon.tail1234.ts.net:8443/#/t/kolo-elliot-lab/observer"
	runner.Do("POST", "/api/v1/runner/runs/"+cl.Run.ID+"/heartbeat", map[string]any{"watch_url": watch}).Expect(t, http.StatusOK)

	// The owner gets an upsert with the link.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("the owner never got the watch link")
		}
		evs := sb.until("status")
		var d store.StatusEventData
		_ = json.Unmarshal(evs[len(evs)-1].Data, &d)
		if d.Action == "upsert" && d.Entry != nil && d.Entry.State == "running" && d.Entry.WatchURL == watch {
			break
		}
	}

	// The runner then sends a step, so the member's stream has a frame
	// after the link was set.
	runner.Do("POST", "/api/v1/runner/runs/"+cl.Run.ID+"/steps", map[string]any{
		"steps": []map[string]any{{"text": "Reading go.mod", "tool": "read"}},
	}).Expect(t, http.StatusOK)
	time.Sleep(200 * time.Millisecond) // let the step's event be written before replaying
	// Replay from before the run, while it still runs: the hub hydrates
	// each upsert from the live entry and tailors it the same way.
	sr, _ := dial(t, e, ca, fmt.Sprintf("?since=%d", helloC.Cursor))
	replayed := 0
	for {
		ev, err := sr.read(500 * time.Millisecond)
		if err == errTimeout {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(ev.Data), "gordon.tail1234") || strings.Contains(string(ev.Data), "watch_url") {
			t.Fatalf("carlos (replay) got the watch link: %s %s", ev.Type, ev.Data)
		}
		if ev.Type == "status" {
			replayed++
		}
	}
	if replayed == 0 {
		t.Fatal("carlos's replay had no status frames")
	}
	runner.Do("POST", "/api/v1/runner/runs/"+cl.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)

	checkMember := func(name string, cn *conn) {
		t.Helper()
		sawStep := false
		for {
			ev := cn.next()
			if strings.Contains(string(ev.Data), "gordon.tail1234") || strings.Contains(string(ev.Data), "watch_url") {
				t.Fatalf("%s got the watch link: %s %s", name, ev.Type, ev.Data)
			}
			if ev.Type != "status" {
				continue
			}
			var d store.StatusEventData
			_ = json.Unmarshal(ev.Data, &d)
			if d.Action == "upsert" && d.Entry != nil && d.Entry.CurrentStep == "Reading go.mod" {
				sawStep = true
			}
			if d.Action == "remove" && d.RunID == cl.Run.ID {
				break
			}
		}
		if !sawStep {
			t.Fatalf("%s never saw the step sent after the link", name)
		}
	}
	checkMember("carlos (live)", sc)
}
