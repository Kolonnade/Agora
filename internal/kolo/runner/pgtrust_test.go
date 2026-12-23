package runner

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// pgMessage is one message of PostgreSQL's protocol.
func pgMessage(typ byte, body string) string {
	return string(typ) + string(binary.BigEndian.AppendUint32(nil, uint32(len(body)+4))) + body
}

func TestPostgresTrustsAnyone(t *testing.T) {
	ok := pgMessage('R', "\x00\x00\x00\x00")
	for name, c := range map[string]struct {
		answer string
		want   bool
	}{
		"trust, superuser": {ok + pgMessage('S', "server_version\x0016.4\x00") + pgMessage('S', "is_superuser\x00on\x00"), true},
		"trust, ordinary":  {ok + pgMessage('S', "is_superuser\x00off\x00") + pgMessage('Z', "I"), false},
		"password":         {pgMessage('R', "\x00\x00\x00\x0aSCRAM-SHA-256\x00\x00"), false},
		"no such role":     {pgMessage('E', "SFATAL\x00\x00"), false},
		"another program":  {"HTTP/1.1 400 Bad Request\r\n\r\n", false},
		"silent":           {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			go func() {
				c0, err := ln.Accept()
				if err != nil {
					return
				}
				defer c0.Close()
				var h [4]byte
				if _, err := io.ReadFull(c0, h[:]); err != nil {
					return
				}
				_, _ = io.CopyN(io.Discard, c0, int64(binary.BigEndian.Uint32(h[:]))-4)
				_, _ = io.WriteString(c0, c.answer)
				_, _ = io.Copy(io.Discard, c0)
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
