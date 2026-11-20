package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// apiResult is the response of an in-process API call.
type apiResult struct {
	Status int
	Body   []byte
}

// OK reports a 2xx status.
func (res apiResult) OK() bool { return res.Status >= 200 && res.Status < 300 }

// Decode reads the JSON body into v.
func (res apiResult) Decode(v any) error { return json.Unmarshal(res.Body, v) }

// Message is the API's error message, for showing next to a form.
func (res apiResult) Message() string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(res.Body, &e) == nil && e.Error.Message != "" {
		m := e.Error.Message
		return strings.ToUpper(m[:1]) + m[1:]
	}
	return "The request failed."
}

// apiCall runs one REST request in-process, as the signed-in member: the
// request keeps r's context (and so its Portiko session), and carries this
// site's Origin, so the API's own session and CSRF checks pass exactly as for
// the browser's fetch calls. body is JSON-encoded unless it is an io.Reader.
func (u *UI) apiCall(r *http.Request, method, path string, body any) apiResult {
	return u.apiCallType(r, method, path, "application/json", -1, body)
}

func (u *UI) apiCallType(r *http.Request, method, path, contentType string, size int64, body any) apiResult {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case io.Reader:
		rd = b
	default:
		buf, err := json.Marshal(b)
		if err != nil {
			return apiResult{Status: http.StatusInternalServerError}
		}
		rd = bytes.NewReader(buf)
		size = int64(len(buf))
	}
	req, err := http.NewRequestWithContext(r.Context(), method, u.cfg.BaseURL+path, rd)
	if err != nil {
		return apiResult{Status: http.StatusInternalServerError}
	}
	if rd == nil {
		req.Body = http.NoBody
		req.ContentLength = 0
	} else if size >= 0 {
		req.ContentLength = size
	}
	req.Header.Set("Origin", u.cfg.BaseURL)
	if rd != nil {
		req.Header.Set("Content-Type", contentType)
	}
	rec := &recorder{header: http.Header{}}
	u.cfg.API.Handler().ServeHTTP(rec, req)
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	return apiResult{Status: rec.status, Body: rec.buf.Bytes()}
}

// recorder is a minimal http.ResponseWriter that keeps the response.
type recorder struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func (w *recorder) Header() http.Header { return w.header }

func (w *recorder) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}

func (w *recorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.buf.Write(b)
}
