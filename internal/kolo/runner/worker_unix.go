//go:build unix

package runner

import (
	"os"
	"syscall"

	"github.com/Kolonnade/Klimax/filelock"
)

// ReloadSupported is true where kolo runner is a parent with workers: two
// workers at once need locks that work between processes.
const ReloadSupported = filelock.Supported

// WorkerEvents is a worker's end of the events pipe its parent passed as
// file descriptor 3, closed on exec so the CLIs it runs don't hold it.
func WorkerEvents() *os.File {
	syscall.CloseOnExec(3)
	return os.NewFile(3, "kolo-runner-events")
}
