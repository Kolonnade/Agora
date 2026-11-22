package api_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type taskOut struct {
	Task    store.Task    `json:"task"`
	Message store.Message `json:"message"`
}

func TestTaskCreateAssignClaimUpdate(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	rm := e.TeamRoom(alex, "General", blake)
	e.Room(casey, "Elsewhere")
	a := e.As(alex)
	_, bot := e.AgentKey(alex, "fizz")

	// Assign to a key: announced as a message, lands in that key's inbox.
	var out taskOut
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Write the report", "body": "details", "assignee": "@alex/fizz"}).
		Expect(t, http.StatusCreated).JSON(t, &out)
	if out.Task.Status != "open" || out.Task.Assignee == nil || *out.Task.Assignee != "alex/fizz" || out.Task.CreatedBy != "alex" {
		t.Fatalf("task %+v", out.Task)
	}
	if !strings.Contains(out.Message.Body, "Write the report") || out.Message.Task == nil || out.Message.Task.ID != out.Task.ID {
		t.Fatalf("announcement %+v", out.Message)
	}
	items := e.Bearer(bot).Inbox()
	if len(items) != 1 || items[0].Reason != "assignment" || items[0].TaskID == nil || *items[0].TaskID != out.Task.ID {
		t.Fatalf("assignment inbox %+v", items)
	}
	// Assign to a person.
	var p taskOut
	e.As(blake).Do("POST", "/api/v1/tasks", map[string]any{"room": rm.ID, "title": "Review", "assignee": "alex"}).Expect(t, http.StatusCreated).JSON(t, &p)
	if got := a.Inbox(); len(got) != 1 || got[0].Reason != "assignment" {
		t.Fatalf("person assignment %+v", got)
	}
	// Bad assignees and titles.
	for _, as := range []string{"@casey", "@alex/nope", "@nobody"} {
		a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "x", "assignee": as}).Expect(t, http.StatusBadRequest)
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": ""}).Expect(t, http.StatusBadRequest)
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "a\nb"}).Expect(t, http.StatusBadRequest)
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": "nope", "title": "x"}).Expect(t, http.StatusNotFound)

	// Claim with the key; a second claim is 409 with the current task.
	var claimed taskOut
	e.Bearer(bot).Do("POST", "/api/v1/tasks/"+out.Task.ID+"/claim", nil).Expect(t, http.StatusOK).JSON(t, &claimed)
	if claimed.Task.Status != "claimed" || claimed.Task.ClaimedBy == nil || *claimed.Task.ClaimedBy != "alex/fizz" {
		t.Fatalf("claimed %+v", claimed.Task)
	}
	r := e.As(blake).Do("POST", "/api/v1/tasks/"+out.Task.ID+"/claim", nil).Expect(t, http.StatusConflict)
	if r.ErrCode() != "already_claimed" || !strings.Contains(string(r.Body), out.Task.ID) {
		t.Fatalf("conflict body %s", r.Body)
	}
	a.Do("POST", "/api/v1/tasks/00000000-0000-0000-0000-000000000000/claim", nil).Expect(t, http.StatusNotFound)

	// Status updates with a note post in the task's thread.
	var upd taskOut
	e.Bearer(bot).Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"status": "needs_review", "note": "Draft is up"}).
		Expect(t, http.StatusOK).JSON(t, &upd)
	if upd.Task.Status != "needs_review" {
		t.Fatalf("status %q", upd.Task.Status)
	}
	var th msgList
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages?thread="+out.Task.MessageID, nil).Expect(t, http.StatusOK).JSON(t, &th)
	if len(th.Messages) != 1 || !strings.Contains(th.Messages[0].Body, "needs_review") || !strings.Contains(th.Messages[0].Body, "Draft is up") ||
		th.Messages[0].Via == nil || th.Messages[0].Via.Label != "fizz" {
		t.Fatalf("note thread %+v", th.Messages)
	}
	a.Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"status": "finished"}).Expect(t, http.StatusBadRequest)
	a.Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"title": ""}).Expect(t, http.StatusBadRequest)
	// Back to open clears the claim, so it can be claimed again.
	a.Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"status": "open"}).Expect(t, http.StatusOK).JSON(t, &upd)
	if upd.Task.ClaimedBy != nil {
		t.Fatalf("reopened still claimed: %+v", upd.Task)
	}
	e.As(blake).Do("POST", "/api/v1/tasks/"+out.Task.ID+"/claim", nil).Expect(t, http.StatusOK)

	// Filters.
	list := func(q string) []store.Task {
		var l struct {
			Tasks []store.Task `json:"tasks"`
		}
		a.Do("GET", "/api/v1/tasks"+q, nil).Expect(t, http.StatusOK).JSON(t, &l)
		return l.Tasks
	}
	if got := list(""); len(got) != 2 {
		t.Fatalf("all tasks %d", len(got))
	}
	if got := list("?status=claimed"); len(got) != 1 || got[0].ID != out.Task.ID {
		t.Fatalf("status filter %+v", got)
	}
	if got := list("?status=open"); len(got) != 1 || got[0].ID != p.Task.ID {
		t.Fatalf("open filter %+v", got)
	}
	if got := list("?assignee=@alex/fizz"); len(got) != 1 || got[0].ID != out.Task.ID {
		t.Fatalf("assignee key filter %+v", got)
	}
	if got := list("?assignee=alex"); len(got) != 1 || got[0].ID != p.Task.ID {
		t.Fatalf("assignee person filter %+v", got)
	}
	if got := list("?room=" + rm.Slug + "&status=done"); len(got) != 0 {
		t.Fatalf("room+status %+v", got)
	}
	a.Do("GET", "/api/v1/tasks?status=bogus", nil).Expect(t, http.StatusBadRequest)
	var one struct {
		Task store.Task `json:"task"`
	}
	a.Do("GET", "/api/v1/tasks/"+p.Task.ID, nil).Expect(t, http.StatusOK).JSON(t, &one)
	if one.Task.Title != "Review" {
		t.Fatalf("get task %+v", one.Task)
	}
}

