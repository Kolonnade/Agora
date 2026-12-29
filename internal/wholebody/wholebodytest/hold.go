// Package wholebodytest sends requests that take their time.
package wholebodytest

import (
	"io"
	"net/http"
	"net/http/httptest"
)

// Hold sends r to h with the first part of its body and returns when h has read
// that. The rest follows with the function it returns, which gives the answer.
// If h answers before, the rest is not needed.
func Hold(h http.Handler, r *http.Request, first string) (finish func(rest string) *httptest.ResponseRecorder) {
	pr, pw := io.Pipe()
	r.Body, r.ContentLength = pr, -1
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(w, r)
		pr.Close()
	}()
	_, _ = io.WriteString(pw, first)
	return func(rest string) *httptest.ResponseRecorder {
		_, _ = io.WriteString(pw, rest)
		pw.Close()
		<-done
		return w
	}
}
