package runner

import (
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestMain drops this run's test database (used by the tests against a
// real Agora) when the tests finish.
func TestMain(m *testing.M) {
	fetchForWorktree = false // no test fetches from a real remote
	tu.Main(m)
}
