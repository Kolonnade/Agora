//go:build !unix

package runner

import "os"

// ReloadSupported is false here: kolo runner is a single process, and
// filelock locks nothing.
const ReloadSupported = false

// WorkerEvents is unused here.
func WorkerEvents() *os.File { return nil }
