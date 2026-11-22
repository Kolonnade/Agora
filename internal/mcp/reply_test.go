package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// check_messages lists what is waiting without marking it read; reply
// answers in the item's thread and acknowledges it (0058).
func TestCheckMessagesAndReply(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex := e.Member("alex")
	rm := e.Room(alex, "Lab")
	_, secret := e.AgentKey(alex, "mini")
	cs := connect(t, e, secret)
	a := e.As(alex)

	root := a.Post(rm.Slug, "Plan for today")
	ask := a.Post(rm.Slug, "@alex/mini   can you check\n\nthe failing build?", map[string]any{"thread_id": root.ID})
	top := a.Post(rm.Slug, "@alex/mini one more, at the top")

	type item struct {
		InboxID   int64  `json:"inbox_id"`
		Reason    string `json:"reason"`
		Room      string `json:"room"`
		MessageID string `json:"message_id"`
		ThreadID  string `json:"thread_id"`
		From      string `json:"from"`
		Excerpt   string `json:"excerpt"`
	}
	check := func() []item {
		t.Helper()
		var out struct {
			Items []item `json:"items"`
			Count int    `json:"count"`
		}
		if err := json.Unmarshal([]byte(ok(t, call(t, cs, "check_messages", map[string]any{}))), &out); err != nil {
			t.Fatal(err)
		}
		if out.Count != len(out.Items) {
			t.Fatalf("count %d, %d items", out.Count, len(out.Items))
		}
		return out.Items
	}
	items := check()
	if len(items) != 2 {
		t.Fatalf("items %+v", items)
	}
	first := items[0]
	if first.Reason != "mention" || first.Room != rm.Slug || first.MessageID != ask.ID || first.ThreadID != root.ID ||
		first.From != "@alex" || first.Excerpt != "@alex/mini can you check the failing build?" {
		t.Fatalf("first item %+v", first)
	}
	if items[1].MessageID != top.ID || items[1].ThreadID != top.ID {
		t.Fatalf("second item %+v", items[1])
	}
	// Nothing was marked read.
	if again := check(); len(again) != 2 {
		t.Fatalf("check_messages acknowledged items: %+v", again)
	}

	// reply by inbox_id: in the thread, then acknowledged.
	var res struct {
		Message  store.Message `json:"message"`
		ThreadID string        `json:"thread_id"`
		Acked    []int64       `json:"acked"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "reply", map[string]any{"inbox_id": first.InboxID, "body": "On it: the build fails in TestFoo."}))), &res)
	if res.Message.ThreadID == nil || *res.Message.ThreadID != root.ID || res.Message.Via == nil || res.Message.Via.Label != "mini" ||
		len(res.Acked) != 1 || res.Acked[0] != first.InboxID {
		t.Fatalf("reply %+v", res)
	}
	if left := check(); len(left) != 1 || left[0].MessageID != top.ID {
		t.Fatalf("after reply %+v", left)
	}
	// The same item again: it is not waiting any more.
	r := call(t, cs, "reply", map[string]any{"inbox_id": first.InboxID, "body": "twice"})
	if !r.IsError || !strings.Contains(text(r, 0), "not waiting") {
		t.Fatalf("second reply: %s", text(r, 0))
	}

	// reply by message_id: a top-level message starts its own thread, and
	// its inbox item is acknowledged too.
	res = struct {
		Message  store.Message `json:"message"`
		ThreadID string        `json:"thread_id"`
		Acked    []int64       `json:"acked"`
	}{}
	json.Unmarshal([]byte(ok(t, call(t, cs, "reply", map[string]any{"message_id": top.ID, "body": "Done."}))), &res)
	if res.Message.ThreadID == nil || *res.Message.ThreadID != top.ID || len(res.Acked) != 1 {
		t.Fatalf("reply by message %+v", res)
	}
	if left := check(); len(left) != 0 {
		t.Fatalf("left %+v", left)
	}

	// One of inbox_id and message_id, and a body.
	for _, args := range []map[string]any{{"body": "x"}, {"inbox_id": 1, "message_id": top.ID, "body": "x"}, {"message_id": top.ID}} {
		if r := call(t, cs, "reply", args); !r.IsError {
			t.Errorf("reply %v: no error", args)
		}
	}
}
