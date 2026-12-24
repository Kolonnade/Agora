package runner

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// pgMessage is one message of PostgreSQL's protocol.
func pgMessage(typ byte, body string) string {
	return string(typ) + string(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4))) + body
}

func TestPostgresTrustsAnyone(t *testing.T) {
	ok := pgMessage('R', "\x00\x00\x00\x00")
	noRole := pgMessage('E', "SFATAL\x00\x00")
	password := pgMessage('R', "\x00\x00\x00\x0aSCRAM-SHA-256\x00\x00")
	for name, c := range map[string]struct {
		me, others string // the answer to the role "me", and to any other
		want       bool
	}{
		"trust for everyone":                  {ok + pgMessage('S', "is_superuser\x00on\x00"), ok + noRole, true},
		"trust, the superuser's name unknown": {ok + noRole, ok + noRole, true},
		"trust for one superuser":             {ok + pgMessage('S', "server_version\x0016.4\x00") + pgMessage('S', "is_superuser\x00on\x00"), password, true},
		"trust for an ordinary role":          {ok + pgMessage('S', "is_superuser\x00off\x00") + pgMessage('Z', "I"), password, false},
		"password":                            {password, password, false},
		"refused by pg_hba.conf":              {noRole, noRole, false},
		"another program":                     {"HTTP/1.1 400 Bad Request\r\n\r\n", "HTTP/1.1 400 Bad Request\r\n\r\n", false},
		"silent":                              {"", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			serve := func(c0 net.Conn) {
				defer c0.Close()
				var h [4]byte
				if _, err := io.ReadFull(c0, h[:]); err != nil {
					return
				}
				b := make([]byte, binary.BigEndian.Uint32(h[:])-4)
				if _, err := io.ReadFull(c0, b); err != nil {
					return
				}
				if strings.Contains(string(b), "user\x00me\x00") {
					_, _ = io.WriteString(c0, c.me)
				} else {
					_, _ = io.WriteString(c0, c.others)
				}
				_, _ = io.Copy(io.Discard, c0)
			}
			go func() {
				for {
					c0, err := ln.Accept()
					if err != nil {
						return
					}
					go serve(c0)
				}
			}()
			if got := PostgresTrustsAnyone(ln.Addr().String(), 300*time.Millisecond, "me"); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
	if PostgresTrustsAnyone("127.0.0.1:1", 100*time.Millisecond, "me") {
		t.Error("nothing listens there")
	}
}

// A run doesn't reach a PostgreSQL server that asks for no password, over
// TCP or its socket, unless its agent is granted the tool.
func TestPostgresClosed(t *testing.T) {
	dir := t.TempDir()
	r := &Runner{Client: client.New("https://agora.example", ""), Outer: "seatbelt", Home: dir, GrantsPath: filepath.Join(dir, "grants.json"), ToolsPath: filepath.Join(dir, "tools.json"), PostgresOpen: func() bool { return true }}
	run := &Run{Agent: Agent{ID: "a1", Handle: "elliot", Access: "workspace"}, Room: Room{ID: "r1", Slug: "dev"}}
	closed := func() bool { t.Helper(); return r.postgresClosedTo(run) }
	if !closed() {
		t.Error("open to a run")
	}
	run.pgClosed = true
	j := r.runJail(run, "claude", &Workspace{Dir: dir, Scratch: dir}, dir, "", "")
	if !slices.Contains(j.DenyPorts, 5432) || !slices.Contains(j.SessionSockets, "/private/tmp/.s.PGSQL.5432") {
		t.Errorf("the jail lets it through: %v %v", j.DenyPorts, j.SessionSockets)
	}
	run.pgClosed = false
	if j := r.runJail(run, "claude", &Workspace{Dir: dir, Scratch: dir}, dir, "", ""); len(j.DenyPorts) > 0 {
		t.Errorf("closed to a run that may use it: %v", j.DenyPorts)
	}
	r.PostgresOpen = func() bool { return false }
	if closed() {
		t.Error("a server that asks for a password is closed")
	}
	r.PostgresOpen = func() bool { return true }
	r.Outer = "bwrap"
	if closed() {
		t.Error("bubblewrap can't close a port, so it must not say so")
	}
	r.Outer = "seatbelt"
	if err := os.WriteFile(filepath.Join(dir, "tools.json"), []byte(`{"tools":[{"name":"postgres","note":"Local databases only.","sockets":["/tmp/.s.PGSQL.5432"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.GrantsPath, []byte(`{"grants":[{"capability":"postgres","agents":["elliot"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if closed() {
		t.Error("closed to an agent with the grant")
	}
}
