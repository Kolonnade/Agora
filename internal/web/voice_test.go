package web

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
)

// A voice clip its uploader transcribed shows its language as a tag next to
// the player (0120); a clip never transcribed shows none.
func TestVoiceTag(t *testing.T) {
	e := newEnv(t)
	slug := e.createRoom(e.alex, "seoul")
	post := func(body, name string) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("body", body)
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="files"; filename="`+name+`"`)
		h.Set("Content-Type", "audio/mp4")
		fw, _ := mw.CreatePart(h)
		_, _ = fw.Write([]byte("\x00\x00\x00\x1cftypM4A fake audio"))
		_ = mw.Close()
		r := httptest.NewRequest("POST", testBase+"/r/"+slug+"/messages", &buf)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		r.Header.Set("Origin", testBase)
		r.Header.Set("X-Test-Member", e.alex.ID)
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther {
			t.Fatalf("multipart post: %d %s", w.Code, clip(w.Body.String()))
		}
	}
	post("안녕하세요", "voice-spoken.m4a")
	post("just a file", "voice-plain.m4a")
	var id string
	if err := e.st.Pool.QueryRow(t.Context(), `SELECT id FROM assets WHERE filename = 'voice-spoken.m4a'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.st.SetAssetLanguage(t.Context(), id, e.alex.ID, "ko"); err != nil || !ok {
		t.Fatalf("set language: %v %v", ok, err)
	}
	page := expect(t, e.get("/r/"+slug, e.alex), 200, `class="attach-audio"`,
		`<span class="tag voice-tag" lang="ko" title="Spoken language: Korean"><span class="sr-only">Spoken language: </span>한국어</span>`)
	if n := strings.Count(page, "voice-tag"); n != 1 {
		t.Errorf("%d voice tags, want 1 (only the transcribed clip)", n)
	}
	if n := strings.Count(page, `class="attach-audio"`); n != 2 {
		t.Errorf("%d players, want 2", n)
	}
}
