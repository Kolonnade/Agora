package shortid

import (
	"crypto/rand"
	"strings"
	"testing"
)

func randomUUID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return formatUUID(b)
}

func TestRoundTrip(t *testing.T) {
	fixed := []string{
		"00000000-0000-0000-0000-000000000000",
		"00000000-0000-0000-0000-000000000001",
		"ffffffff-ffff-ffff-ffff-ffffffffffff",
		"0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a01",
	}
	for i := 0; i < 2000; i++ {
		fixed = append(fixed, randomUUID(t))
	}
	for _, u := range fixed {
		s := Encode(u)
		if len(s) != Len {
			t.Fatalf("%s: %q is %d chars", u, s, len(s))
		}
		for _, c := range s {
			if !strings.ContainsRune(Alphabet, c) {
				t.Fatalf("%s: %q has %q", u, s, c)
			}
		}
		back, ok := Decode(s)
		if !ok || back != u {
			t.Fatalf("%s -> %s -> %s %v", u, s, back, ok)
		}
		if up := Encode(strings.ToUpper(u)); up != s {
			t.Fatalf("upper case encodes differently: %s %s", up, s)
		}
		if id, wasUUID, ok := Resolve(s); !ok || wasUUID || id != u {
			t.Fatalf("Resolve(short) %s %v %v", id, wasUUID, ok)
		}
		if id, wasUUID, ok := Resolve(u); !ok || !wasUUID || id != u {
			t.Fatalf("Resolve(uuid) %s %v %v", id, wasUUID, ok)
		}
	}
	if got := Encode("00000000-0000-0000-0000-000000000000"); got != strings.Repeat("1", Len) {
		t.Fatalf("zero: %s", got)
	}
	if got := Encode("00000000-0000-0000-0000-000000000001"); got != strings.Repeat("1", Len-1)+"2" {
		t.Fatalf("one: %s", got)
	}
	// 32 hex digits without dashes are the same UUID.
	u := "0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a01"
	if Encode(strings.ReplaceAll(u, "-", "")) != Encode(u) {
		t.Fatal("undashed UUID")
	}
}

// Order is kept: a larger UUID has a larger short id, since the width is
// fixed and the alphabet is in ASCII order.
func TestOrder(t *testing.T) {
	a, b := Encode("00000000-0000-0000-0000-0000000000ff"), Encode("00000000-0000-0000-0000-000000000100")
	if !(a < b) {
		t.Fatalf("%s !< %s", a, b)
	}
}

func TestInvalid(t *testing.T) {
	for _, s := range []string{
		"", "abc", "new", strings.Repeat("1", Len-1), strings.Repeat("1", Len+1),
		"0" + strings.Repeat("1", Len-1), // 0 is not in the alphabet
		"O" + strings.Repeat("1", Len-1),
		"I" + strings.Repeat("1", Len-1),
		"l" + strings.Repeat("1", Len-1),
		"-" + strings.Repeat("1", Len-1),
		strings.Repeat("z", Len), // more than 128 bits
		"0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a01",
	} {
		if id, ok := Decode(s); ok {
			t.Errorf("Decode(%q) = %s", s, id)
		}
	}
	for _, s := range []string{"", "new", "0b6f3c1e-6a43-4c55-9a43-7b1f0f1f9a0", "0b6f3c1e_6a43-4c55-9a43-7b1f0f1f9a01", "zb6f3c1e-6a43-4c55-9a43-7b1f0f1f9a01"} {
		if got := Encode(s); got != "" {
			t.Errorf("Encode(%q) = %s", s, got)
		}
		if _, _, ok := Resolve(s); ok {
			t.Errorf("Resolve(%q) ok", s)
		}
	}
	if Of("not-a-uuid") != "not-a-uuid" {
		t.Error("Of keeps a non-UUID")
	}
	// The largest 22-char value that fits in 128 bits decodes; one more
	// does not.
	max := Encode("ffffffff-ffff-ffff-ffff-ffffffffffff")
	if _, ok := Decode(max); !ok {
		t.Fatal("max")
	}
	b := []byte(max)
	for i := len(b) - 1; i >= 0; i-- {
		j := strings.IndexByte(Alphabet, b[i])
		if j < len(Alphabet)-1 {
			b[i] = Alphabet[j+1]
			break
		}
		b[i] = Alphabet[0]
	}
	if id, ok := Decode(string(b)); ok {
		t.Fatalf("max+1 decodes to %s", id)
	}
}
