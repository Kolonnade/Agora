package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type searchOut struct {
	Results []store.SearchResult    `json:"results"`
	Next    string                  `json:"next_cursor"`
	Order   string                  `json:"order"`
	Rooms   []store.SearchRoomCount `json:"rooms"`
}

func search(t *testing.T, c *tu.Client, query string) searchOut {
	t.Helper()
	var out searchOut
	c.Do("GET", "/api/v1/search?"+query, nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out
}

func q(s string) string { return "q=" + url.QueryEscape(s) }

func ids(out searchOut) map[string]string {
	m := map[string]string{}
	for _, r := range out.Results {
		m[r.ID] = r.Kind
	}
	return m
}

func TestSearchKindsAndFilters(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "Core", blake)
	other := e.Room(alex, "Other")
	a, b := e.As(alex), e.As(blake)

	msg := a.Post(rm.Slug, "The deployment pipeline is flaky on Tuesdays")
	reply := b.Post(rm.Slug, "Pipeline retried and it passed", map[string]any{"thread_id": msg.ID})
	elsewhere := a.Post(other.Slug, "Unrelated pipeline chatter")
	var task struct {
		Task store.Task `json:"task"`
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Fix the zeppelin build", "body": "It times out."}).Expect(t, http.StatusCreated).JSON(t, &task)
	b.Do("PATCH", "/api/v1/tasks/"+task.Task.ID, map[string]any{"status_note": "waiting on the quokka cache"}).Expect(t, http.StatusOK)
	var pin struct {
		Pin store.Pin `json:"pin"`
	}
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/pins", map[string]string{"body": "Deploys happen on Thursdays only"}).Expect(t, http.StatusCreated).JSON(t, &pin)
	pinnedMsg := a.Post(rm.Slug, "Wombat rule: never deploy on Fridays")
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/pins", map[string]string{"message_id": pinnedMsg.ID}).Expect(t, http.StatusCreated)
	file := a.Upload(rm.Slug, "q3-budget_report.pdf", "application/pdf", []byte("%PDF-1.4"))
	withFile := a.Post(rm.Slug, "attached the numbers", map[string]any{"attachments": []string{file.ID}})

	// Messages and replies, by word beginnings; a reply knows its thread.
	out := search(t, a, q("pipelin"))
	got := ids(out)
	if got[msg.ID] != "message" || got[reply.ID] != "reply" || got[elsewhere.ID] != "message" || out.Order != "relevance" {
		t.Fatalf("pipeline: %+v", out)
	}
	for _, r := range out.Results {
		if r.ID == reply.ID && (r.ThreadID == nil || *r.ThreadID != msg.ID || r.MessageID == nil || *r.MessageID != reply.ID) {
			t.Fatalf("reply result %+v", r)
		}
		if !strings.Contains(r.Snippet, "<b>") {
			t.Fatalf("snippet not highlighted: %q", r.Snippet)
		}
	}
	// ts_headline drops what looks like an HTML tag; a snippet keeps it.
	a.Post(rm.Slug, "Narwhal note: wrap it in <div> and check a<c & x > y")
	out = search(t, a, q("narwhal"))
	if len(out.Results) != 1 || !strings.Contains(out.Results[0].Snippet, "<div> and check a<c & x > y") {
		t.Fatalf("snippet lost text: %+v", out.Results)
	}
	// Tasks by title, body and status note; the task's announcement is not
	// a second result. (Setting a status note also posts it in the task's
	// thread, and that reply is found as a reply.)
	for _, w := range []string{"zeppelin", "times out", "quokka"} {
		out = search(t, a, q(w+" is:task"))
		if len(out.Results) != 1 || out.Results[0].Kind != "task" || out.Results[0].ID != task.Task.ID ||
			out.Results[0].Title != "Fix the zeppelin build" || out.Results[0].Status != "open" || out.Results[0].MessageID == nil {
			t.Fatalf("%s: %+v", w, out.Results)
		}
	}
	// Notes are pins; a pinned message is a message flagged pinned, and
	// is:pin finds both.
	out = search(t, a, q("thursdays is:pin"))
	if len(out.Results) != 1 || out.Results[0].Kind != "pin" || out.Results[0].ID != pin.Pin.ID {
		t.Fatalf("note: %+v", out.Results)
	}
	out = search(t, a, q("wombat"))
	pinnedFound := false
	for _, r := range out.Results {
		if r.ID == pinnedMsg.ID {
			pinnedFound = r.Kind == "message" && r.Pinned
		} else if r.Pinned {
			t.Fatalf("only the pinned message is pinned: %+v", r)
		}
	}
	if !pinnedFound {
		t.Fatalf("pinned message: %+v", out.Results)
	}
	out = search(t, a, q("is:pin"))
	if got := ids(out); len(got) != 2 || got[pin.Pin.ID] != "pin" || got[pinnedMsg.ID] != "message" {
		t.Fatalf("is:pin: %+v", out.Results)
	}
	// File names, split at punctuation; the result opens its message.
	for _, w := range []string{"budget", "q3 report", "budget_report"} {
		out = search(t, a, q(w))
		if len(out.Results) != 1 || out.Results[0].Kind != "file" || out.Results[0].ID != file.ID ||
			out.Results[0].MessageID == nil || *out.Results[0].MessageID != withFile.ID || out.Results[0].Title != "q3-budget_report.pdf" {
			t.Fatalf("file %q: %+v", w, out.Results)
		}
	}

	// Filters, as operators and as parameters.
	out = search(t, a, q("pipeline from:@blake"))
	if got := ids(out); len(got) != 1 || got[reply.ID] == "" {
		t.Fatalf("from: %+v", out.Results)
	}
	out = search(t, a, q("pipeline")+"&from=blake")
	if got := ids(out); len(got) != 1 || got[reply.ID] == "" {
		t.Fatalf("from param: %+v", out.Results)
	}
	out = search(t, a, q("pipeline in:#"+other.Slug))
	if got := ids(out); len(got) != 1 || got[elsewhere.ID] == "" {
		t.Fatalf("in: %+v", out.Results)
	}
	out = search(t, a, q("pipeline team:"+*rm.Team))
	if got := ids(out); len(got) != 2 || got[elsewhere.ID] != "" {
		t.Fatalf("team: %+v", out.Results)
	}
	out = search(t, a, q("has:file"))
	if got := ids(out); len(got) != 2 || got[withFile.ID] != "message" || got[file.ID] != "file" {
		t.Fatalf("has:file: %+v", out.Results)
	}
	out = search(t, a, q("is:task"))
	if len(out.Results) != 1 || out.Results[0].ID != task.Task.ID || out.Order != "newest" {
		t.Fatalf("is:task: %+v", out)
	}
	out = search(t, a, q("pipeline is:reply"))
	if got := ids(out); len(got) != 1 || got[reply.ID] == "" {
		t.Fatalf("is:reply: %+v", out.Results)
	}
	out = search(t, a, q("pipeline")+"&kind=message,file")
	if got := ids(out); len(got) != 2 || got[reply.ID] != "" {
		t.Fatalf("kind param: %+v", out.Results)
	}
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	if out = search(t, a, q("pipeline after:"+tomorrow)); len(out.Results) != 0 {
		t.Fatalf("after: %+v", out.Results)
	}
	if out = search(t, a, q("pipeline before:"+yesterday)); len(out.Results) != 0 {
		t.Fatalf("before: %+v", out.Results)
	}
	if out = search(t, a, q("pipeline")+"&after="+yesterday+"&before="+tomorrow); len(out.Results) != 3 {
		t.Fatalf("date range: %+v", out.Results)
	}
	// Exclusions and phrases.
	if out = search(t, a, q("pipeline -flaky -chatter")); len(out.Results) != 1 || out.Results[0].ID != reply.ID {
		t.Fatalf("exclusion: %+v", out.Results)
	}
	if out = search(t, a, q(`"pipeline is flaky"`)); len(out.Results) != 1 || out.Results[0].ID != msg.ID {
		t.Fatalf("phrase: %+v", out.Results)
	}

	// Per-room counts ignore the room filter.
	out = search(t, a, q("pipeline in:"+rm.Slug)+"&counts=1")
	if len(out.Results) != 2 || len(out.Rooms) != 2 {
		t.Fatalf("counts: %+v", out)
	}

	// Bad requests say why.
	for _, bad := range []string{"", q("is:banana"), q("has:car"), q("x before:yesterday"), q("x") + "&cursor=nope", q("x") + "&order=sideways"} {
		a.Do("GET", "/api/v1/search?"+bad, nil).Expect(t, http.StatusBadRequest)
	}
	// Punctuation alone finds nothing.
	if out = search(t, a, q("!!!")); len(out.Results) != 0 {
		t.Fatalf("punctuation: %+v", out.Results)
	}
}

func TestSearchPaging(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "Busy")
	a := e.As(alex)
	var posted []string
	for i := 0; i < 7; i++ {
		posted = append(posted, a.Post(rm.Slug, "marmot report number "+string(rune('a'+i))).ID)
	}
	seen := map[string]bool{}
	cursor := ""
	pages := 0
	var newest []string
	for {
		out := search(t, a, q("marmot")+"&order=newest&limit=3&cursor="+url.QueryEscape(cursor))
		pages++
		for _, r := range out.Results {
			if seen[r.ID] {
				t.Fatalf("result %s twice", r.ID)
			}
			seen[r.ID] = true
			newest = append(newest, r.ID)
		}
		if out.Next == "" {
			break
		}
		cursor = out.Next
	}
	if pages != 3 || len(seen) != 7 || newest[0] != posted[6] || newest[6] != posted[0] {
		t.Fatalf("pages %d, seen %d, order %v", pages, len(seen), newest)
	}
}

