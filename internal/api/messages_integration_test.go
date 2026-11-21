package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type msgList struct {
	Messages []store.Message `json:"messages"`
	LastSeq  int64           `json:"last_seq"`
}

func TestMessagesPostThreadsEditDelete(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "General", blake)
	a, b := e.As(alex), e.As(blake)

	root := a.Post(rm.Slug, "Root message  \n\n")
	if root.Body != "Root message" || root.Seq != 1 || root.Author.ID != alex.ID || root.Via != nil || root.ThreadID != nil {
		t.Fatalf("root %+v", root)
	}
	r1 := b.Post(rm.Slug, "first reply", map[string]any{"thread_id": root.ID})
	r2 := a.Post(rm.Slug, "second reply", map[string]any{"thread_id": root.ID})
	if r1.ThreadID == nil || *r1.ThreadID != root.ID || r2.Seq != 3 {
		t.Fatalf("replies %+v %+v", r1, r2)
	}
	// Threads are one level deep.
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "nested", "thread_id": r1.ID}).Expect(t, http.StatusBadRequest)
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "x", "thread_id": "not-a-uuid"}).Expect(t, http.StatusBadRequest)

	var got struct {
		Message store.Message `json:"message"`
	}
	a.Do("GET", "/api/v1/messages/"+root.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Message.ReplyCount != 2 || got.Message.LastReplyAt == nil {
		t.Fatalf("reply count %d", got.Message.ReplyCount)
	}
	// Top-level list excludes replies; ?thread= lists them.
	var top msgList
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &top)
	if len(top.Messages) != 1 || top.Messages[0].ID != root.ID || top.LastSeq != 3 {
		t.Fatalf("top %+v", top)
	}
	var th msgList
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages?thread="+root.ID, nil).Expect(t, http.StatusOK).JSON(t, &th)
	if len(th.Messages) != 2 || th.Messages[0].ID != r1.ID || th.Messages[1].ID != r2.ID {
		t.Fatalf("thread %+v", th.Messages)
	}
	// /thread works from the root or any reply.
	for _, id := range []string{root.ID, r1.ID} {
		var thr struct {
			Message store.Message   `json:"message"`
			Replies []store.Message `json:"replies"`
		}
		a.Do("GET", "/api/v1/messages/"+id+"/thread", nil).Expect(t, http.StatusOK).JSON(t, &thr)
		if thr.Message.ID != root.ID || len(thr.Replies) != 2 {
			t.Fatalf("thread from %s: %+v", id, thr)
		}
	}

	// Edit and delete: own messages only.
	b.Do("PATCH", "/api/v1/messages/"+root.ID, map[string]string{"body": "hijack"}).Expect(t, http.StatusForbidden)
	b.Do("DELETE", "/api/v1/messages/"+root.ID, nil).Expect(t, http.StatusForbidden)
	a.Do("PATCH", "/api/v1/messages/"+root.ID, map[string]string{"body": ""}).Expect(t, http.StatusBadRequest)
	a.Do("PATCH", "/api/v1/messages/"+root.ID, map[string]string{"body": "Edited @blake"}).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Message.Body != "Edited @blake" || got.Message.EditedAt == nil || len(got.Message.Mentions) != 1 {
		t.Fatalf("edited %+v", got.Message)
	}
	// A key edits only its own member's messages too.
	_, bk := e.AgentKey(blake, "bot")
	e.Bearer(bk).Do("PATCH", "/api/v1/messages/"+root.ID, map[string]string{"body": "x"}).Expect(t, http.StatusForbidden)
	e.Bearer(bk).Do("PATCH", "/api/v1/messages/"+r1.ID, map[string]string{"body": "edited by my key"}).Expect(t, http.StatusOK)

	b.Do("DELETE", "/api/v1/messages/"+r1.ID, nil).Expect(t, http.StatusNoContent)
	a.Do("GET", "/api/v1/messages/"+r1.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if !got.Message.Deleted || got.Message.Body != "" {
		t.Fatalf("tombstone %+v", got.Message)
	}
	b.Do("DELETE", "/api/v1/messages/"+r1.ID, nil).Expect(t, http.StatusForbidden) // already gone
	b.Do("PATCH", "/api/v1/messages/"+r1.ID, map[string]string{"body": "back"}).Expect(t, http.StatusForbidden)
	// The thread keeps its shape.
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages?thread="+root.ID, nil).Expect(t, http.StatusOK).JSON(t, &th)
	if len(th.Messages) != 2 {
		t.Fatalf("thread after delete %+v", th.Messages)
	}
	// Deleted messages are not searchable.
	var hits struct {
		Results []store.SearchResult `json:"results"`
	}
	a.Do("GET", "/api/v1/search?q=reply", nil).Expect(t, http.StatusOK).JSON(t, &hits)
	for _, h := range hits.Results {
		if h.ID == r1.ID {
			t.Fatal("deleted message found by search")
		}
	}
	if len(hits.Results) != 1 || hits.Results[0].ID != r2.ID || hits.Results[0].Snippet == "" {
		t.Fatalf("search %+v", hits.Results)
	}
	a.Do("GET", "/api/v1/search", nil).Expect(t, http.StatusBadRequest)
	a.Do("GET", "/api/v1/messages/00000000-0000-0000-0000-000000000000", nil).Expect(t, http.StatusNotFound)
	a.Do("GET", "/api/v1/messages/garbage", nil).Expect(t, http.StatusNotFound)

	// Key-posted messages say "via" the key's label.
	m := e.Bearer(bk).Post(rm.Slug, "from my agent")
	if m.Author.ID != blake.ID || m.Via == nil || m.Via.Label != "bot" {
		t.Fatalf("via %+v", m)
	}
}

