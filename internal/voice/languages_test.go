package voice

import "testing"

func TestName(t *testing.T) {
	if n, e := Name("ko"); n != "한국어" || e != "Korean" {
		t.Fatalf("ko = %q %q", n, e)
	}
	if n, e := Name("th"); n != "TH" || e != "TH" {
		t.Fatalf("th = %q %q", n, e)
	}
	seen := map[string]bool{}
	for _, l := range Languages {
		if len(l.Code) != 2 || seen[l.Code] || l.Native == "" || l.English == "" {
			t.Fatalf("bad language %+v", l)
		}
		seen[l.Code] = true
	}
}
