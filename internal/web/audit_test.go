package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// A small message can't become a huge page: a table's short rows are padded
// to the header's width.
func TestMarkdownTableStaysSmall(t *testing.T) {
	const cols, rows = 3000, 5000
	wide := "a" + strings.Repeat("|", cols-1) + "b\n" + strings.Repeat("-|", cols-1) + "-\n" + strings.Repeat("|\n", rows)
	narrow := strings.Repeat("a|", maxTableCols-1) + "b\n" + strings.Repeat("-|", maxTableCols-1) + "-\n" + strings.Repeat("|\n", rows)
	many := strings.Repeat(strings.Repeat("a|", 90)+"b\n"+strings.Repeat("-|", 90)+"-\n"+strings.Repeat("|\n", 60)+"\n", 20)
	for name, src := range map[string]string{"wide": wide, "narrow": narrow, "many tables": many} {
		if out := Markdown(src, ""); len(out) > 40*len(src)+200_000 {
			t.Errorf("%s: %d bytes became %d", name, len(src), len(out))
		}
	}
	if out := string(Markdown("a|b\n-|-\n|1\n", "")); strings.Count(out, "<td") != 2 {
		t.Errorf("a short row is still padded: %s", out)
	}
}

func TestLocalNext(t *testing.T) {
	for next, want := range map[string]string{
		"/r/studio?at=1#m-1":   "/r/studio?at=1#m-1",
		"/":                    "/",
		"":                     "/home",
		"//evil.example/x":     "/home",
		"/\\evil.example":      "/home",
		"/\t/evil.example/x":   "/home",
		"/\n/evil.example/x":   "/home",
		"https://evil.example": "/home",
	} {
		r := httptest.NewRequest(http.MethodGet, "/x?next="+url.QueryEscape(next), nil)
		if got := localNext(r.URL.Query().Get("next"), "/home"); got != want {
			t.Errorf("localNext(%q) = %q, want %q", next, got, want)
		}
	}
}

// "Make this a task" fills in the title from a message: only from one of the
// room it is opened in.
func TestTaskFromMessageOfAnotherRoom(t *testing.T) {
	e := newEnv(t)
	secret := e.createRoom(e.alex, "secret")
	w := e.post("/r/"+secret+"/messages", e.alex, url.Values{"body": {"The launch code is 0000"}})
	_, mid, ok := strings.Cut(w.Header().Get("Location"), "#m-")
	if !ok {
		t.Fatalf("no message: %d %q", w.Code, w.Header().Get("Location"))
	}
	mine := e.createRoom(e.mina, "mine")
	e.post("/r/"+mine+"/team", e.mina, url.Values{"action": {"create"}})
	if w := e.get("/r/"+mine+"/tasks?from="+mid, e.mina); strings.Contains(w.Body.String(), "launch code") {
		t.Error("the page shows a message of a room the person is not in")
	}
}
