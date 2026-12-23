package store

import (
	"strings"
	"testing"
)

// A search is bounded in length and words, however they are joined (0222).
func TestSearchLimits(t *testing.T) {
	for name, q := range map[string]string{
		"characters": strings.Repeat("x", MaxSearchText+1),
		"words":      strings.Repeat("ab ", MaxSearchWords+1),
		"OR":         strings.Repeat("ab OR ", MaxSearchWords) + "ab",
		"one token":  strings.Repeat("ab.", MaxSearchWords+1),
		"a phrase":   `"` + strings.Repeat("ab ", MaxSearchWords+1) + `"`,
	} {
		if _, err := ParseSearch(q); !IsBadSearch(err) {
			t.Errorf("%s: err %v, want a bad search", name, err)
		}
	}
	if q, err := ParseSearch(strings.Repeat("ab ", MaxSearchWords) + "from:@alice in:#core"); err != nil || q.From != "alice" {
		t.Errorf("%+v %v", q, err)
	}
}
