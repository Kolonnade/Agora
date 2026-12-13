//go:build !darwin && !linux

package peercred

import (
	"errors"
	"net"
)

// UID can't be checked here: live runtimes need macOS or Linux.
func UID(c *net.UnixConn) (int, error) {
	return -1, errors.New("peer credentials are not supported on this system")
}
