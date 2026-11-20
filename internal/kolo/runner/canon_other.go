//go:build !darwin

package runner

import "path/filepath"

// canonicalPath resolves symlinks.
func canonicalPath(p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	return r
}
