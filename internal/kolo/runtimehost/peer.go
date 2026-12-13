package runtimehost

import (
	"net"

	"github.com/Kolonnade/Agora/internal/kolo/peercred"
)

// peerUID is the uid of the process at the other end of c.
func peerUID(c *net.UnixConn) (int, error) { return peercred.UID(c) }
