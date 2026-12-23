package runner

import (
	"encoding/binary"
	"io"
	"net"
	"strings"
	"time"
)

// A PostgreSQL server that lets any local program in as a superuser is a way
// out of the sandbox: a superuser can have the server run commands (COPY ...
// TO PROGRAM), and the server runs outside. Homebrew sets it up like that.
// Agents reach localhost, because their tests need it, and Seatbelt can't
// refuse just this port. So kolo looks, and says so.

// PostgresTrustWarning says what is wrong, PostgresTrustFix what to do.
const (
	PostgresTrustWarning = "PostgreSQL on localhost:5432 lets any program on this computer in as its superuser, without a password; an agent can use that to run commands outside its sandbox"
	PostgresTrustFix     = "in pg_hba.conf replace trust with scram-sha-256 (give your own role a password first), and let agents use a role that is not a superuser; see docs/kolo.md, \"Local databases\""
)

// PostgresTrustsAnyone reports whether the server at addr ("" is
// 127.0.0.1:5432) lets one of roles in as a superuser without a password. It
// connects and leaves: no query is sent.
func PostgresTrustsAnyone(addr string, timeout time.Duration, roles ...string) bool {
	if addr == "" {
		addr = "127.0.0.1:5432"
	}
	for _, role := range roles {
		if role != "" && postgresSuperuser(addr, timeout, role) {
			return true
		}
	}
	return false
}

func postgresSuperuser(addr string, timeout time.Duration, role string) bool {
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	// StartupMessage: length, protocol 3.0, then name and value pairs.
	body := binary.BigEndian.AppendUint32(nil, 3<<16)
	body = append(body, "user\x00"+strings.ReplaceAll(role, "\x00", "")+"\x00database\x00postgres\x00application_name\x00kolo doctor\x00\x00"...)
	if _, err := c.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)), body...)); err != nil {
		return false
	}
	for range 64 {
		var h [5]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return false
		}
		n := binary.BigEndian.Uint32(h[1:])
		if n < 4 || n > 64<<10 {
			return false // not PostgreSQL
		}
		b := make([]byte, n-4)
		if _, err := io.ReadFull(c, b); err != nil {
			return false
		}
		switch h[0] {
		case 'R': // anything but AuthenticationOk asks for a password
			if len(b) < 4 || binary.BigEndian.Uint32(b) != 0 {
				return false
			}
		case 'S':
			if k, v, _ := strings.Cut(string(b), "\x00"); k == "is_superuser" {
				_, _ = c.Write([]byte{'X', 0, 0, 0, 4})
				return strings.TrimRight(v, "\x00") == "on"
			}
		case 'E', 'Z':
			return false
		}
	}
	return false
}
