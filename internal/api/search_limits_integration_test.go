package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// 0222: the search limits answer 400 with the reason, with and without an
// account.
func TestSearchTooLong(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alice := e.Member("alice")
	e.Room(alice, "Studio")
	q := "?q=" + strings.Repeat("ab+", store.MaxSearchWords+1)
	for path, c := range map[string]*tu.Client{"/api/v1/search": e.As(alice), "/api/v1/public/search": e.Anon()} {
		if r := c.Do("GET", path+q, nil).Expect(t, http.StatusBadRequest); !strings.Contains(string(r.Body), "at most 32 words") {
			t.Errorf("%s: %s", path, r.Body)
		}
		c.Do("GET", path+"?q=ab+cd", nil).Expect(t, http.StatusOK)
	}
}
