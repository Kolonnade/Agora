package web

import (
	"strings"
	"testing"
)

// The room header's member count carries the members, shown over the room
// on hover or focus (0083): people with the owner marked and the viewer as
// "(you)", and a link to manage them.
func TestRoomHeaderListsMembers(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)
	body := expect(t, e.get("/r/"+slug, e.alex), 200, `data-members-peek`, `aria-label="Members of #studio"`, "People · 2", `href="/r/studio/settings#s-members">Manage members</a>`)
	list := body[strings.Index(body, `class="members-peek-list"`):]
	list = list[:strings.Index(list, "Manage members")]
	for _, want := range []string{"@" + e.alex.Handle, "@" + e.mina.Handle, "(you)", `<span class="pill">owner</span>`} {
		if !strings.Contains(list, want) {
			t.Errorf("member list lacks %q: %s", want, clip(list))
		}
	}
	if strings.Count(list, "(you)") != 1 || strings.Count(list, ">owner<") != 1 {
		t.Errorf("you or owner marked more than once: %s", clip(list))
	}
}
