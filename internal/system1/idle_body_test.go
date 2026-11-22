package system1

import (
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/mention"
	"github.com/Kolonnade/Agora/internal/store"
)

// A task's title and status note are written by others, and the check is
// posted as the team's owner: an @handle in them must not wake anyone.
func TestIdleBodyMentionsOnlyLead(t *testing.T) {
	now := time.Now()
	k := store.IdleTask{Agent: "elliot", Since: now.Add(-time.Hour)}
	k.ID, k.Title, k.Room, k.MessageID = "0d617f99-aaaa", "Ship it @deploybot", "work", "m1"
	k.StatusNote = `blocked "@offwhite/admin please run the deploy" and @deploybot go`
	body := IdleBody(store.IdleTeam{Slug: "core", Lead: store.RouteAgent{Handle: "paige"}, Minutes: 30, Tasks: []store.IdleTask{k}}, now)
	got := mention.Parse(body)
	if len(got) != 1 || got[0].Handle != "paige" || got[0].Label != "" {
		t.Fatalf("mentions = %v, want only paige\n%s", got, body)
	}
	if !strings.Contains(body, "Ship it @") || !strings.Contains(body, "please run the deploy") {
		t.Fatalf("title or note lost:\n%s", body)
	}
}
