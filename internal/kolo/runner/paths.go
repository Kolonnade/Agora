package runner

import (
	"os"
	"path/filepath"
)

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// realPath resolves symlinks in p, or in its parent when p does not exist.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(r, filepath.Base(p))
	}
	return ""
}

// homeDir is the owner's home folder, as the CLIs see it.
func (r *Runner) homeDir() string {
	if r.Detector.Home != "" {
		return r.Detector.Home
	}
	h, _ := os.UserHomeDir()
	return h
}
