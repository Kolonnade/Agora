package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A verify script may name a timeout over the broker's 10m (Agora's own
// says 15m); other scripts may not (0056).
func TestVerifyTimeoutLimit(t *testing.T) {
	for _, c := range []struct {
		name, timeout string
		ok            bool
	}{{"verify", "15m", true}, {"verify", "1h", true}, {"verify", "2h", false}, {"logs", "15m", false}, {"logs", "5m", true}} {
		root, _ := filepath.EvalSymlinks(t.TempDir())
		os.MkdirAll(filepath.Join(root, ".agora"), 0o700)
		os.MkdirAll(filepath.Join(root, "scripts"), 0o700)
		os.WriteFile(filepath.Join(root, ".agora", "config.json"), []byte(`{"scripts":{"`+c.name+`":{"run":"scripts/s.sh","timeout":"`+c.timeout+`"}}}`), 0o600)
		os.WriteFile(filepath.Join(root, "scripts", "s.sh"), []byte("#!/bin/sh\n"), 0o700)
		_, err := ReadRepo(root)
		if (err == nil) != c.ok {
			t.Errorf("%s timeout %s: %v", c.name, c.timeout, err)
		}
		if err != nil && !strings.Contains(err.Error(), "timeout") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// Agora's own .agora/config.json is valid.
	abs, _ := filepath.Abs(filepath.Join("..", "..", ".."))
	abs, _ = filepath.EvalSymlinks(abs)
	if _, err := ReadRepo(abs); err != nil {
		t.Errorf("Agora's .agora/config.json: %v", err)
	}
}

func TestFailureLines(t *testing.T) {
	out := "ok  pkg/a\n--- FAIL: TestX (0.1s)\n    x_test.go:3: boom\nFAIL\tpkg/b\n(verify exited with 1)\n"
	got := failureLines(out)
	if len(got) != 3 || got[0] != "--- FAIL: TestX (0.1s)" {
		t.Errorf("%q", got)
	}
}