func TestTaskNoteInThreadedTask(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.TeamRoom(alex, "General")
	a := e.As(alex)
	root := a.Post(rm.Slug, "let's plan")
	var out taskOut
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Sub task", "thread_id": root.ID}).Expect(t, http.StatusCreated).JSON(t, &out)
	if out.Message.ThreadID == nil || *out.Message.ThreadID != root.ID {
		t.Fatalf("task message not in thread: %+v", out.Message)
	}
	a.Do("PATCH", "/api/v1/tasks/"+out.Task.ID, map[string]any{"status": "done", "note": "all finished"}).Expect(t, http.StatusOK)
	var th msgList
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages?thread="+root.ID, nil).Expect(t, http.StatusOK).JSON(t, &th)
	found := false
	for _, m := range th.Messages {
		if strings.Contains(m.Body, "all finished") {
			found = true
		}
	}
	if !found {
		t.Fatalf("note for a task created in a thread was lost: %+v", th.Messages)
	}
}

func TestTaskAssignmentRespectsMentionPolicy(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "General", blake)
	_, bot := e.AgentKey(alex, "fizz") // owner policy
	_, open := e.Key(alex, api.KeyRequest{Label: "open", Preset: "agent", MentionPolicy: "room"})
	e.As(blake).Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "do my bidding", "assignee": "@alex/fizz"}).Expect(t, http.StatusCreated)
	if got := e.Bearer(bot).Inbox(); len(got) != 0 {
		t.Fatalf("owner-policy key took an assignment from another member: %+v", got)
	}
	e.As(blake).Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "please", "assignee": "@alex/open"}).Expect(t, http.StatusCreated)
	if got := e.Bearer(open).Inbox(); len(got) != 1 {
		t.Fatalf("room-policy key assignment: %+v", got)
	}
	e.As(alex).Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "mine", "assignee": "@alex/fizz"}).Expect(t, http.StatusCreated)
	if got := e.Bearer(bot).Inbox(); len(got) != 1 {
		t.Fatalf("owner's own assignment: %+v", got)
	}
}

