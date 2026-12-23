package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestTermText(t *testing.T) {
	for in, want := range map[string]string{
		"plain\n\ttext":          "plain\n\ttext",
		"héllo 👩‍👩‍👧 שלום":       "héllo 👩‍👩‍👧 שלום",
		"\x1b[2J\x1b]0;x\x07":    `\x1b[2J\x1b]0;x\x07`,
		"a\rb\r\nc":              "a\\x0db\nc",
		"\u009b31m\u202ex\u2066": `\u009b31m\u202ex\u2066`,
		"\x9b31m\xff":            `\x9b31m\xff`,
		"\x7f\x00\b":             `\x7f\x00\x08`,
	} {
		if got := termText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := printable("a\n\tb\x1b"); got != `a  b\x1b` {
		t.Errorf("printable: %q", got)
	}
}

func TestTermWriterSplit(t *testing.T) {
	in := "é👩\r\n\u009b2J\x1b[2J\xe2\x80"
	want := termText(in)
	for size := 1; size <= len(in); size++ {
		var out bytes.Buffer
		w := &termWriter{w: &out}
		for part := range slices.Chunk([]byte(in), size) {
			if n, err := w.Write(part); n != len(part) || err != nil {
				t.Fatal(n, err)
			}
		}
		if err := w.Flush(); err != nil || out.String() != want {
			t.Errorf("in parts of %d: %q, want %q", size, out.String(), want)
		}
	}
}

// TestRemoteTextOnTerminal: whatever a server or the people on it put in
// any string, no command prints a control character for people, and --json
// prints what it always did (0232).
func TestRemoteTextOnTerminal(t *testing.T) {
	const evil = "x\x1b]0;owned\x07\u009b2J\u202e"
	ts := `"2026-11-21T10:00:00Z"`
	q, _ := json.Marshal(evil)
	e := string(q)
	author := `{"id":"m1","handle":` + e + `,"display_name":` + e + `}`
	room := `{"id":"r1","slug":` + e + `,"name":` + e + `,"topic":` + e + `,"last_seq":3}`
	msg := `{"id":"i1","seq":1,"room_id":"r1","body":` + e + `,"author":` + author + `,"via":{"label":` + e + `},"created_at":` + ts + `}`
	task := `{"id":"t1","title":` + e + `,"team":` + e + `,"room":` + e + `,"status":"open","created_at":` + ts + `}`
	session := `{"id":"s1","mention":` + e + `,"harness":` + e + `,"remote":` + e + `,"last_seen":` + ts + `,"actions":[{"name":` + e + `,"description":` + e + `,"kind":"command","callers":"owner","params":[{"name":` + e + `,"type":"string","default":` + e + `}]}]}`
	replies := map[string]string{
		"/api/v1/me":                  `{"member":` + author + `,"key":{"id":"k1","label":` + e + `,"scopes":[` + e + `]},"rooms":[]}`,
		"/api/v1/rooms":               `{"rooms":[` + room + `]}`,
		"/api/v1/rooms/dev/messages":  `{"messages":[` + msg + `]}`,
		"/api/v1/tasks":               `{"tasks":[` + task + `]}`,
		"/api/v1/sessions":            `{"sessions":[` + session + `]}`,
		"/api/v1/sessions/s1":         `{"session":` + session + `}`,
		"/api/v1/session-requests/q1": `{"request":{"id":"q1","session":` + e + `,"room":` + e + `,"action":` + e + `,"status":"failed","reason":` + e + `,"output":` + e + `}}`,
		"/api/v1/signup-invites":      `{"invites":[{"id":` + e + `,"note":` + e + `,"room":` + e + `,"max_uses":1,"expires_at":"2099-01-02T03:04:05Z"}]}`,
		"/api/v1/rooms/dev/pins":      `{"pins":[{"id":"p1","title":` + e + `,"body":` + e + `,"created_at":` + ts + `}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if b, ok := replies[r.URL.Path]; ok {
			_, _ = w.Write([]byte(b))
			return
		}
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"error":{"code":"x","message":` + e + `}}`))
	}))
	defer srv.Close()
	ta := newTestApp(t)
	if code := ta.do("config", "set", "--url", srv.URL, "--key", kolotest.Key, "--no-verify"); code != 0 {
		t.Fatalf("config set: %s", ta.errb)
	}
	for _, args := range [][]string{
		{"whoami"}, {"rooms"}, {"read", "dev"}, {"task", "list"}, {"session", "list"}, {"session", "actions", "s1"},
		{"session", "request", "q1"}, {"invites"}, {"pin", "list", "dev"}, {"team", "show", "dev"}, {"search", "x"}, {"inbox"}, {"post", "other", "hi"},
	} {
		ta.do(args...)
		for name, out := range map[string]string{"stdout": ta.out.String(), "stderr": ta.errb.String()} {
			if strings.ContainsAny(out, "\x1b\x07\u009b\u202e") {
				t.Errorf("%v: control characters on %s: %q", args, name, out)
			}
		}
		if all := ta.out.String() + ta.errb.String(); !strings.Contains(all, `\x1b]0;owned\x07`) {
			t.Errorf("%v didn't print the server's text, so it proves nothing: %q", args, all)
		}
	}
	if code := ta.do("read", "dev", "--json"); code != 0 {
		t.Fatalf("read --json: %s", ta.errb)
	}
	var got struct {
		Messages []struct{ Body string }
	}
	if err := json.Unmarshal(ta.out.Bytes(), &got); err != nil || len(got.Messages) != 1 || got.Messages[0].Body != evil || !strings.Contains(ta.out.String(), "\u009b2J") {
		t.Errorf("--json changed: %v %q", err, ta.out)
	}
}

// TestOutputGoesThroughTermText: nothing in kolo writes to the app's
// stdout or stderr directly, except these lines (0232). For people, use
// a.printf and a.errf.
func TestOutputGoesThroughTermText(t *testing.T) {
	allowed := []string{
		// Other programs, which write for themselves.
		"cmd.Stdin, cmd.Stdout, cmd.Stderr = a.stdin, a.stdout, a.stderr",
		"Stdout: a.stdout,", "Stderr: a.stderr,",
		"if code := runtimehost.Run(*sock, a.stdout, a.stderr); code != 0 {",
		// Tables, whose cells go through printable.
		"tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)",
		// JSON.
		"return json.NewEncoder(a.stdout).Encode(rows)", "enc := json.NewEncoder(a.stdout)",
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "terminal.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			l := strings.TrimSpace(line)
			if (strings.Contains(l, "a.stdout") || strings.Contains(l, "a.stderr")) && !strings.Contains(l, "&termWriter{w: a.stderr}") && !slices.Contains(allowed, l) {
				t.Errorf("%s:%d writes past termText: %s", f, i+1, l)
			}
		}
	}
}
