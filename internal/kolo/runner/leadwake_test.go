package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
)

// leadWake is a lead's queue wake (0153, 0177): no task, no thread, its
// request the board.
func leadWake(runID, board string) *Run {
	r := sampleRun()
	r.ID, r.Reason, r.ThreadID, r.Context = runID, "queue", nil, nil
	o := r.Agent.Owner
	r.Trigger = client.Message{Author: client.Author{Handle: o.Handle, Name: o.Name, Kind: "person"}, Via: &client.Via{Label: "task status"}, Body: board}
	return r
}

// A lead's queue wake starts a fresh session every time, with the board
// in its prompt (0177), and leaves the lead's room session alone.
func TestRunnerLeadWakeFresh(t *testing.T) {
	s := newSetup(t, cli.Claude, `n=$(cat "$(dirname "$0")/n" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$(dirname "$0")/n"
echo '{"type":"result","is_error":false,"result":"NO_REPLY","session_id":"sess-'$n'"}'`)
	args := func() string {
		b, _ := os.ReadFile(s.argsF)
		return string(b)
	}
	resumed := func() string {
		if _, after, ok := strings.Cut(args(), "--resume\n"); ok {
			id, _, _ := strings.Cut(after, "\n")
			return id
		}
		return ""
	}
	// The lead talks in the room: its room session.
	s.runOne(t, sampleRun())
	board := func(why string) string {
		return "**What woke you:**\n- " + why + "\n\n**The board** (the team's work as it is now):\n\nCoders:\n- dennis: running, 2 ready\n- james: queue empty\n\n" +
			"**Free coders:** james.\n\nUnfinished tasks: 3 (unassigned 1); done 4, cancelled 0.\n\nBlocked (their people were notified; don't wait on them):\n" +
			"- **#0012 Upload retries** (`aaaa1111`), dennis: Needs the staging key.\n\nOpen, unassigned:\n- **#0013 Export** (`bbbb2222`), unassigned, waits on aaaa1111"
	}
	for i, why := range []string{`Task "#0012 Upload retries" (aaaa1111) is blocked.`, `New task "#0013 Export" (bbbb2222) arrived, unassigned.`} {
		fin := s.runOne(t, leadWake("lead-"+string(rune('1'+i)), board(why)))
		if got := resumed(); got != "" {
			t.Fatalf("lead wake %d resumed %q, want a fresh session", i+1, got)
		}
		if u, _ := fin["usage"].(map[string]any); u["fresh"] != true || u["fresh_reason"] != FreshLeadWake {
			t.Fatalf("lead wake %d: usage %v", i+1, fin["usage"])
		}
		a := args()
		for _, want := range []string{"## Your team's board: you are this team's lead", "This is a fresh session", why,
			"- dennis: running, 2 ready", "**Free coders:** james.", "Needs the staging key.", "waits on aaaa1111", "woken only for exceptions"} {
			if !strings.Contains(a, want) {
				t.Fatalf("lead wake %d's prompt lacks %q:\n%s", i+1, want, a)
			}
		}
		if strings.Contains(a, "Messages you have not seen yet") || strings.Contains(a, "New messages since your last turn") {
			t.Fatalf("lead wake %d's prompt reads as a resumed session:\n%s", i+1, a)
		}
	}
	// The room session was kept apart: the lead's next message resumes it.
	r := sampleRun()
	r.ID = "run-2"
	s.runOne(t, r)
	if got := resumed(); got != "sess-1" {
		t.Fatalf("the lead's room conversation resumed %q, want its room session sess-1", got)
	}
	st, _ := LoadState(filepath.Join(s.dir, "state.json"))
	if room, _ := st.Get("ag1", "r1", cli.Claude); room.Turns != 2 {
		t.Fatalf("room session %+v", room)
	}
}
