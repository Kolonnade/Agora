package runner

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// cloneFile makes name in dir a clone of the open file f, which takes no space
// on the disk; it fails on another disk.
func cloneFile(f *os.File, dir *os.Root, name string) error {
	d, err := dir.Open(filepath.Dir(name))
	if err != nil {
		return err
	}
	defer d.Close()
	return unix.Fclonefileat(int(f.Fd()), int(d.Fd()), filepath.Base(name), 0)
}
