// Package earshot turns voice messages into text with Earshot, a Whisper
// speech-to-text server that runs on the owner's Macs
// (https://github.com/brennanMKE/Earshot, CONTRACT.md there). Agora sends a
// clip to POST {base}/v1/transcribe and puts the text in the composer, so
// people and agents read a voice message as an ordinary message (0120).
package earshot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Kolonnade/Agora/internal/system1"
)

// Result is what Agora keeps of a transcription.
type Result struct {
	Text      string  `json:"text"`
	Language  string  `json:"language"`
	DurationS float64 `json:"duration_s"`
}

// Errors that mean the clip itself is the problem: no other server would
// answer differently, so failover stops.
var (
	ErrNoSpeech    = errors.New("earshot: no speech in the clip")
	ErrUnsupported = errors.New("earshot: the audio could not be decoded")
	ErrTooLarge    = errors.New("earshot: the clip is too large or too long")
	ErrBadRequest  = errors.New("earshot: the request was refused")
)

// ErrUnavailable means no server could transcribe the clip right now.
var ErrUnavailable = errors.New("earshot: no transcription server is available")

// ErrBusy is an ErrUnavailable that a second may cure: the servers are
// transcribing for others.
var ErrBusy = fmt.Errorf("%w: busy", ErrUnavailable)

// Client is one Earshot server.
type Client struct {
	URL     string // base URL, e.g. http://mini.tailnet.ts.net/earshot
	Key     string // bearer token
	HTTP    *http.Client
	DownFor time.Duration // how long to skip the server after it fails; default 30s

	downUntil atomic.Int64
}

// NewClient returns a client that never follows redirects and sends its key
// over plain HTTP only to tailnet or private addresses.
func NewClient(rawURL, key string) *Client {
	return &Client{URL: strings.TrimRight(rawURL, "/"), Key: key, HTTP: system1.KeyedHTTPClient(rawURL, key, "earshot")}
}

// Up reports whether the server is not in a back-off after a failure.
func (c *Client) Up() bool { return time.Now().UnixNano() >= c.downUntil.Load() }

func (c *Client) markDown() {
	d := c.DownFor
	if d <= 0 {
		d = 30 * time.Second
	}
	c.downUntil.Store(time.Now().Add(d).UnixNano())
}

type apiError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Transcribe sends one clip. language is an ISO 639-1 code, or empty to let
// Earshot detect it.
func (c *Client) Transcribe(ctx context.Context, audio []byte, filename, contentType, language string) (Result, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, safeName(filename)))
	h.Set("Content-Type", contentType)
	part, err := mw.CreatePart(h)
	if err != nil {
		return Result{}, err
	}
	_, _ = part.Write(audio)
	if language != "" {
		_ = mw.WriteField("language", language)
	}
	if err := mw.Close(); err != nil {
		return Result{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+"/v1/transcribe", &body)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			c.markDown()
		}
		return Result{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusOK {
		var res Result
		if err := json.Unmarshal(raw, &res); err != nil {
			return Result{}, fmt.Errorf("%w: bad answer: %v", ErrUnavailable, err)
		}
		res.Text = strings.TrimSpace(res.Text)
		return res, nil
	}
	var e apiError
	_ = json.Unmarshal(raw, &e)
	switch e.Error.Code {
	case "no_speech":
		return Result{}, ErrNoSpeech
	case "unsupported_media":
		return Result{}, ErrUnsupported
	case "too_large":
		return Result{}, ErrTooLarge
	case "bad_request":
		return Result{}, fmt.Errorf("%w: %s", ErrBadRequest, e.Error.Message)
	case "busy":
		// Busy is not down: the next clip may well find a free slot.
		return Result{}, fmt.Errorf("%w: %s", ErrBusy, c.URL)
	}
	c.markDown()
	return Result{}, fmt.Errorf("%w: %s answered %d %s", ErrUnavailable, c.URL, resp.StatusCode, e.Error.Code)
}

// safeName keeps a filename to printable ASCII without quotes, for the
// multipart header; Earshot reads the type from Content-Type, not the name.
func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r > 0x20 && r < 0x7f && r != '"' && r != '\\' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "audio"
	}
	return b.String()
}

// Failover asks each server that is up, in order, and moves on when one is
// unavailable. List the fastest first.
type Failover []*Client

// New builds clients from parallel lists of URLs and keys: one key applies
// to every server; otherwise keys pair with URLs by position.
func New(urls, keys []string) Failover {
	var f Failover
	for i, u := range urls {
		key := ""
		switch {
		case len(keys) == 1:
			key = keys[0]
		case i < len(keys):
			key = keys[i]
		}
		f = append(f, NewClient(strings.TrimSpace(u), strings.TrimSpace(key)))
	}
	return f
}

// Transcribe implements the call on the first server that can answer. When
// every server is in back-off it still tries them all, since a clip a
// person is waiting on is worth one more attempt.
func (f Failover) Transcribe(ctx context.Context, audio []byte, filename, contentType, language string) (Result, error) {
	var errs []error
	try := func(c *Client) (Result, bool, error) {
		res, err := c.Transcribe(ctx, audio, filename, contentType, language)
		if err == nil {
			return res, true, nil
		}
		if !errors.Is(err, ErrUnavailable) {
			return Result{}, true, err
		}
		errs = append(errs, err)
		return Result{}, false, nil
	}
	tried := 0
	for _, c := range f {
		if !c.Up() {
			continue
		}
		tried++
		if res, done, err := try(c); done {
			return res, err
		}
		if ctx.Err() != nil {
			return Result{}, ErrUnavailable
		}
	}
	if tried == 0 {
		for _, c := range f {
			if res, done, err := try(c); done {
				return res, err
			}
			if ctx.Err() != nil {
				break
			}
		}
	}
	if len(errs) == 0 {
		return Result{}, ErrUnavailable
	}
	return Result{}, errors.Join(errs...)
}
