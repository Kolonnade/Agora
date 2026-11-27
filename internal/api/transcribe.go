package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/earshot"
)

// Transcriber turns a voice clip into text (Earshot, 0120).
type Transcriber interface {
	Transcribe(ctx context.Context, audio []byte, filename, contentType, language string) (earshot.Result, error)
}

// Audio reports whether a file's type is one a voice message is recorded
// in: any audio type, or the MP4 and WebM containers browsers record into.
func Audio(contentType string) bool {
	t := assets.BaseType(contentType)
	return strings.HasPrefix(t, "audio/") || t == "video/mp4" || t == "video/webm"
}

var langCode = regexp.MustCompile(`^[a-z]{2}$`)

// transcribe answers POST /api/v1/assets/{id}/transcribe {language}: the
// text of an audio file in a room the caller can read. The text is not
// stored; the composer puts it in the message box to check before sending.
// When the caller uploaded the clip, the language it was transcribed in
// (Earshot's, or the one asked for) is kept on the asset for its tag.
func (a *API) transcribe(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Transcriber == nil {
		writeErr(w, http.StatusNotImplemented, "voice_off", "voice messages are not set up on this server (EARSHOT_URL)")
		return
	}
	var in struct {
		Language string `json:"language"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	in.Language = strings.ToLower(strings.TrimSpace(in.Language))
	if in.Language == "auto" {
		in.Language = ""
	}
	if in.Language != "" && !langCode.MatchString(in.Language) {
		writeErr(w, http.StatusBadRequest, "bad_request", "language must be a two-letter code such as ko or en, or empty to detect it")
		return
	}
	as, rm, ok := a.asset(w, r)
	if !ok {
		return
	}
	if !Audio(as.ContentType) {
		writeErr(w, http.StatusUnsupportedMediaType, "not_audio", "only audio files can be transcribed")
		return
	}
	body, _, err := a.cfg.Assets.Open(r.Context(), rm.Bucket, as, "")
	if err != nil {
		notFound(w)
		return
	}
	limit := a.cfg.MaxFileBytes
	if limit <= 0 {
		limit = 25 << 20
	}
	audio, err := io.ReadAll(io.LimitReader(body, limit+1))
	body.Close()
	if err != nil {
		writeErr(w, http.StatusBadGateway, "storage", "the file could not be read")
		return
	}
	if int64(len(audio)) > limit {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the recording is too large to transcribe")
		return
	}
	timeout := a.cfg.TranscribeTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	res, err := a.cfg.Transcriber.Transcribe(ctx, audio, as.Filename, assets.BaseType(as.ContentType), in.Language)
	switch {
	case err == nil:
		lang := strings.ToLower(res.Language)
		if lang == "" {
			lang = in.Language
		}
		if lang != "" && langCode.MatchString(lang) {
			if _, err := a.st.SetAssetLanguage(r.Context(), as.ID, principal(r).MemberID, lang); err != nil {
				a.log.Warn("transcribe: language", "asset", as.ID, "err", err)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"text": res.Text, "language": res.Language, "duration_s": res.DurationS})
	case errors.Is(err, earshot.ErrNoSpeech):
		writeErr(w, http.StatusUnprocessableEntity, "no_speech", "no speech was heard in the recording")
	case errors.Is(err, earshot.ErrUnsupported):
		writeErr(w, http.StatusUnsupportedMediaType, "unsupported_media", "the recording's format could not be read")
	case errors.Is(err, earshot.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the recording is too long to transcribe")
	default:
		a.log.Warn("transcribe", "asset", as.ID, "err", err)
		writeErr(w, http.StatusServiceUnavailable, "voice_unavailable", "transcription is unavailable right now; the recording is still attached")
	}
}
