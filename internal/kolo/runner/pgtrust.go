package runner

import (
	"encoding/binary"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Karyatid/confine"
)

// A PostgreSQL server that lets any local program in as a superuser is a way
// out of the sandbox: a superuser can have the server run commands (COPY ...
// TO PROGRAM), and the server runs outside. Homebrew sets it up like that. So
// a run doesn't reach such a server, unless the owner grants its agent the
// tool "postgres" (0241). Seatbelt only: bubblewrap can't refuse a port.

// PostgresTrustWarning says what is wrong, PostgresTrustFix what to do.
const (
	PostgresTrustWarning = "PostgreSQL on localhost:5432 lets any program on this computer in without a password, also as its superuser, who can run commands outside the agents' sandbox"
	PostgresTrustFix     = "in pg_hba.conf replace trust with scram-sha-256 (give your own role a password first), and let agents use a role that is not a superuser; see docs/kolo.md, \"Local databases\""
	// PostgresClosedNote is what the owner should know until then.
	PostgresClosedNote = "On a Mac, agents can't reach it until then, unless you grant them the tool postgres (`kolo runner tools add postgres`, `kolo runner grant postgres --agent NAME`)"
)

const postgresPort = 5432

// postgresTool is the catalog's tool whose grant opens a local PostgreSQL
// server, whatever it asks for.
const postgresTool = "postgres"

var postgresSockets = []string{"/tmp/.s.PGSQL.5432", "/private/tmp/.s.PGSQL.5432"}

// postgresClosedTo reports whether run must be kept away from the local
// PostgreSQL server.
func (r *Runner) postgresClosedTo(run *Run) bool {
	return r.Outer == "seatbelt" && !slices.Contains(r.capabilitiesFor(run), postgresTool) && r.postgresOpen()
}

// postgresOpen reports whether the local server lets any program in.
func (r *Runner) postgresOpen() bool {
	if r.PostgresOpen != nil {
		return r.PostgresOpen()
	}
	return PostgresTrustsAnyone("", 300*time.Millisecond, envValue(r.environ(), "USER"), "postgres")
}

// closePostgres keeps a jail away from the local PostgreSQL server.
func closePostgres(j *confine.Jail) {
	j.DenyPorts = append(j.DenyPorts, postgresPort)
	j.SessionSockets = append(j.SessionSockets, postgresSockets...)
}

// nobody is a role no server has. One that lets it past the password lets
// any program try the name of a role that does exist.
const nobody = "kolo_doctor_nobody"

// PostgresTrustsAnyone reports whether the server at addr ("" is
// 127.0.0.1:5432) asks for no password: from any role, or from one of roles
// that is a superuser. It connects and leaves: no query is sent.
func PostgresTrustsAnyone(addr string, timeout time.Duration, roles ...string) bool {
	if addr == "" {
		addr = "127.0.0.1:5432"
	}
	if in, _ := postgresLogin(addr, timeout, nobody); in {
		return true
	}
	for _, role := range roles {
		if role == "" {
			continue
		}
		if _, super := postgresLogin(addr, timeout, role); super {
			return true
		}
	}
	return false
}

// postgresLogin tries to sign in as role without a password: in, when the
// server is satisfied (which it says before it looks whether the role
// exists), and super, when the role is a superuser.
func postgresLogin(addr string, timeout time.Duration, role string) (in, super bool) {
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return in, false
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(timeout))
	// StartupMessage: length, protocol 3.0, then name and value pairs.
	body := binary.BigEndian.AppendUint32(nil, 3<<16)
	body = append(body, "user\x00"+strings.ReplaceAll(role, "\x00", "")+"\x00database\x00postgres\x00application_name\x00kolo doctor\x00\x00"...)
	if _, err := c.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)), body...)); err != nil {
		return in, false
	}
	for range 64 {
		var h [5]byte
		if _, err := io.ReadFull(c, h[:]); err != nil {
			return in, false
		}
		n := binary.BigEndian.Uint32(h[1:])
		if n < 4 || n > 64<<10 {
			return in, false // not PostgreSQL
		}
		b := make([]byte, n-4)
		if _, err := io.ReadFull(c, b); err != nil {
			return in, false
		}
		switch h[0] {
		case 'R': // anything but AuthenticationOk asks for a password
			if len(b) < 4 || binary.BigEndian.Uint32(b) != 0 {
				return in, false
			}
			in = true
		case 'S':
			if k, v, _ := strings.Cut(string(b), "\x00"); k == "is_superuser" {
				_, _ = c.Write([]byte{'X', 0, 0, 0, 4})
				return in, strings.TrimRight(v, "\x00") == "on"
			}
		case 'E', 'Z':
			return in, false
		}
	}
	return in, false
}
