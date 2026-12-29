package api

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/earshot"
	"github.com/Kolonnade/Agora/internal/mouthpiece"
	"github.com/Kolonnade/Agora/internal/speech"
)

// Speaker reads text aloud (Mouthpiece, 0272).
type Speaker interface {
	// Speak returns an MP3 of text.
	Speak(ctx context.Context, text, language string) ([]byte, error)
	// Languages are the ones it has voices for.
	Languages(ctx context.Context) []string
}

const (
	// maxHear bounds one piece of speech: 30 s of uncompressed sound, with
	// room to spare. hearTimeout is how long its text may take.
	maxHear     = 8 << 20
	hearTimeout = 45 * time.Second
	// speakTimeout bounds one part of a message read aloud.
	speakTimeout = 45 * time.Second
	// maxClips bounds the memory for messages read aloud lately.
	maxClips = 32 << 20
)

// hear answers POST /api/v1/rooms/{room}/hear?language=: the text of one
// piece of speech, while the person goes on talking (0271). Unlike
// transcribe, it makes no file in the room.
func (a *API) hear(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.writableRoom(w, r); !ok {
		return
	}
	if a.cfg.Transcriber == nil {
		writeErr(w, http.StatusNotImplemented, "voice_off", "voice messages are not set up on this server (EARSHOT_URL)")
		return
	}
	lang := strings.ToLower(r.URL.Query().Get("language"))
	if lang == "auto" {
		lang = ""
	}
	if lang != "" && !langCode.MatchString(lang) {
		bad(w, "language must be a two-letter code such as ko or en, or empty to detect it")
		return
	}
	ct := assets.BaseType(r.Header.Get("Content-Type"))
	if !Audio(ct) {
		writeErr(w, http.StatusUnsupportedMediaType, "not_audio", "send the sound as the request body, with its audio type as Content-Type")
		return
	}
	sound, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHear))
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the recording is too long; send it in pieces of 30 seconds")
		return
	case err != nil:
		bad(w, "the recording broke off")
		return
	}
	if !a.stillAllowed(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), hearTimeout)
	defer cancel()
	res, err := a.cfg.Transcriber.Transcribe(ctx, sound, "speech", ct, lang)
	switch {
	case err == nil && res.Text == "", errors.Is(err, earshot.ErrNoSpeech):
		writeErr(w, http.StatusUnprocessableEntity, "no_speech", "no speech was heard")
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"text": res.Text, "language": strings.ToLower(res.Language)})
	case errors.Is(err, earshot.ErrUnsupported):
		writeErr(w, http.StatusUnsupportedMediaType, "unsupported_media", "the recording's format could not be read")
	case errors.Is(err, earshot.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the recording is too long to transcribe")
	case errors.Is(err, earshot.ErrBusy):
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusServiceUnavailable, "busy", "the speech servers are busy; try again in a moment")
	default:
		if r.Context().Err() == nil {
			a.log.Warn("hear", "err", err)
		}
		writeErr(w, http.StatusServiceUnavailable, "voice_unavailable", "transcription is unavailable right now")
	}
}

// speech answers GET /api/v1/messages/{id}/speech/{part}: part of a message
// read aloud. The page plays one part while it fetches the next, so long
// messages start as fast as short ones; 204 is the end.
func (a *API) speech(w http.ResponseWriter, r *http.Request) {
	m, ok := a.message(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(r.PathValue("part"))
	if m.Deleted || err != nil || n < 0 {
		notFound(w)
		return
	}
	if a.cfg.Speaker == nil {
		writeErr(w, http.StatusNotImplemented, "speech_off", "reading messages aloud is not set up on this server (MOUTHPIECE_URL)")
		return
	}
	mine := ""
	if p, err := a.st.Prefs(r.Context(), principal(r).MemberID); err == nil && p.VoiceLanguage != "auto" {
		mine = p.VoiceLanguage
	}
	ctx, cancel := context.WithTimeout(r.Context(), speakTimeout)
	defer cancel()
	parts := speech.Parts(m.Body, a.cfg.Speaker.Languages(ctx), mine)
	switch {
	case len(parts) == 0:
		writeErr(w, http.StatusUnprocessableEntity, "no_speech", "there is nothing to read aloud in this message")
		return
	case n >= len(parts):
		w.WriteHeader(http.StatusNoContent)
		return
	}
	part := parts[n]
	sum := sha256.Sum256([]byte(part.Language + "\n" + part.Text))
	key := hex.EncodeToString(sum[:])
	clip := a.clips.get(key)
	if clip == nil {
		clip, err = a.cfg.Speaker.Speak(ctx, part.Text, part.Language)
		switch {
		case errors.Is(err, mouthpiece.ErrNoSpeech):
			writeErr(w, http.StatusUnprocessableEntity, "no_speech", "there is nothing to read aloud in this part")
			return
		case err != nil:
			if r.Context().Err() == nil {
				a.log.Warn("speech", "message", m.ID, "part", n, "err", err)
			}
			writeErr(w, http.StatusServiceUnavailable, "speech_unavailable", "reading aloud is unavailable right now")
			return
		}
		a.clips.put(key, clip)
	}
	h := w.Header()
	h.Set("Content-Type", "audio/mpeg")
	// Asked again each time: the message may be gone, or the room.
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", `"`+key[:32]+`"`)
	// Safari plays only what answers byte ranges.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(clip))
}

// clipCache keeps the clips used last, up to maxClips bytes. The zero value
// is ready.
type clipCache struct {
	mu    sync.Mutex
	size  int
	order list.List // of *spokenClip, the last used first
	byKey map[string]*list.Element
}

type spokenClip struct {
	key string
	b   []byte
}

func (c *clipCache) get(key string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.byKey[key]
	if e == nil {
		return nil
	}
	c.order.MoveToFront(e)
	return e.Value.(*spokenClip).b
}

func (c *clipCache) put(key string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byKey == nil {
		c.byKey = map[string]*list.Element{}
	}
	if c.byKey[key] != nil || len(b) > maxClips {
		return
	}
	c.byKey[key] = c.order.PushFront(&spokenClip{key, b})
	for c.size += len(b); c.size > maxClips; {
		last := c.order.Back()
		old := c.order.Remove(last).(*spokenClip)
		delete(c.byKey, old.key)
		c.size -= len(old.b)
	}
}
