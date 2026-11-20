package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestDetectType(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	pdf := []byte("%PDF-1.7\n")
	cases := []struct {
		name string
		head []byte
		want string
	}{
		{"notes.md", []byte("# hi"), "text/markdown"},
		{"fix.patch", []byte("--- a"), "text/x-diff"},
		{"change.diff", nil, "text/x-diff"},
		{"data.json", []byte("{}"), "application/json"},
		{"REPORT.PDF", pdf, "application/pdf"},
		{"pic.png", png, "image/png"},
		{"archive.zip", nil, "application/zip"},
		{"noext", png, "image/png"},
		{"noext", pdf, "application/pdf"},
		{"noext", []byte("just some text\n"), "text/plain"},
		{"noext", []byte{0, 1, 2, 3, 0xff}, "application/octet-stream"},
		{"page.html", nil, "text/html"},
	}
	for _, c := range cases {
		got := DetectType(c.name, c.head)
		if base := strings.TrimSpace(strings.SplitN(got, ";", 2)[0]); base != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDetectFileRewinds(t *testing.T) {
	r := bytes.NewReader([]byte("%PDF-1.4 rest of file"))
	typ, err := DetectFile(r, "x")
	if err != nil || typ != "application/pdf" {
		t.Fatalf("%q %v", typ, err)
	}
	if int64(r.Len()) != r.Size() {
		t.Error("not rewound")
	}
}

func TestKeyCallerInjectsKey(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	c := New(srv.URL, kolotest.Key)
	// The tool handlers pass the stdio request's (empty) Authorization.
	status, _, body, err := c.Caller().Do(context.Background(), "", "GET", "/api/v1/me", nil, nil)
	if err != nil || status != 200 {
		t.Fatalf("status %d err %v body %s", status, err, body)
	}
	// Even a wrong header from the handler is replaced.
	status, _, _, _ = c.Caller().Do(context.Background(), "Bearer agora_wrong", "GET", "/api/v1/me", nil, http.Header{"X-Test": {"1"}})
	if status != 200 {
		t.Fatalf("status %d", status)
	}
	for _, r := range srv.Recorded() {
		if r.Auth != "Bearer "+kolotest.Key {
			t.Errorf("request %s sent Authorization %q", r.Path, r.Auth)
		}
	}
	// A JSON body arrives intact, with its length.
	status, _, _, err = c.Caller().Do(context.Background(), "", "POST", "/api/v1/rooms/general/messages", bytes.NewReader([]byte(`{"body":"hi"}`)), http.Header{"Content-Type": {"application/json"}})
	if err != nil || status != 201 {
		t.Fatalf("post: %d %v", status, err)
	}
	reqs := srv.Recorded()
	if last := reqs[len(reqs)-1]; string(last.Body) != `{"body":"hi"}` || last.ContentType != "application/json" {
		t.Errorf("post body %q type %q", last.Body, last.ContentType)
	}
}

func TestErrors(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	_, _, err := New(srv.URL, "agora_bad").Whoami(context.Background())
	if !IsStatus(err, 401) || !strings.Contains(err.Error(), "rejected the key") {
		t.Errorf("401: %v", err)
	}
	_, err = New(srv.URL, kolotest.Key).JSON(context.Background(), "GET", "/api/v1/nowhere", nil, nil)
	if !IsStatus(err, 404) || !strings.Contains(err.Error(), "no route") {
		t.Errorf("404: %v", err)
	}
	e := parseError(403, []byte(`{"error":{"code":"missing_scope","scope":"tasks:write"}}`))
	if !strings.Contains(e.Error(), "tasks:write") {
		t.Errorf("missing scope: %v", e)
	}
}

func TestUploadTwoStep(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	dir := t.TempDir()
	p := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(p, []byte("# Notes\n\nhello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	as, _, err := New(srv.URL, kolotest.Key).Upload(context.Background(), "general", p, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if as.ID == "" || !strings.HasPrefix(as.ContentType, "text/markdown") || as.Status != "ready" {
		t.Errorf("asset %+v", as)
	}
	reqs := srv.Recorded()
	if len(reqs) != 2 || reqs[0].Method != "POST" || reqs[1].Method != "PUT" {
		t.Fatalf("requests %+v", reqs)
	}
	var start map[string]any
	_ = json.Unmarshal(reqs[0].Body, &start)
	if start["filename"] != "notes.md" || start["size"] != float64(15) {
		t.Errorf("start %v", start)
	}
	if reqs[1].ContentType != start["content_type"] || string(reqs[1].Body) != "# Notes\n\nhello\n" {
		t.Errorf("put type %q body %q", reqs[1].ContentType, reqs[1].Body)
	}
	if _, _, err := New(srv.URL, kolotest.Key).Upload(context.Background(), "general", p, "", "not a type"); err == nil {
		t.Error("bad --type accepted")
	}
}

func TestSafeFilename(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":       "report.pdf",
		"../../etc/passwd": "passwd",
		`..\..\x.txt`:      "x.txt",
		"..":               "",
		"":                 "",
		"a\x00b":           "ab",
	} {
		if got := SafeFilename(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}

func TestStreamReconnectsWithCursor(t *testing.T) {
	srv := kolotest.New()
	srv.DropFirst = true
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	connects := 0
	st := &Stream{Client: New(srv.URL, kolotest.Key), MaxBackoff: 50 * time.Millisecond,
		OnConnect: func(_ Event, reconnect bool) {
			connects++
			if reconnect {
				go srv.Deliver(kolotest.Item(5, "mention", "general", "hi"))
			}
		}}
	var got Event
	err := st.Run(ctx, func(ev Event) error {
		got = ev
		return ErrStop
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != "inbox.item" || got.Cursor != 101 {
		t.Errorf("event %+v", got)
	}
	var d InboxEvent
	_ = json.Unmarshal(got.Data, &d)
	if d.InboxID != 5 || d.Reason != "mention" {
		t.Errorf("data %+v", d)
	}
	if srv.StreamCount() < 2 || srv.Streams[0] != "" || srv.Streams[1] != "100" {
		t.Errorf("streams %v (want a reconnect with since=100)", srv.Streams)
	}
	if st.Cursor != 101 {
		t.Errorf("cursor %d", st.Cursor)
	}
}

func TestStreamRejectedKey(t *testing.T) {
	srv := kolotest.New()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := (&Stream{Client: New(srv.URL, "agora_nope")}).Run(ctx, func(Event) error { return nil })
	if !IsStatus(err, 401) {
		t.Fatalf("want a 401 error without retrying, got %v", err)
	}
}

func TestCursorJSON(t *testing.T) {
	var e Event
	for _, s := range []string{`{"cursor":12}`, `{"cursor":"12"}`} {
		if err := json.Unmarshal([]byte(s), &e); err != nil || e.Cursor != 12 {
			t.Errorf("%s: %d %v", s, e.Cursor, err)
		}
	}
}
