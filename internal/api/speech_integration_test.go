package api_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/earshot"
	"github.com/Kolonnade/Agora/internal/mouthpiece"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type fakeMouthpiece struct {
	err  error
	said []string // language:text
}

func (f *fakeMouthpiece) Speak(_ context.Context, text, language string) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.said = append(f.said, language+":"+text)
	return []byte("mp3 of " + text), nil
}

func (f *fakeMouthpiece) Languages(context.Context) []string { return []string{"en", "ko"} }

// raw sends a request that isn't JSON.
func raw(t *testing.T, e *tu.Env, m store.Member, method, path, contentType string, body []byte, h ...string) (*tu.Resp, string) {
	t.Helper()
	head := http.Header{}
	if contentType != "" {
		head.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(h); i += 2 {
		head.Set(h[i], h[i+1])
	}
	var in any
	if body != nil {
		in = body
	}
	r := e.As(m).DoHeader(method, path, in, head)
	return r, string(r.Body)
}

// TestHear (0271): a piece of speech becomes text without a file in the room.
func TestHear(t *testing.T) {
	fake := &fakeEarshot{}
	e := tu.NewEnv(t, tu.Options{Transcriber: fake})
	alex, casey := e.Member("alex"), e.Member("casey")
	rm := e.Room(alex, "Seoul")
	path := "/api/v1/rooms/" + rm.Slug + "/hear"
	sound := []byte("RIFF fake")

	resp, body := raw(t, e, alex, "POST", path+"?language=ko", "audio/wav", sound)
	if resp.Status != 200 || !strings.Contains(body, `"text":"안녕하세요"`) || !strings.Contains(body, `"language":"ko"`) {
		t.Fatalf("%d %s", resp.Status, body)
	}
	if !bytes.Equal(fake.got, sound) || fake.contentType != "audio/wav" || fake.lang != "ko" {
		t.Fatalf("sent %q %q %q", fake.got, fake.contentType, fake.lang)
	}
	raw(t, e, alex, "POST", path+"?language=auto", "audio/wav", sound)
	if fake.lang != "" {
		t.Errorf("auto asked for %q", fake.lang)
	}
	for _, c := range []struct {
		who         store.Member
		path, ct    string
		body        []byte
		err         error
		status      int
		code, retry string
	}{
		{casey, path, "audio/wav", sound, nil, 404, "not_found", ""},
		{alex, path + "?language=korean", "audio/wav", sound, nil, 400, "invalid", ""},
		{alex, path, "application/json", []byte("{}"), nil, 415, "not_audio", ""},
		{alex, path, "audio/wav", make([]byte, 8<<20+1), nil, 413, "too_large", ""},
		{alex, path, "audio/wav", sound, earshot.ErrNoSpeech, 422, "no_speech", ""},
		{alex, path, "audio/wav", sound, earshot.ErrBusy, 503, "busy", "1"},
		{alex, path, "audio/wav", sound, earshot.ErrUnavailable, 503, "voice_unavailable", ""},
	} {
		fake.err = c.err
		resp, body := raw(t, e, c.who, "POST", c.path, c.ct, c.body)
		if resp.Status != c.status || !strings.Contains(body, `"`+c.code+`"`) || resp.Header.Get("Retry-After") != c.retry {
			t.Errorf("%s %s %v: %d %s", c.path, c.ct, c.err, resp.Status, body)
		}
	}
	off := tu.NewEnv(t, tu.Options{})
	m := off.Member("alex")
	r := off.Room(m, "Seoul")
	if resp, body := raw(t, off, m, "POST", "/api/v1/rooms/"+r.Slug+"/hear", "audio/wav", sound); resp.Status != 501 {
		t.Errorf("without Earshot: %d %s", resp.Status, body)
	}
}

// TestSpeech (0272): a message is read aloud part by part, to those who may
// read it, for as long as it is there.
func TestSpeech(t *testing.T) {
	fake := &fakeMouthpiece{}
	e := tu.NewEnv(t, tu.Options{Speaker: fake})
	alex, casey := e.Member("alex"), e.Member("casey")
	rm := e.Room(alex, "Seoul")
	post := func(body string) string {
		var out struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		}
		e.As(alex).Do("POST", "/api/v1/rooms/"+rm.Slug+"/messages", map[string]any{"body": body}).Expect(t, http.StatusCreated).JSON(t, &out)
		return "/api/v1/messages/" + out.Message.ID
	}
	m := post("The **plan** is on [the page](https://example.com).\n\n안녕하세요.")
	resp, body := raw(t, e, alex, "GET", m+"/speech/0", "", nil)
	if resp.Status != 200 || body != "mp3 of The plan is on the page." || resp.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatalf("%d %s %v", resp.Status, body, resp.Header)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("Cache-Control %q", cc)
	}
	if resp, body := raw(t, e, alex, "GET", m+"/speech/1", "", nil); resp.Status != 200 || body != "mp3 of 안녕하세요." {
		t.Errorf("second part: %d %s", resp.Status, body)
	}
	if resp, _ := raw(t, e, alex, "GET", m+"/speech/2", "", nil); resp.Status != 204 {
		t.Errorf("after the end: %d", resp.Status)
	}
	// Again, and a range as Safari asks for: nothing new is made.
	if resp, body := raw(t, e, alex, "GET", m+"/speech/0", "", nil, "Range", "bytes=0-2"); resp.Status != 206 || body != "mp3" {
		t.Errorf("range: %d %q", resp.Status, body)
	}
	if len(fake.said) != 2 || fake.said[1] != "ko:안녕하세요." {
		t.Errorf("said %q", fake.said)
	}
	for _, p := range []string{m + "/speech/-1", m + "/speech/x"} {
		if resp, _ := raw(t, e, alex, "GET", p, "", nil); resp.Status != 404 {
			t.Errorf("%s: %d", p, resp.Status)
		}
	}
	if resp, _ := raw(t, e, casey, "GET", m+"/speech/0", "", nil); resp.Status != 404 {
		t.Errorf("someone outside the room: %d", resp.Status)
	}
	if resp, body := raw(t, e, alex, "GET", post("```\ncode\n```")+"/speech/0", "", nil); resp.Status != 422 {
		t.Errorf("only code: %d %s", resp.Status, body)
	}
	fake.err = mouthpiece.ErrUnavailable
	if resp, body := raw(t, e, alex, "GET", post("Hello there.")+"/speech/0", "", nil); resp.Status != 503 || !strings.Contains(body, "speech_unavailable") {
		t.Errorf("no server: %d %s", resp.Status, body)
	}
	e.As(alex).Do("DELETE", m, nil)
	if resp, _ := raw(t, e, alex, "GET", m+"/speech/0", "", nil); resp.Status != 404 {
		t.Errorf("deleted: %d", resp.Status)
	}
	off := tu.NewEnv(t, tu.Options{})
	a := off.Member("alex")
	r := off.Room(a, "Seoul")
	var out struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	off.As(a).Do("POST", "/api/v1/rooms/"+r.Slug+"/messages", map[string]any{"body": "x"}).JSON(t, &out)
	if resp, _ := raw(t, off, a, "GET", "/api/v1/messages/"+out.Message.ID+"/speech/0", "", nil); resp.Status != 501 {
		t.Errorf("without Mouthpiece: %d", resp.Status)
	}
}

// The settings for talking and listening (0271, 0272).
func TestVoiceTurnPrefs(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	b := e.As(e.Member("moon"))
	if p := prefsOf(t, b); p.VoiceEnd != "send" || p.VoiceWait != "250" || p.VoiceReplies != "off" {
		t.Fatalf("defaults %+v", p)
	}
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"voice_end": "tap", "voice_wait": "2000", "voice_replies": "on"}).Expect(t, http.StatusOK)
	b.Do("PATCH", "/api/v1/me/prefs", map[string]string{"theme": "amber"}).Expect(t, http.StatusOK)
	if p := prefsOf(t, b); p.VoiceEnd != "tap" || p.VoiceWait != "2000" || p.VoiceReplies != "on" {
		t.Fatalf("read %+v", p)
	}
	for k, v := range map[string]string{"voice_end": "never", "voice_wait": "5", "voice_replies": "yes"} {
		b.Do("PATCH", "/api/v1/me/prefs", map[string]string{k: v}).Expect(t, http.StatusBadRequest)
	}
}
