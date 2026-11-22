package store

import "testing"

// Slugs drop accents, not letters, so in:cafe-talk finds "Café Talk"
// (0070); operator values may be quoted.
func TestSlugifyAndQuotedOperators(t *testing.T) {
	for in, want := range map[string]string{
		"Café Talk": "cafe-talk", "Über Ops": "uber-ops", "Networking": "networking", "  a -- b ": "a-b", "日本": "",
	} {
		if got := slugify(in, 40); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
	q, err := ParseSearch(`deploy in:"cafe talk" from:"@ana" "a phrase"`)
	if err != nil || q.Room != "cafe talk" || q.From != "ana" || q.Text != `deploy "a phrase"` {
		t.Errorf("quoted: %+v %v", q, err)
	}
}
