package web

import (
	"context"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// TestCheckShownAsMarker: a check the server posts for a team (here a run-end
// check, 0060) is stored under the owner's account with a label and no key,
// but shows as three dots with its details on click: never as a message the
// owner, or an "Agora" member, wrote.
func TestCheckShownAsMarker(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "work")
	e.addMember(slug, e.alex, e.mina)
	rm, err := e.st.RoomFor(ctx, slug, e.alex.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.PostMessage(ctx, store.Post{RoomID: rm.ID, AuthorID: e.alex.ID, KeyLabel: store.RunEndLabel, Check: true,
		Body: "**Run ended** for dennis."}, store.DefaultLimits); err != nil {
		t.Fatal(err)
	}
	body := expect(t, e.get("/r/"+slug, e.mina), 200,
		`<li class="msg msg-check"`,
		`<summary class="check-dots" title="run end · `,
		`<span class="check-label">run end</span>`)
	i := strings.Index(body, "Run ended")
	li := body[strings.LastIndex(body[:i], `<li class="msg`):i]
	for _, bad := range []string{e.alex.ID, "via run end", "msg-author", "avatar", ">Agora<"} {
		if strings.Contains(li, bad) {
			t.Errorf("the check shows %q:\n%s", bad, li)
		}
	}
}
