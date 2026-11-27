package api_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/Kolonnade/Agora/internal/earshot"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type fakeEarshot struct {
	err               error
	got               []byte
	contentType, lang string
	reportNone        bool // answer without a language
}

func (f *fakeEarshot) Transcribe(_ context.Context, audio []byte, _, contentType, language string) (earshot.Result, error) {
	f.got, f.contentType, f.lang = audio, contentType, language
	if f.err != nil {
		return earshot.Result{}, f.err
	}
	lang := "ko"
	if f.reportNone {
		lang = ""
	} else if language != "" {
		lang = language
	}
	return earshot.Result{Text: "안녕하세요", Language: lang, DurationS: 1.5}, nil
}

// TestTranscribe (0120): an audio file in a room the caller can read comes
// back as text from Earshot; other files, other rooms and a server without
// Earshot are refused.
func TestTranscribe(t *testing.T) {
	fake := &fakeEarshot{}
	e := tu.NewEnv(t, tu.Options{Transcriber: fake})
	alex, blake, casey := e.Member("alex"), e.Member("blake"), e.Member("casey")
	rm := e.Room(alex, "Seoul", blake)
	audio := []byte("\x00\x00\x00\x1cftypM4A fake audio")
	clip := e.As(alex).Upload(rm.Slug, "voice.m4a", "audio/mp4", audio)
	path := "/api/v1/assets/" + clip.ID + "/transcribe"

	var out struct {
		Text      string  `json:"text"`
		Language  string  `json:"language"`
		DurationS float64 `json:"duration_s"`
	}
	e.As(blake).Do("POST", path, map[string]any{"language": "ko"}).Expect(t, http.StatusOK).JSON(t, &out)
	if out.Text != "안녕하세요" || out.Language != "ko" || out.DurationS != 1.5 {
		t.Fatalf("answer %+v", out)
	}
	if !bytes.Equal(fake.got, audio) || fake.contentType != "audio/mp4" || fake.lang != "ko" {
		t.Fatalf("sent %q %q %q", fake.got, fake.contentType, fake.lang)
	}
	// The language is kept on the asset only when its uploader transcribes
	// it: blake's transcription leaves the tag alone.
	langOf := func() string {
		t.Helper()
		var got struct {
			Asset struct {
				Language *string `json:"language"`
			} `json:"asset"`
		}
		e.As(alex).Do("GET", "/api/v1/assets/"+clip.ID, nil).Expect(t, http.StatusOK).JSON(t, &got)
		if got.Asset.Language == nil {
			return ""
		}
		if *got.Asset.Language == "" {
			t.Fatal("language is sent empty, want it left out")
		}
		return *got.Asset.Language
	}
	if l := langOf(); l != "" {
		t.Fatalf("after a non-uploader's transcription, language %q", l)
	}
	// No body, or "auto": detect the language.
	e.As(alex).Do("POST", path, nil).Expect(t, http.StatusOK)
	if fake.lang != "" {
		t.Fatalf("language %q, want detection", fake.lang)
	}
	if l := langOf(); l != "ko" {
		t.Fatalf("after the uploader's transcription, language %q, want the detected ko", l)
	}
	// A later transcription by the uploader overwrites it; an answer with no
	// language keeps the one asked for.
	e.As(alex).Do("POST", path, map[string]any{"language": "en"}).Expect(t, http.StatusOK)
	if l := langOf(); l != "en" {
		t.Fatalf("language %q, want en", l)
	}
	fake.reportNone = true
	e.As(alex).Do("POST", path, map[string]any{"language": "ja"}).Expect(t, http.StatusOK)
	if l := langOf(); l != "ja" {
		t.Fatalf("language %q, want the asked-for ja", l)
	}
	fake.reportNone = false
	e.As(blake).Do("POST", path, map[string]any{"language": "es"}).Expect(t, http.StatusOK)
	if l := langOf(); l != "ja" {
		t.Fatalf("a non-uploader changed the language to %q", l)
	}
	e.As(alex).Do("POST", path, map[string]any{"language": "auto"}).Expect(t, http.StatusOK)
	e.As(alex).Do("POST", path, map[string]any{"language": "korean"}).Expect(t, http.StatusBadRequest)
	// Not in the room: not found.
	e.As(casey).Do("POST", path, nil).Expect(t, http.StatusNotFound)
	// Not audio.
	doc := e.As(alex).Upload(rm.Slug, "notes.txt", "text/plain", []byte("hello"))
	if r := e.As(alex).Do("POST", "/api/v1/assets/"+doc.ID+"/transcribe", nil).Expect(t, http.StatusUnsupportedMediaType); r.ErrCode() != "not_audio" {
		t.Fatalf("code %q", r.ErrCode())
	}
	// Earshot's answers map to their own codes.
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{earshot.ErrNoSpeech, http.StatusUnprocessableEntity, "no_speech"},
		{earshot.ErrUnsupported, http.StatusUnsupportedMediaType, "unsupported_media"},
		{earshot.ErrUnavailable, http.StatusServiceUnavailable, "voice_unavailable"},
	} {
		fake.err = c.err
		if r := e.As(alex).Do("POST", path, nil).Expect(t, c.status); r.ErrCode() != c.code {
			t.Fatalf("%v: code %q", c.err, r.ErrCode())
		}
	}

	// The recording plays: byte ranges are answered (Safari needs them).
	r := e.As(alex).DoHeader("GET", "/api/v1/assets/"+clip.ID+"/content", nil, http.Header{"Range": {"bytes=0-3"}}).Expect(t, http.StatusPartialContent)
	if string(r.Body) != "\x00\x00\x00\x1c" {
		t.Fatalf("range body %q", r.Body)
	}

	// Without EARSHOT_URL the endpoint says so.
	off := tu.NewEnv(t, tu.Options{})
	o := off.Member("alex")
	orm := off.Room(o, "Seoul")
	oc := off.As(o).Upload(orm.Slug, "voice.m4a", "audio/mp4", audio)
	if r := off.As(o).Do("POST", "/api/v1/assets/"+oc.ID+"/transcribe", nil).Expect(t, http.StatusNotImplemented); r.ErrCode() != "voice_off" {
		t.Fatalf("code %q", r.ErrCode())
	}
}
