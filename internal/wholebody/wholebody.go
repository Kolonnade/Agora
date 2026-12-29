// Package wholebody checks who sends a request when all of it is there.
//
// A server gets a request's headers first, and a client may take its time to
// send the rest. A check made with the headers alone can be out of date when
// the request is carried out: the key was revoked, the person signed out or
// left the room.
package wholebody

import (
	"bytes"
	"context"
	"io"
	"net/http"
)

// Check runs next for a caller it lets in, and answers anyone else itself.
type Check func(next http.Handler) http.Handler

type stillKey struct{}

// Handler runs next for callers that first lets in. A request with a body is
// read, up to limit bytes, and then has to pass again too. Only callers that
// first lets in get to send a body.
//
// A larger body reaches next with its rest still to be read: Complete is false,
// and next has to ask Still when it has read it.
func Handler(first, again Check, limit int64, next http.Handler) http.Handler {
	whole := again(next)
	h := first(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Complete(r) {
			next.ServeHTTP(w, r)
			return
		}
		r2 := *r
		r2.Body = read(r.Body, limit)
		whole.ServeHTTP(w, &r2)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outer, _ := r.Context().Value(stillKey{}).(func() bool)
		still := func() bool {
			if outer != nil && !outer() {
				return false
			}
			ok := false
			again(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ok = true })).ServeHTTP(discard{}, r)
			return ok
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), stillKey{}, still)))
	})
}

// Still reports whether the caller would be let in now, by every Handler that
// the request came through. It is false for a request that came through none.
func Still(r *http.Request) bool {
	still, _ := r.Context().Value(stillKey{}).(func() bool)
	return still != nil && still()
}

// Complete reports whether nothing of the body is still to come: there is
// none, or Handler has read it to its end.
func Complete(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	b, ok := r.Body.(*body)
	return ok && b.complete
}

// body is a request body, the first part of which is in memory.
type body struct {
	io.Reader
	io.Closer
	complete bool
}

func read(rc io.ReadCloser, limit int64) *body {
	var buf bytes.Buffer
	n, err := io.Copy(&buf, io.LimitReader(rc, limit+1))
	b := &body{Reader: &buf, Closer: rc}
	switch {
	case err != nil:
		b.Reader = io.MultiReader(&buf, failed{err})
	case n > limit:
		b.Reader = io.MultiReader(&buf, rc)
	default:
		b.complete = true
	}
	return b
}

type failed struct{ err error }

func (f failed) Read([]byte) (int, error) { return 0, f.err }

// discard is where a check that only asks writes its refusal.
type discard struct{}

func (discard) Header() http.Header         { return http.Header{} }
func (discard) Write(p []byte) (int, error) { return len(p), nil }
func (discard) WriteHeader(int)             {}
