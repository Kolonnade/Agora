//go:build !unix

package runner

import "os"

// lockFile does not lock across processes here; kolo runner reload, which
// runs two workers at once, is for macOS and Linux.
func lockFile(path string) (func(), error) { return func() {}, nil }

// lockHeld cannot tell here; a status file counts as live.
func lockHeld(path string) (bool, error) { return true, nil }

// tryLockDir cannot lock here; with a single process nothing else holds it.
func tryLockDir(path string) (func(), bool, error) { return func() {}, true, nil }

// ReloadSupported is false here: kolo runner is a single process.
const ReloadSupported = false

// WorkerEvents is unused here.
func WorkerEvents() *os.File { return nil }
