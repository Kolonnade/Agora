package channel

import (
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestMain drops this run's test database (used by the session tests
// against a real Agora) when the tests finish.
func TestMain(m *testing.M) { tu.Main(m) }
