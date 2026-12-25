// Package mouthpiece reads text aloud with Mouthpiece, a text-to-speech
// server that runs on the owner's Macs
// (https://github.com/brennanMKE/Mouthpiece, CONTRACT.md there; written for
// v0.2.0). It is the counterpart of internal/earshot and follows its rules:
// servers in order, a failed one is skipped for a while, and the key goes over
// plain HTTP only to private addresses (0272).
package mouthpiece

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Kolonnade/Agora/internal/system1"
)

// Errors about the text itself: another server would answer the same.
var (
	ErrNoSpeech   = errors.New("mouthpiece: nothing to say in the text")
	ErrTooLarge   = errors.New("mouthpiece: the text is too long")
	ErrBadRequest = errors.New("mouthpiece: the request was refused")
)

// ErrUnavailable means no server could speak right now.
var ErrUnavailable = errors.New("mouthpiece: no speech server is available")

const (
	maxAudio = 16 << 20
	// infoFor is how long a server's language list is used.
	infoFor = 10 * time.Minute
)

// firstLanguages are what a server that doesn't list its languages speaks.
var firstLanguages = []string{"en", "ko"}

// Client is one Mouthpiece server.
type Client struct {
	URL     string
	Key     string
	HTTP    *http.Client
	DownFor time.Duration // how long to skip the server after it fails; default 30s
	Timeout time.Duration // one answer; default 20s

	downUntil atomic.Int64
}

// NewClient returns a client that never follows redirects and sends its key
// over plain HTTP only to tailnet or private addresses.
func NewClient(rawURL, key string) *Client {
	return &Client{URL: strings.TrimRight(rawURL, "/"), Key: key, HTTP: system1.KeyedHTTPClient(rawURL, key, "mouthpiece")}
}

func (c *Client) up() bool { return time.Now().UnixNano() >= c.downUntil.Load() }

func (c *Client) markDown() {
	d := c.DownFor
	if d <= 0 {
		d = 30 * time.Second
	}
	c.downUntil.Store(time.Now().Add(d).UnixNano())
}

func (c *Client) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	wait := c.Timeout
	if wait <= 0 {
		wait = 20 * time.Second
	}
	asked := ctx
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	failed := func(err error) error {
		if asked.Err() == nil { // not because the person went away
			c.markDown()
		}
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, failed(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAudio+1))
	if err != nil {
		return nil, failed(err)
	}
	if len(raw) > maxAudio {
		return nil, failed(errors.New("the answer is too big"))
	}
	if resp.StatusCode == http.StatusOK {
		return raw, nil
	}
	var e struct {
		Error struct{ Code, Message string }
	}
	_ = json.Unmarshal(raw, &e)
	switch e.Error.Code {
	case "no_speech":
		return nil, ErrNoSpeech
	case "too_large":
		return nil, ErrTooLarge
	case "bad_request":
		return nil, fmt.Errorf("%w: %s", ErrBadRequest, e.Error.Message)
	case "busy": // not down: it may answer the next one
		return nil, fmt.Errorf("%w: %s is busy", ErrUnavailable, c.URL)
	}
	return nil, failed(fmt.Errorf("%s answered %d %s", c.URL, resp.StatusCode, e.Error.Code))
}

// Speaker asks its servers in order.
type Speaker struct {
	servers []*Client

	mu    sync.Mutex
	langs []string
	until time.Time
}

// New builds a Speaker from parallel lists of URLs and keys: one key applies
// to every server; otherwise keys pair with URLs by position.
func New(urls, keys []string) *Speaker {
	s := &Speaker{}
	for i, u := range urls {
		key := ""
		switch {
		case len(keys) == 1:
			key = keys[0]
		case i < len(keys):
			key = keys[i]
		}
		s.servers = append(s.servers, NewClient(strings.TrimSpace(u), strings.TrimSpace(key)))
	}
	return s
}

// ask tries the servers that are up, or all of them when none is: someone is
// waiting to hear it.
func (s *Speaker) ask(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var try []*Client
	for _, c := range s.servers {
		if c.up() {
			try = append(try, c)
		}
	}
	if len(try) == 0 {
		try = s.servers
	}
	err := ErrUnavailable
	for _, c := range try {
		var out []byte
		if out, err = c.do(ctx, method, path, body); err == nil || !errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
			return out, err
		}
	}
	return nil, err
}

// Speak returns text read aloud, as an MP3.
func (s *Speaker) Speak(ctx context.Context, text, language string) ([]byte, error) {
	body, err := json.Marshal(map[string]string{"text": text, "language": language, "format": "mp3"})
	if err != nil {
		return nil, err
	}
	return s.ask(ctx, http.MethodPost, "/v1/speak", body)
}

// Languages are the ones the first server that answers has voices for. The
// servers are taken to be alike.
func (s *Speaker) Languages(ctx context.Context) []string {
	s.mu.Lock()
	langs, until := s.langs, s.until
	s.mu.Unlock()
	if langs != nil && time.Now().Before(until) {
		return langs
	}
	var info struct {
		Languages []string `json:"languages"`
	}
	raw, err := s.ask(ctx, http.MethodGet, "/v1/info", nil)
	if err != nil || json.Unmarshal(raw, &info) != nil || len(info.Languages) == 0 {
		if langs != nil {
			return langs
		}
		return firstLanguages
	}
	s.mu.Lock()
	s.langs, s.until = info.Languages, time.Now().Add(infoFor)
	s.mu.Unlock()
	return info.Languages
}