func TestTaskClaimIsAtomic(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.TeamRoom(alex, "General")
	var out taskOut
	e.As(alex).Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "race"}).Expect(t, http.StatusCreated).JSON(t, &out)

	const n = 12
	clients := make([]*tu.Client, n)
	for i := range clients {
		m := e.Member("racer" + string(rune('a'+i)))
		e.As(alex).Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": m.Handle}).Expect(t, http.StatusOK)
		e.As(alex).Do("POST", "/api/v1/teams/"+*rm.Team+"/members", map[string]string{"member": m.Handle}).Expect(t, http.StatusOK)
		_, s := e.AgentKey(m, "bot")
		clients[i] = e.Bearer(s)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	codes := map[int]int{}
	var winner string
	start := make(chan struct{})
	for _, c := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r := c.Do("POST", "/api/v1/tasks/"+out.Task.ID+"/claim", nil)
			mu.Lock()
			codes[r.Status]++
			if r.Status == http.StatusOK {
				var x taskOut
				r.JSON(t, &x)
				winner = *x.Task.ClaimedBy
			}
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if codes[http.StatusOK] != 1 || codes[http.StatusConflict] != n-1 {
		t.Fatalf("claim results %v", codes)
	}
	var one struct {
		Task store.Task `json:"task"`
	}
	e.As(alex).Do("GET", "/api/v1/tasks/"+out.Task.ID, nil).Expect(t, http.StatusOK).JSON(t, &one)
	if one.Task.ClaimedBy == nil || *one.Task.ClaimedBy != winner {
		t.Fatalf("stored claim %v, winner %s", one.Task.ClaimedBy, winner)
	}
}

// TestTaskListQuery: ?q= keeps the tasks whose title or number match
// (0044), by team or room, with the status filter, never by body.
func TestTaskListQuery(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.TeamRoom(alex, "General")
	a := e.As(alex)
	ids := map[string]string{}
	for _, in := range []map[string]any{
		{"title": "#0024 — The board scrolls", "body": "the flicker is elsewhere"},
		{"title": "#0124 — Upload retries"},
		{"title": "2400 — Old logs"},
		{"title": "Bisect LED Flicker"},
	} {
		in["room"] = rm.Slug
		var out taskOut
		a.Do("POST", "/api/v1/tasks", in).Expect(t, http.StatusCreated).JSON(t, &out)
		ids[out.Task.Title] = out.Task.ID
	}
	list := func(qs string) []string {
		t.Helper()
		var out struct {
			Tasks []store.Task `json:"tasks"`
		}
		a.Do("GET", "/api/v1/tasks?"+qs, nil).Expect(t, http.StatusOK).JSON(t, &out)
		var titles []string
		for _, tk := range out.Tasks {
			titles = append(titles, tk.Title)
		}
		return titles
	}
	one := func(qs, want string) {
		t.Helper()
		if got := list(qs); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q, want only %q", qs, got, want)
		}
	}
	for _, q := range []string{"%230024", "0024", "24", "board", "BOARD+scrolls"} {
		one("q="+q, "#0024 — The board scrolls")
	}
	one("q=led-flicker", "Bisect LED Flicker") // not the body of #0024
	one("q="+ids["#0124 — Upload retries"][:8], "#0124 — Upload retries")
	one("team="+*rm.Team+"&q=24", "#0024 — The board scrolls")
	one("room="+rm.Slug+"&q=24", "#0024 — The board scrolls")
	if got := list("q=24+upload"); len(got) != 0 {
		t.Errorf("every word must match: %q", got)
	}
	if got := list("q=nothing"); len(got) != 0 {
		t.Errorf("no match: %q", got)
	}
	if got := list("q="); len(got) != 4 {
		t.Errorf("empty query: %q", got)
	}
	// With the status filter.
	a.Do("PATCH", "/api/v1/tasks/"+ids["#0024 — The board scrolls"], map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	one("status=done&q=24", "#0024 — The board scrolls")
	if got := list("status=open&q=24"); len(got) != 0 {
		t.Errorf("status and query: %q", got)
	}
}
