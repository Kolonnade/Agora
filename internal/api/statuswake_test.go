package api_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/store"
)

// TestQueueBodyGroupsIssues: the lead's queue (0153) tells it to combine
// related issues into one task, named in order, and, since Agora doesn't
// model issue relations, to read their ## Relation blocks first (0163).
func TestQueueBodyGroupsIssues(t *testing.T) {
	body := api.QueueBody(store.LeadQueue{Free: []string{"elliot"}}, "Task \"Export\" is now done.")
	for _, want := range []string{"**Free coders:** elliot.", "Combine related issues", "\"#0012 #0013 …\"", "\"Issues, in order:\"",
		"run in parallel", "session's context", "## Relation block", "NO_REPLY"} {
		if !strings.Contains(body, want) {
			t.Errorf("queue body lacks %q:\n%s", want, body)
		}
	}
}

// The lead's board is bounded (0177): a large project lists at most 60
// unfinished tasks, the most urgent groups first, the rest counted; long
// titles and status notes are cut; the reasons stay as given.
func TestQueueBodyCapped(t *testing.T) {
	long := strings.Repeat("word ", 200)
	q := store.LeadQueue{Unassigned: 150, Done: 40, Stalled: map[string]bool{}}
	for i := range 200 {
		st, note := "open", long
		switch {
		case i < 3:
			st = "blocked"
		case i%2 == 0:
			st = "needs_review"
		}
		q.Tasks = append(q.Tasks, store.Task{ID: fmt.Sprintf("%08d-0000-0000-0000-000000000000", i), Title: fmt.Sprintf("#%04d %s", i, long), Status: st,
			StatusNote: note, WaitsOn: []string{"abcdef01-0000-0000-0000-000000000000"}})
	}
	for i := range 40 {
		q.Coders = append(q.Coders, store.CoderQueue{Handle: fmt.Sprintf("coder%02d", i), Worked: true, Ready: 3})
	}
	body := api.QueueBody(q, "Task \"#0001\" (00000001) is blocked.\nNew task \"#0200\" (00000200) arrived, unassigned.")
	lines := 0
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "- **#") {
			lines++
			if n := len([]rune(l)); n > 450 {
				t.Errorf("a task line has %d runes: %s", n, l)
			}
		}
	}
	if lines != 60 {
		t.Errorf("%d tasks listed, want 60", lines)
	}
	for _, want := range []string{"- Task \"#0001\" (00000001) is blocked.", "- New task \"#0200\"", "Blocked (", "- **#0000", "Unfinished tasks: 200 (unassigned 150); done 40",
		"more (list_tasks with the team and status needs_review)", "…"} {
		if !strings.Contains(body, want) {
			t.Errorf("board lacks %q", want)
		}
	}
	if len(body) > 32000 {
		t.Errorf("board is %d bytes", len(body))
	}
	t.Logf("a 200-task board: %d bytes, %d tasks listed", len(body), lines)
}
