package wholebody

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/wholebody/wholebodytest"
)

// door lets everyone in while it is open, and counts who asks.
type door struct{ shut, asked int }

func (d *door) check(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d.asked++; d.shut > 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestHandler(t *testing.T) {
	var got string
	var complete, still bool
	var d door
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		complete = Complete(r)
		b, err := io.ReadAll(r.Body)
		if got = string(b); err != nil {
			got += " " + err.Error()
		}
		still = Still(r)
	})
	h := Handler(d.check, d.check, 8, next)
	do := func(body io.Reader) int {
		got, complete, still, d.asked = "", false, false, 0
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/", body))
		return w.Code
	}
	for _, x := range []struct {
		body     io.Reader
		got      string
		complete bool
		asked    int // with the one of Still
	}{
		{nil, "", true, 2},
		{strings.NewReader("12345678"), "12345678", true, 3},
		{strings.NewReader("123456789 and more"), "123456789 and more", false, 3},
		{io.MultiReader(strings.NewReader("123"), failed{errors.New("broke off")}), "123 broke off", false, 3},
	} {
		if code := do(x.body); code != 200 || got != x.got || complete != x.complete || !still || d.asked != x.asked {
			t.Errorf("%q: %d %q complete %v still %v asked %d", x.got, code, got, complete, still, d.asked)
		}
	}

	// Nobody who isn't let in gets to send a body.
	d.shut = 1
	if code := do(failed{errors.New("it was read")}); code != 401 || d.asked != 1 {
		t.Errorf("%d, asked %d", code, d.asked)
	}
	// Someone who isn't any more when the rest comes.
	d.shut, got = 0, "not reached"
	finish := wholebodytest.Hold(h, httptest.NewRequest("POST", "/", nil), "123")
	d.shut = 1
	if w := finish("45"); w.Code != 401 || got != "not reached" {
		t.Errorf("%d %q", w.Code, got)
	}
	// A larger body reaches the handler, and Still says no.
	d.shut = 0
	finish = wholebodytest.Hold(h, httptest.NewRequest("POST", "/", nil), "1234567890")
	d.shut = 1
	if finish("x"); got != "1234567890x" || still {
		t.Errorf("%q still %v", got, still)
	}
}

// Still asks every Handler that the request came through, and none is a no.
func TestStillAsksAll(t *testing.T) {
	var outer, inner door
	var still bool
	in := Handler(inner.check, inner.check, 8, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outer.shut = 1
		still = Still(r)
	}))
	Handler(outer.check, outer.check, 8, in).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil))
	if still {
		t.Error("the outer check was not asked")
	}
	if Still(httptest.NewRequest("POST", "/", nil)) {
		t.Error("a request that nobody checked")
	}
}
