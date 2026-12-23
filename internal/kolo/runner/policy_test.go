package runner

import (
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// A run a task rule woke counts as the owner's only when the server says
// whose change it was (0220): older ones name the team's owner whoever it
// was.
func TestRuleWakeNotFromOwner(t *testing.T) {
	r := &Run{Agent: Agent{Access: AccessFull, Owner: Person{ID: "o", Handle: "alice"}}}
	r.Trigger.Author.ID, r.Trigger.Author.Handle = "o", "alice"
	if !r.FromOwner() {
		t.Fatal("the owner's message is not from the owner")
	}
	r.Trigger.Via = &client.Via{Label: "task status"}
	if r.FromOwner() {
		t.Error("an older server's rule wake counts as the owner's")
	}
	Policy{}.Decide(r)
	if r.access() != AccessWorkspace {
		t.Errorf("access %s, want workspace", r.access())
	}
	r.ActorKnown = true
	if !r.FromOwner() {
		t.Error("the owner's own change does not count as the owner's")
	}
	// From Agora itself: no id, no handle.
	r.Trigger.Author = client.Author{Name: "Agora"}
	if r.FromOwner() {
		t.Error("Agora's own request counts as the owner's")
	}
}
