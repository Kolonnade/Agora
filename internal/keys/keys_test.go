package keys

import (
	"bytes"
	"strings"
	"testing"
)

func TestNewAndCheck(t *testing.T) {
	s, h, hint, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, Prefix) || len(s) != len(Prefix)+43 {
		t.Fatalf("bad secret shape %q", s)
	}
	if !strings.HasPrefix(hint, Prefix) || strings.Contains(hint, s[10:]) {
		t.Fatalf("hint leaks or is wrong: %q", hint)
	}
	got, err := Check(s)
	if err != nil || !bytes.Equal(got, h) {
		t.Fatalf("Check: %v", err)
	}
	s2, _, _, _ := New()
	if s2 == s {
		t.Fatal("two keys alike")
	}
	for _, bad := range []string{"", "agora_", "agora_short", "Bearer " + s, s + "x", strings.Replace(s, "agora_", "other_", 1)} {
		if _, err := Check(bad); err == nil {
			t.Errorf("Check(%q) accepted", bad)
		}
	}
}

func TestValidLabel(t *testing.T) {
	for _, ok := range []string{"a", "fizz-mini", "bot2", "a1"} {
		if !ValidLabel(ok) {
			t.Errorf("%q rejected", ok)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "Fizz", "a_b", "a/b", strings.Repeat("a", 33)} {
		if ValidLabel(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