func TestMessageBodyLimits(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "General")
	a := e.As(alex)
	p := "/api/v1/rooms/" + rm.Slug + "/messages"
	a.Do("POST", p, map[string]string{"body": "  \n "}).Expect(t, http.StatusBadRequest)
	a.Do("POST", p, map[string]string{}).Expect(t, http.StatusBadRequest)
	a.Do("POST", p, "not an object").Expect(t, http.StatusBadRequest)
	a.Do("POST", p, []byte("{")).Expect(t, http.StatusBadRequest)
	// 40,000 characters (not bytes) is the limit.
	max := strings.Repeat("é", 40000)
	m := a.Post(rm.Slug, max)
	if len([]rune(m.Body)) != 40000 {
		t.Fatalf("body len %d", len([]rune(m.Body)))
	}
	a.Do("POST", p, map[string]string{"body": max + "x"}).Expect(t, http.StatusBadRequest)
	a.Do("PATCH", "/api/v1/messages/"+m.ID, map[string]string{"body": max + "x"}).Expect(t, http.StatusBadRequest)
	ids := make([]string, 21)
	for i := range ids {
		ids[i] = fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
	}
	a.Do("POST", p, map[string]any{"body": "x", "attachments": ids}).Expect(t, http.StatusBadRequest)
}