func TestSearchVisibility(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	alpha := e.TeamRoom(alex, "Alpha", blake)
	beta := e.TeamRoom(alex, "Beta", blake)
	a, b := e.As(alex), e.As(blake)

	inAlpha := a.Post(alpha.Slug, "narwhal alpha")
	inBeta := a.Post(beta.Slug, "narwhal beta")
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": beta.Slug, "title": "narwhal beta task"}).Expect(t, http.StatusCreated)
	a.Do("POST", "/api/v1/rooms/"+beta.Slug+"/pins", map[string]string{"body": "narwhal beta note"}).Expect(t, http.StatusCreated)
	f := a.Upload(beta.Slug, "narwhal.txt", "text/plain", []byte("x"))
	a.Post(beta.Slug, "file", map[string]any{"attachments": []string{f.ID}})

	// Five, and the room's "Pinned a note" notice.
	if out := search(t, b, q("narwhal")); len(out.Results) != 6 {
		t.Fatalf("member sees %d: %+v", len(out.Results), out.Results)
	}
	// A non-member finds nothing, and naming the room is a 404.
	if out := search(t, e.As(casey), q("narwhal")); len(out.Results) != 0 {
		t.Fatalf("non-member: %+v", out.Results)
	}
	e.As(casey).Do("GET", "/api/v1/search?"+q("narwhal")+"&room="+alpha.Slug, nil).Expect(t, http.StatusNotFound)
	e.As(casey).Do("GET", "/api/v1/search?"+q("narwhal in:"+alpha.Slug), nil).Expect(t, http.StatusNotFound)

	// A key limited to Alpha sees only Alpha, and nothing of Beta: not its
	// messages, tasks, notes or files, even when Beta or its team is named.
	var all []string
	for _, s := range authz.AllScopes {
		all = append(all, string(s))
	}
	_, secret := e.Key(blake, api.KeyRequest{Label: "alpha-only", Scopes: all, RoomIDs: []string{alpha.ID}})
	k := e.Bearer(secret)
	out := search(t, k, q("narwhal"))
	if len(out.Results) != 1 || out.Results[0].ID != inAlpha.ID {
		t.Fatalf("key: %+v", out.Results)
	}
	k.Do("GET", "/api/v1/search?"+q("narwhal")+"&room="+beta.Slug, nil).Expect(t, http.StatusNotFound)
	if out = search(t, k, q("narwhal team:"+*beta.Team)); len(out.Results) != 0 {
		t.Fatalf("key team: %+v", out.Results)
	}
	k.Do("GET", "/api/v1/search?"+q("narwhal in:"+beta.Slug), nil).Expect(t, http.StatusNotFound)

	// Leaving a room hides its messages at once.
	a.Do("DELETE", "/api/v1/rooms/"+beta.Slug+"/members/blake", nil).Expect(t, http.StatusNoContent)
	for _, r := range search(t, b, q("narwhal")).Results {
		if r.ID == inBeta.ID {
			t.Fatal("left room still searchable")
		}
	}

	// Deleted messages never appear, nor do their files.
	gone := a.Post(alpha.Slug, "ocelot secret")
	gf := a.Upload(alpha.Slug, "ocelot.txt", "text/plain", []byte("x"))
	withGF := a.Post(alpha.Slug, "ocelot file", map[string]any{"attachments": []string{gf.ID}})
	a.Do("DELETE", "/api/v1/messages/"+gone.ID, nil).Expect(t, http.StatusNoContent)
	a.Do("DELETE", "/api/v1/messages/"+withGF.ID, nil).Expect(t, http.StatusNoContent)
	if out = search(t, a, q("ocelot")); len(out.Results) != 0 {
		t.Fatalf("deleted: %+v", out.Results)
	}
}
