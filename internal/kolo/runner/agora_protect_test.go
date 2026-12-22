package runner

import (
	"path/filepath"
	"testing"

	"github.com/Kolonnade/Karyatid/confine"
)

// A session's actions file (0035) runs commands in its owner's session
// when called from a room: hosted agents may read it but never write it.
func TestActionsFileWriteProtected(t *testing.T) {
	ws, home := t.TempDir(), t.TempDir()
	m := confine.NewGlobs(confine.DenyPatterns(ws, home, WriteProtected()))
	for _, p := range []string{".agora/actions.json", "repo/.agora/actions.json", "a/b/.agora/new.json"} {
		if !m.Match(filepath.Join(ws, p)) {
			t.Errorf("%s is not write-protected", p)
		}
	}
	if m.Match(filepath.Join(ws, "repo/agora/actions.json")) {
		t.Error("an ordinary agora/ folder is write-protected")
	}
}
