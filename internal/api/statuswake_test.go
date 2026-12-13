package api_test

import (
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
