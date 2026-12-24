package web

import (
	"bytes"
	"log/slog"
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

// Opening a sign-up invite with an account changes nothing: the person joins
// the invite's room only by pressing the button, from Agora's own page (0246).
func TestOpeningAnInviteDoesNotJoin(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "studio")
	page := expect(t, e.post("/settings/invites", e.alex, url.Values{"room": {slug}, "max_uses": {"1"}, "days": {"2"}}), 200)
	_, code, ok := strings.Cut(page, testBase+"/join/")
	if !ok {
		t.Fatalf("no invite link: %s", clip(page))
	}
	join := "/join/" + code[:strings.IndexAny(code, `"<& `)]
	inRoom := func() bool {
		_, err := e.st.RoomFor(t.Context(), slug, e.mina.ID)
		return err == nil
	}

	expect(t, e.get(join, e.mina), 200, `action="`+join+`"`, "Join room")
	if inRoom() {
		t.Fatal("opening the link joined the room")
	}
	expect(t, e.req(http.MethodPost, join, e.mina, url.Values{}, "https://elsewhere.example"), http.StatusForbidden)
	if inRoom() {
		t.Fatal("another site's form joined the room")
	}
	for range 2 { // a second press is harmless, and is not a second join
		if w := e.post(join, e.mina, url.Values{}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/r/"+slug {
			t.Fatalf("join: %d %q", w.Code, w.Header().Get("Location"))
		}
	}
	if !inRoom() {
		t.Fatal("pressing the button did not join the room")
	}
	es, err := e.st.AuditFor(t.Context(), e.mina.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	joins := 0
	for _, a := range es {
		if a.Action == "room.join" {
			joins++
		}
	}
	if joins != 1 {
		t.Errorf("%d joins in the activity log, want 1", joins)
	}
	// It was for one person: nobody else gets in (0247).
	other, err := e.st.UpsertMember(t.Context(), "sub-other", "other@example.org", "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	if w := e.post(join, other, url.Values{}); w.Code == http.StatusSeeOther {
		t.Error("a used-up invite let another member in")
	}
	if _, err := e.st.RoomFor(t.Context(), slug, other.ID); err == nil {
		t.Error("another member is in the room")
	}
	// The members' addresses are for the owner (0243).
	if s := expect(t, e.get("/r/"+slug+"/settings", e.mina), 200); strings.Contains(s, e.alex.Email) || !strings.Contains(s, e.mina.Email) {
		t.Error("a member sees another's address, or not their own")
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, e.mina.Email)
}

// A sandboxed page, such as an artifact, sends "Origin: null". Its Referer
// doesn't make it Agora's own page (0248).
func TestNullOriginIsRefused(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "studio")
	post := func(origin, referer string) int {
		r := httptest.NewRequest(http.MethodPost, testBase+"/r/"+slug+"/messages", strings.NewReader("body=hello"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("X-Test-Member", e.alex.ID)
		r.Header.Set("Referer", referer)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		return w.Code
	}
	if c := post("null", testBase+"/a/x/c/y/index.html"); c != http.StatusForbidden {
		t.Errorf("Origin null with Agora's Referer: %d, want 403", c)
	}
	if c := post("", testBase+"/r/"+slug); c != http.StatusSeeOther {
		t.Errorf("no Origin, Agora's Referer: %d, want 303", c)
	}
}

// An error on an invite page is logged without the invite's code: whoever
// reads the log could use it (0250).
func TestLogHasNoInviteCode(t *testing.T) {
	e := newEnv(t)
	page := expect(t, e.post("/settings/invites", e.alex, url.Values{"max_uses": {"1"}, "days": {"2"}}), 200)
	_, code, ok := strings.Cut(page, testBase+"/join/")
	if !ok {
		t.Fatalf("no invite link: %s", clip(page))
	}
	code = code[:strings.IndexAny(code, `"<& `)]
	var log bytes.Buffer
	e.ui.log = slog.New(slog.NewTextHandler(&log, nil))
	if _, err := e.st.Pool.Exec(t.Context(), `ALTER TABLE signup_approvals RENAME TO gone`); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, testBase+"/join/"+code, strings.NewReader("email=ada%40example.org"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", testBase)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	expect(t, w, http.StatusInternalServerError)
	if strings.Contains(log.String(), code) || !strings.Contains(log.String(), "path=/join/{code}") {
		t.Errorf("the log has the invite's code: %s", log.String())
	}
}
