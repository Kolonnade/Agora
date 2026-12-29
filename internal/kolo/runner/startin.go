package runner

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// startIn is the command that runs prog in the folder dir, which must be base
// or in it. An agent can change what is in base: a link that leads out of it is
// refused, also one that is put there while the command starts. base is a path
// no agent can change.
func startIn(base, dir, prog string, args []string) (string, []string, error) {
	rel, err := filepath.Rel(base, dir)
	if err != nil {
		return "", nil, err
	}
	r, err := os.OpenRoot(base)
	if err != nil {
		return "", nil, err
	}
	defer r.Close()
	fi, err := r.Stat(rel) // never out of base
	if err != nil {
		return "", nil, fmt.Errorf("the command's directory %s: %w", dir, err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.IsDir() || !ok {
		return "", nil, fmt.Errorf("the command's directory %s is not a folder", dir)
	}
	// Once the shell is in a folder, no name leads it elsewhere: what it
	// compares is where the program runs.
	const script = `cd -P -- "$1" || exit 126
[ "$(/usr/bin/stat -f %d:%i . 2>/dev/null)" = "$2" ] || [ "$(/usr/bin/stat -c %d:%i . 2>/dev/null)" = "$2" ] || [ "$(/bin/stat -c %d:%i . 2>/dev/null)" = "$2" ] ||
	{ echo "kolo: the command's directory was replaced while it started" >&2; exit 126; }
shift 2
exec "$@"`
	return "/bin/sh", append([]string{"-c", script, "sh", dir, fmt.Sprintf("%d:%d", st.Dev, st.Ino), prog}, args...), nil
}