func TestMessagePagination(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "General")
	a := e.As(alex)
	for i := 1; i <= 120; i++ {
		a.Post(rm.Slug, fmt.Sprintf("message %d", i))
	}
	seqs := func(l msgList) []int64 {
		var s []int64
		for _, m := range l.Messages {
			s = append(s, m.Seq)
		}
		return s
	}
	get := func(q string) msgList {
		var l msgList
		a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages"+q, nil).Expect(t, http.StatusOK).JSON(t, &l)
		return l
	}
	// Default: the latest 50, oldest first.
	l := get("")
	s := seqs(l)
	if len(s) != 50 || s[0] != 71 || s[49] != 120 || l.LastSeq != 120 {
		t.Fatalf("latest page %v", s)
	}
	s = seqs(get("?before=71"))
	if len(s) != 50 || s[0] != 21 || s[49] != 70 {
		t.Fatalf("before page %v", s)
	}
	s = seqs(get("?before=21&limit=10"))
	if len(s) != 10 || s[0] != 11 || s[9] != 20 {
		t.Fatalf("before+limit page %v", s)
	}
	s = seqs(get("?since=100&limit=5"))
	if len(s) != 5 || s[0] != 101 || s[4] != 105 {
		t.Fatalf("since page %v", s)
	}
	s = seqs(get("?since=115"))
	if len(s) != 5 || s[0] != 116 {
		t.Fatalf("since tail %v", s)
	}
	if s = seqs(get("?since=120")); len(s) != 0 {
		t.Fatalf("since end %v", s)
	}
	// Limits are clamped.
	if s = seqs(get("?limit=1000")); len(s) != 50 {
		t.Fatalf("limit clamp %d", len(s))
	}
	if s = seqs(get("?limit=200")); len(s) != 200 && len(s) != 120 {
		t.Fatalf("limit 200 gave %d", len(s))
	}
	// Thread pagination too.
	root := a.Post(rm.Slug, "root")
	for i := range 5 {
		a.Post(rm.Slug, fmt.Sprintf("r%d", i), map[string]any{"thread_id": root.ID})
	}
	tl := get("?thread=" + root.ID + "&since=" + fmt.Sprint(root.Seq+2))
	if len(tl.Messages) != 3 {
		t.Fatalf("thread since %v", seqs(tl))
	}
	// Mark read clamps to the room's last seq.
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/read", map[string]int64{"seq": 1 << 40}).Expect(t, http.StatusNoContent)
	var one struct {
		Room store.Room `json:"room"`
	}
	a.Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK).JSON(t, &one)
	if one.Room.LastReadSeq != one.Room.LastSeq || one.Room.Unread != 0 {
		t.Fatalf("read state %+v", one.Room)
	}
}

func TestMessageAttachments(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "General", blake)
	other := e.Room(alex, "Other")
	a, b := e.As(alex), e.As(blake)

	mine := a.Upload(rm.Slug, "notes.md", "text/markdown", []byte("# notes"))
	theirs := b.Upload(rm.Slug, "theirs.txt", "text/plain", []byte("blake's"))
	elsewhere := a.Upload(other.Slug, "else.txt", "text/plain", []byte("elsewhere"))
	pending := a.StartUpload(rm.Slug, "pending.txt", "text/plain", 5)

	m := a.Post(rm.Slug, "see attached", map[string]any{"attachments": []string{mine.ID}})
	if len(m.Attachments) != 1 || m.Attachments[0].ID != mine.ID || m.Attachments[0].Filename != "notes.md" {
		t.Fatalf("attachments %+v", m.Attachments)
	}
	// Attachment-only messages are allowed.
	a.Post(rm.Slug, "", map[string]any{"attachments": []string{mine.ID}})
	for name, id := range map[string]string{"someone else's": theirs.ID, "other room": elsewhere.ID, "pending": pending, "missing": "00000000-0000-0000-0000-000000000000", "garbage": "x"} {
		r := a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": "x", "attachments": []string{id}})
		if r.Status != http.StatusBadRequest {
			t.Errorf("%s attachment: %d %s", name, r.Status, r.Body)
		}
	}
	// A failed post leaves no trace: seq and reply counts unchanged.
	var one struct {
		Room store.Room `json:"room"`
	}
	a.Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK).JSON(t, &one)
	if one.Room.LastSeq != 2 {
		t.Fatalf("last_seq %d after failed posts", one.Room.LastSeq)
	}
	// Deleting the message drops its attachments from view.
	a.Do("DELETE", "/api/v1/messages/"+m.ID, nil).Expect(t, http.StatusNoContent)
	var got struct {
		Message store.Message `json:"message"`
	}
	a.Do("GET", "/api/v1/messages/"+m.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if len(got.Message.Attachments) != 0 {
		t.Fatal("deleted message still shows attachments")
	}
	var n int
	_ = e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM message_assets WHERE message_id = $1`, m.ID).Scan(&n)
	if n != 0 {
		t.Fatal("message_assets left behind")
	}
}
