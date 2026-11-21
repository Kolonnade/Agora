package api_test

import (
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// During `kolo runner reload` two workers of one runner claim with the same
// key: the old one finishing its runs, the new one taking new ones. An
// agent busy on the old worker is not handed to the new one until its run
// ends (issue 0040).
func TestAgentBusyOnOneWorkerIsNotClaimedByAnother(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	studio := e.Room(brennan, "Studio")
	lab := e.Room(brennan, "Lab")
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "runtime": "claude"})
	createAgent(t, b, map[string]any{"handle": "fizz", "runtime": "claude"})
	for _, rm := range []string{studio.Slug, lab.Slug} {
		for _, h := range []string{"elliot", "fizz"} {
			b.Do("POST", "/api/v1/rooms/"+rm+"/members", map[string]string{"member": h}).Expect(t, http.StatusOK)
		}
	}
	_, secret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	oldWorker, newWorker := e.Bearer(secret), e.Bearer(secret)

	b.Post(studio.Slug, "@elliot first")
	running := claim(t, oldWorker)
	if running == nil || running.Run.Agent.Handle != "elliot" {
		t.Fatalf("old worker claimed %+v", running)
	}
	// Elliot is mentioned again elsewhere while busy on the old worker, and
	// Fizz too: the new worker gets Fizz, not a second Elliot.
	b.Post(lab.Slug, "@elliot second")
	b.Post(lab.Slug, "@fizz hello")
	c := claim(t, newWorker)
	if c == nil || c.Run.Agent.Handle != "fizz" {
		t.Fatalf("new worker claimed %+v", c)
	}
	if again := claim(t, newWorker); again != nil {
		t.Fatalf("claimed %s while it was running on the old worker", again.Run.Agent.Handle)
	}
	// The old worker finishes; now the new one takes Elliot's next run.
	oldWorker.Do("POST", "/api/v1/runner/runs/"+running.Run.ID+"/finish", map[string]any{"status": "done"}).Expect(t, http.StatusOK)
	next := claim(t, newWorker)
	if next == nil || next.Run.Agent.Handle != "elliot" || next.Run.ID == running.Run.ID {
		t.Fatalf("after the old run finished, claimed %+v", next)
	}
}
