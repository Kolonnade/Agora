package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/wholebody/wholebodytest"
)

// A form is acted on for someone who may when all of it is there.
func TestFormsOfSomeoneWhoLeft(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "studio")
	e.addMember(slug, e.alex, e.mina)
	hold := func(path, ct, first string) func(string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", testBase+path, nil)
		r.Header.Set("Content-Type", ct)
		r.Header.Set("Origin", testBase)
		r.Header.Set("X-Test-Member", e.mina.ID)
		return wholebodytest.Hold(e.h, r, first)
	}
	const form, files = "application/x-www-form-urlencoded", "multipart/form-data; boundary=b"
	part := "--b\r\nContent-Disposition: form-data; name=\"body\"\r\n\r\n"
	filePart := "--b\r\nContent-Disposition: form-data; name=\"files\"; filename=\"a.txt\"\r\nContent-Type: text/plain\r\n\r\n" + strings.Repeat("x", maxForm+1)

	if w := hold("/rooms", form, "name=")("inside"); w.Code != http.StatusSeeOther {
		t.Fatalf("%d %.300s", w.Code, w.Body)
	}
	room := hold("/rooms", form, "name=")
	// The code of a new runner's key goes straight to the store.
	code := hold("/connect", form, "action=approve&code=")
	small := hold("/r/"+slug+"/messages", files, part)
	large := hold("/r/"+slug+"/messages", files, filePart)
	avatar := hold("/settings/profile/avatar", files, strings.Replace(part, `"body"`, `"avatar"; filename="a.png"`, 1))
	if err := e.st.SetMemberStatus(context.Background(), e.mina.ID, "disabled"); err != nil {
		t.Fatal(err)
	}
	for name, w := range map[string]*httptest.ResponseRecorder{
		"room": room("outside"), "connect": code("BCDFGHJK"), "message": small("late\r\n--b--\r\n"), "avatar": avatar("x\r\n--b--\r\n"),
	} {
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "disabled") {
			t.Errorf("%s: %d %.300s", name, w.Code, w.Body)
		}
	}
	if w := large("\r\n" + part + "late\r\n--b--\r\n"); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/auth/login") {
		t.Errorf("message with a file: %d %.300s", w.Code, w.Body)
	}
	if err := e.st.SetMemberStatus(context.Background(), e.mina.ID, "active"); err != nil {
		t.Fatal(err)
	}
	if b := e.get("/r/"+slug, e.mina).Body.String(); strings.Contains(b, "late") || strings.Contains(b, "outside") || !strings.Contains(b, "inside") {
		t.Error("something was done after all")
	}

	// A form without files has a limit, also when it comes as one with files.
	if w := e.post("/rooms", e.alex, url.Values{"name": {"big"}, "x": {strings.Repeat("x", maxForm)}}); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("large form: %d", w.Code)
	}
}
