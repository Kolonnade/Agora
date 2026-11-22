package stream_test

// The notifications feed over the stream (issue 0030): a page showing a
// room's chat reports the room with its presence, and gets no entries for
// it; every page of the person hears feed.updated and feed.read live.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func (c *conn) presenceIn(room string) {
	c.t.Helper()
	b, _ := json.Marshal(map[string]any{"type": "presence", "visible": true, "room": room})
	if err := c.c.Write(context.Background(), websocket.MessageText, b); err != nil {
		c.t.Fatal(err)
	}
}

type feedEv struct {
	ID     int64  `json:"id"`
	Room   string `json:"room"`
	RoomID string `json:"room_id"`
	New    bool   `json:"new"`
	Count  int    `json:"count"`
	Sender string `json:"sender"`
	Unread int    `json:"unread"`
}

func TestFeedLive(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Studio", blake)
	other := e.Room(alex, "Other", blake)
	a, b := e.As(alex), e.As(blake)

	// Two of blake's pages: one shows #studio's chat, the other a
	// settings page.
	room, _ := dial(t, e, b, "")
	room.presenceIn(rm.ID)
	desk, _ := dial(t, e, b, "")
	desk.presence(true)
	viewingRoom := func() bool {
		var n int
		_ = e.Pool.QueryRow(context.Background(), `SELECT count(*) FROM presence WHERE member_id = $1 AND room_id = $2`, blake.ID, rm.ID).Scan(&n)
		return n == 1
	}
	tu.Eventually(t, 3*time.Second, "the room page reports its room", viewingRoom)

	a.Post(rm.Slug, "seen in the room")
	desk.until("message.created")
	desk.quiet(300 * time.Millisecond)

	// A message in a room no page shows: every page hears feed.updated.
	a.Post(other.Slug, "elsewhere")
	for _, c := range []*conn{room, desk} {
		evs := c.until("feed.updated")
		var d feedEv
		_ = json.Unmarshal(evs[len(evs)-1].Data, &d)
		if !d.New || d.Room != other.Slug || d.RoomID != other.ID || d.Count != 1 || d.Unread != 1 || d.Sender != "Alex" {
			t.Fatalf("feed.updated %+v", d)
		}
	}
	a.Post(other.Slug, "again")
	evs := desk.until("feed.updated")
	var d feedEv
	_ = json.Unmarshal(evs[len(evs)-1].Data, &d)
	if d.New || d.Count != 2 || d.Unread != 1 {
		t.Fatalf("second message: %+v", d)
	}

	// Read on one device: the others hear feed.read with the new count.
	b.Do("POST", "/api/v1/rooms/"+other.Slug+"/read", map[string]any{"seq": 1 << 30}).Expect(t, http.StatusNoContent)
	for _, c := range []*conn{room, desk} {
		evs := c.until("feed.read")
		var r struct {
			RoomID string  `json:"room_id"`
			IDs    []int64 `json:"ids"`
			Unread int     `json:"unread"`
		}
		_ = json.Unmarshal(evs[len(evs)-1].Data, &r)
		if r.RoomID != other.ID || len(r.IDs) != 1 || r.Unread != 0 {
			t.Fatalf("feed.read %+v", r)
		}
	}

	// Leaving the room's chat (closing that page): its messages make
	// entries again.
	room.c.Close(websocket.StatusNormalClosure, "")
	tu.Eventually(t, 3*time.Second, "the room page is gone", func() bool { return !viewingRoom() })
	a.Post(rm.Slug, "now you're away from it")
	evs = desk.until("feed.updated")
	_ = json.Unmarshal(evs[len(evs)-1].Data, &d)
	if !d.New || d.Room != rm.Slug {
		t.Fatalf("after leaving the room's page: %+v", d)
	}
}
