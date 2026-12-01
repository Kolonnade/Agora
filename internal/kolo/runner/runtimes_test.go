package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	for in, want := range map[string]string{
		"2.1.329 (Claude Code)\n": "2.1.329",
		"codex-cli 0.167.2\n":     "0.167.2",
		"1.19.5\n":                "1.19.5",
		"v3.0.1":                  "3.0.1",
		"weird":                   "weird",
	} {
		if got := ParseVersion(in); got != want {
			t.Errorf("ParseVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCodexModels(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "models_cache.json"), []byte(`{"models":[
	  {"slug":"gpt-6-sol","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},
	  {"slug":"hidden","visibility":"hide","supported_reasoning_levels":[{"effort":"secret"}]},
	  {"slug":"gpt-6-luna","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"max"}]}]}`), 0o600)
	m, e := CodexModels(dir)
	if !slices.Equal(m, []string{"gpt-6-sol", "gpt-6-luna"}) || !slices.Equal(e, []string{"low", "high", "max"}) {
		t.Errorf("%q %q", m, e)
	}
	m, _ = CodexModels(t.TempDir())
	if m == nil || len(m) != 0 {
		t.Errorf("missing cache: %q", m)
	}
}

func TestParseOpenCodeModels(t *testing.T) {
	got := ParseOpenCodeModels([]byte("opencode/big-pickle\nlmstudio/qwen/qwen3-coder-30b\n\nINFO something happened\nopenrouter/anthropic/claude-opus-5-5\n"))
	want := []string{"opencode/big-pickle", "lmstudio/qwen/qwen3-coder-30b", "openrouter/anthropic/claude-opus-5-5"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func TestDetector(t *testing.T) {
	bin := t.TempDir()
	home := t.TempDir()
	os.MkdirAll(filepath.Join(home, ".codex"), 0o700)
	os.WriteFile(filepath.Join(home, ".codex", "models_cache.json"), []byte(`{"models":[{"slug":"gpt-x","visibility":"list","supported_reasoning_levels":[{"effort":"low"}]}]}`), 0o600)
	script(t, bin, "claude", `echo "2.1.329 (Claude Code)"`)
	script(t, bin, "codex", `echo "codex-cli 0.167.2"`)
	script(t, bin, "opencode", `if [ "$1" = models ]; then printf 'opencode/a\nlmstudio/b/c\n'; else echo 1.19.5; fi`)
	d := &Detector{Home: home, Env: []string{"PATH=/usr/bin:/bin"}, Bins: map[string]string{
		Claude: filepath.Join(bin, "claude"), Codex: filepath.Join(bin, "codex"), OpenCode: filepath.Join(bin, "opencode")}}
	got := d.Get(context.Background())
	if got[Claude].Version != "2.1.329" || !slices.Contains(got[Claude].Models, "claude-opus-5-5") || !slices.Contains(got[Claude].Efforts, "xhigh") {
		t.Errorf("claude %+v", got[Claude])
	}
	if got[Codex].Version != "0.167.2" || !slices.Equal(got[Codex].Models, []string{"gpt-x"}) {
		t.Errorf("codex %+v", got[Codex])
	}
	if got[OpenCode].Version != "1.19.5" || !slices.Equal(got[OpenCode].Models, []string{"opencode/a", "lmstudio/b/c"}) {
		t.Errorf("opencode %+v", got[OpenCode])
	}
	if !slices.Equal(Names(got), AllRuntimes) {
		t.Errorf("names %q", Names(got))
	}
	d2 := &Detector{Only: []string{Codex}, Home: home, Bins: d.Bins, Env: d.Env}
	if n := Names(d2.Get(context.Background())); !slices.Equal(n, []string{Codex}) {
		t.Errorf("only codex: %q", n)
	}
}

// A runner started as a service has a short PATH; a CLI its installer put in
// ~/.opencode/bin (or similar) is still found there.
func TestDetectorFindsInstallDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", "/usr/bin:/bin")
	dir := filepath.Join(home, ".opencode", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "opencode")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &Detector{Home: home}
	if got := d.Bin(OpenCode); got != bin {
		t.Errorf("Bin(opencode) = %q, want %q", got, bin)
	}
	if err := os.Chmod(bin, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := d.Bin(OpenCode); got != "" {
		t.Errorf("a file that isn't executable was found: %q", got)
	}
}

// A CLI that is still installed but doesn't answer --version (a busy or
// waking computer) keeps its last detection; a CLI that is gone is
// dropped (0133).
func TestDetectorKeepsRuntimeThatDidNotAnswer(t *testing.T) {
	bin := t.TempDir()
	home := t.TempDir()
	script(t, bin, "claude", `echo "2.1.329 (Claude Code)"`)
	script(t, bin, "codex", `echo "codex-cli 0.167.2"`)
	var logged []string
	d := &Detector{Home: home, Env: []string{"PATH=/usr/bin:/bin"}, Only: []string{Claude, Codex}, TTL: time.Nanosecond,
		Bins: map[string]string{Claude: filepath.Join(bin, "claude"), Codex: filepath.Join(bin, "codex")},
		Logf: func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }}
	if n := Names(d.Get(context.Background())); !slices.Equal(n, []string{Claude, Codex}) {
		t.Fatalf("first: %q", n)
	}
	script(t, bin, "codex", `exit 1`)
	os.Remove(filepath.Join(bin, "claude"))
	got := d.Get(context.Background())
	if _, ok := got[Claude]; ok {
		t.Error("claude is gone but still reported")
	}
	if got[Codex].Version != "0.167.2" {
		t.Errorf("codex dropped: %+v", got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "codex --version didn't answer") {
		t.Errorf("logged %q", logged)
	}
}
