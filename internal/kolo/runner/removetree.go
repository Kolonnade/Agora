package runner

import (
	"io/fs"
	"os"
)

// removeTree removes a temporary folder and all in it, folders without write
// permission too, such as the modules Go downloaded to a build's own cache.
func removeTree(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	if r, err := os.OpenRoot(dir); err == nil { // never through a link out of it
		_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() && err == nil && r.Chmod(p, 0o700) != nil {
				return fs.SkipDir
			}
			return nil
		})
		r.Close()
	}
	_ = os.RemoveAll(dir)
}
