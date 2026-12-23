package belfry

import (
	"runtime"
	"strings"
	"testing"
)

func TestCandidates(t *testing.T) {
	t.Setenv("HOME", "/h")
	t.Setenv("BELFRY_SOCKET", "/s/belfry.sock")
	got := Candidates()
	want := "/h/.local/share/belfry/instances/prod/data/run/belfry.sock"
	if runtime.GOOS == "darwin" {
		want = "/h/Library/Application Support/co.sstools.Belfry/run/belfry.sock"
	}
	if len(got) < 3 || got[0] != "/s/belfry.sock" || got[1] != want || !strings.Contains(got[len(got)-1], "beta") {
		t.Errorf("%q", got)
	}
}
