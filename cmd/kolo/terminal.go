package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Much of what kolo prints was written by someone else: messages, names,
// titles, file names, a server's errors. Control characters in it could
// clear the screen, set the window title or clipboard, or make a line look
// like kolo's own, so everything printed for people goes through termText
// (0232): app.printf for stdout, app.errf for stderr, and termWriter for
// logs. JSON (app.printJSON, app.writeJSON) and downloaded bytes are for programs and are
// written as they are.

// termText returns s with every control character other than newline and
// tab, every invalid byte and the characters that reorder text (bidi
// embeddings, overrides and isolates) written out, such as \x1b. A line
// ending of \r\n becomes \n.
func termText(s string) string {
	clean := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < ' ' && c != '\n' && c != '\t' || c >= 0x7f {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\r' && strings.HasPrefix(s[i+1:], "\n"):
		case r < ' ' || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r > 0x7f && r < 0xa0, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// printable is termText for one cell of a table or one line: newlines and
// tabs become spaces.
func printable(s string) string {
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(termText(s))
}

// printf prints for people on stdout.
func (a *app) printf(format string, args ...any) {
	_, _ = io.WriteString(a.stdout, termText(fmt.Sprintf(format, args...)))
}

// errf prints for people on stderr.
func (a *app) errf(format string, args ...any) {
	_, _ = io.WriteString(a.stderr, termText(fmt.Sprintf(format, args...)))
}

// writeJSON writes JSON that is ready to print, and a newline, unchanged.
func (a *app) writeJSON(b []byte) {
	_, _ = a.stdout.Write(append(b[:len(b):len(b)], '\n'))
}

// termWriter applies termText to what is written to w. A character split
// over two writes is put together again.
type termWriter struct {
	w    io.Writer
	rest []byte
}

func (t *termWriter) Write(p []byte) (int, error) {
	b := append(t.rest, p...)
	keep := 0
	for n := 1; n < utf8.UTFMax && n <= len(b); n++ {
		if c := b[len(b)-n]; utf8.RuneStart(c) {
			if c == '\r' || c >= utf8.RuneSelf && !utf8.FullRune(b[len(b)-n:]) {
				keep = n
			}
			break
		}
	}
	t.rest = append([]byte(nil), b[len(b)-keep:]...)
	if _, err := io.WriteString(t.w, termText(string(b[:len(b)-keep]))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush writes what is left of an unfinished character.
func (t *termWriter) Flush() error {
	_, err := io.WriteString(t.w, termText(string(t.rest)))
	t.rest = nil
	return err
}

// copyOut copies a downloaded file to stdout: byte for byte into a pipe or
// a file, and through termText onto a terminal.
func (a *app) copyOut(r io.Reader) (int64, error) {
	if f, ok := a.stdout.(*os.File); !ok || !isTerminal(f) {
		return io.Copy(a.stdout, r)
	}
	t := &termWriter{w: a.stdout}
	n, err := io.Copy(t, r)
	if ferr := t.Flush(); err == nil {
		err = ferr
	}
	return n, err
}
