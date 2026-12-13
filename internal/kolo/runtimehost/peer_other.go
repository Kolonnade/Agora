//go:build !darwin && !linux

package runtimehost

import (
	"errors"
	"net"
)

// peerUID can't be checked here: live runtimes need macOS or Linux.
func peerUID(c *net.UnixConn) (int, error) {
	return -1, errors.New("runtime host: peer credentials are not supported on this system")
}
