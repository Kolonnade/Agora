package config

import (
	"os"
	"path/filepath"
	"strings"
)

// The runner usually runs as a launchd or systemd service, whose PATH is
// short and never reads the person's shell profile, so a CLI an installer
// put on the shell's PATH (OpenCode's ~/.opencode/bin, an nvm Node, …) is
// not found. kolo saves the folders on the PATH of the terminal it is run
// from, and the runner adds them to its own PATH each time it starts a
// worker (0066).

// shellPathFile holds the saved folders, one per line.
const shellPathFile = "shell-path"

// ShellPathDirs keeps the folders of a PATH value worth giving the runner:
// absolute, existing directories, not temporary folders (a session's own
// bin directories), and not writable by everyone (anyone could put a
// program there), in order and without repeats.
func ShellPathDirs(path string) []string {
	tmp := []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders", "/var/tmp", "/private/var/tmp", filepath.Clean(os.TempDir())}
	var out []string
	seen := map[string]bool{}
	for _, d := range filepath.SplitList(path) {
		if d == "" || !filepath.IsAbs(d) {
			continue
		}
		d = filepath.Clean(d)
		if seen[d] || under(d, tmp) {
			continue
		}
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o002 != 0 {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

func under(d string, roots []string) bool {
	for _, r := range roots {
		if r != "" && (d == r || strings.HasPrefix(d, r+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

// SaveShellPath records the folders of path (the PATH of a terminal kolo
// was run from) in dir. It writes only when they changed.
func SaveShellPath(dir, path string) error {
	dirs := ShellPathDirs(path)
	if len(dirs) == 0 {
		return nil
	}
	body := strings.Join(dirs, "\n") + "\n"
	p := filepath.Join(dir, shellPathFile)
	if old, err := os.ReadFile(p); err == nil && string(old) == body {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadShellPath returns the saved folders that still pass ShellPathDirs.
func LoadShellPath(dir string) []string {
	b, err := os.ReadFile(filepath.Join(dir, shellPathFile))
	if err != nil {
		return nil
	}
	return ShellPathDirs(strings.Join(strings.Split(strings.TrimSpace(string(b)), "\n"), string(filepath.ListSeparator)))
}

// MergePath appends to cur the folders of extra it lacks: the service's own
// PATH keeps precedence.
func MergePath(cur string, extra []string) string {
	have := map[string]bool{}
	parts := filepath.SplitList(cur)
	for _, d := range parts {
		have[filepath.Clean(d)] = true
	}
	for _, d := range extra {
		if !have[d] {
			parts = append(parts, d)
			have[d] = true
		}
	}
	return strings.Join(parts, string(filepath.ListSeparator))
}

// WithPath returns environ with PATH set to path.
func WithPath(environ []string, path string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		if !strings.HasPrefix(kv, "PATH=") {
			out = append(out, kv)
		}
	}
	return append(out, "PATH="+path)
}
