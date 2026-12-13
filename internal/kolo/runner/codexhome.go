package runner

import (
	"os"
	"path/filepath"
	"slices"
	"time"
)

// codexSkip are the files of the user's CODEX_HOME that agent runs do not
// see: the user's own global instructions (e.g. terminal-specific rules),
// which are not the agent's.
var codexSkip = []string{"AGENTS.md", "AGENTS.override.md"}

// linkCodexHome keeps dir as a mirror of the user's CODEX_HOME made of
// symlinks to everything in it but codexSkip, so Codex keeps its login,
// settings, sessions and caches while skipping the global AGENTS.md. It
// returns dir. Runs always use the mirror, even when real does not exist,
// because each run's Codex profile is written there (0165): never in the
// user's own CODEX_HOME.
func linkCodexHome(real, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	ents, _ := os.ReadDir(real)
	sweepCodexProfiles(dir)
	want := map[string]bool{}
	for _, e := range ents {
		n := e.Name()
		if slices.Contains(codexSkip, n) {
			continue
		}
		want[n] = true
		link, target := filepath.Join(dir, n), filepath.Join(real, n)
		if cur, err := os.Readlink(link); err == nil && cur == target {
			continue
		}
		if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink == 0 {
			// Codex replaced a link with a file (an atomic rewrite, e.g. a
			// refreshed auth.json): copy it back to the user's home.
			syncBack(link, target)
		}
		os.RemoveAll(link)
		if err := os.Symlink(target, link); err != nil {
			return "", err
		}
	}
	// Drop links to entries that are gone, and any skipped file.
	cur, _ := os.ReadDir(dir)
	for _, e := range cur {
		if !want[e.Name()] && e.Type()&os.ModeSymlink != 0 || slices.Contains(codexSkip, e.Name()) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return dir, nil
}

// sweepCodexProfiles removes run profiles a crashed runner left behind;
// a live run's profile is at most a day old (runs time out long before).
func sweepCodexProfiles(dir string) {
	old, _ := filepath.Glob(filepath.Join(dir, "kolo-run-*.config.toml"))
	for _, p := range old {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > 24*time.Hour {
			os.Remove(p)
		}
	}
}

// syncBack copies a regular file Codex wrote into the mirror over the
// user's original, if it is newer, atomically.
func syncBack(from, to string) {
	fi, err := os.Stat(from)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	if ti, err := os.Stat(to); err == nil && !fi.ModTime().After(ti.ModTime()) {
		return
	}
	b, err := os.ReadFile(from)
	if err != nil {
		return
	}
	tmp := to + ".agora-runner.tmp"
	if os.WriteFile(tmp, b, fi.Mode().Perm()) == nil {
		os.Rename(tmp, to)
	}
}

// relinkCodexHome repairs the mirror after a run (see linkCodexHome).
func relinkCodexHome(real, dir string) {
	if dir != real {
		_, _ = linkCodexHome(real, dir)
	}
}
