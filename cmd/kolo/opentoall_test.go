package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenToAll(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Symlink("/tmp", filepath.Join(home, "link"))
	tmp, _ := filepath.EvalSymlinks("/tmp")
	linux := tmp == "/tmp"
	for d, refused := range map[string]bool{"/tmp": linux, "/tmp/not-there/yet": linux, home + "/link/x": linux, "/tmpfiles": false, "/home/x/tmp": false, "": false} {
		if err := openToAll("bwrap", []string{"", d}); (err != nil) != refused {
			t.Errorf("%q: %v", d, err)
		}
		if err := openToAll("seatbelt", []string{d}); err != nil {
			t.Errorf("Mac, %q: %v", d, err)
		}
	}
}
