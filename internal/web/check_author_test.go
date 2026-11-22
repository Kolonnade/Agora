package web

import (
	"context"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// TestCheckShownAsAgora: a notice the server posts for a team (here a run-end
// check, 0060) is stored under the owner's account with a label and no key,
// but must show as from Agora, never as something the owner wrote.
func TestCheckShownAsAgora(t *testing.T) {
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
		`<span class="msg-author">Agora</span><span class="via via-check" title="Posted automatically by Agora">run end</span>`)
	i := strings.Index(body, "Run ended")
	li := body[strings.LastIndex(body[:i], `<li class="msg`):i]
	if strings.Contains(li, e.alex.ID) || strings.Contains(li, "via run end") {
		t.Errorf("the check is shown as the owner's:\n%s", li)
	}
}
