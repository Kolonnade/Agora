package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestPrefsGetAndSet(t *testing.T) {
	var patched map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/me/prefs" || r.Header.Get("Authorization") != "Bearer "+kolotest.Key {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		settings := `[{"key":"send_key","description":"The key that sends a message on a keyboard","default":"mod",
			"values":[{"value":"mod","description":"Cmd+Return sends"},{"value":"enter","description":"Return sends"}]}]`
		switch r.Method {
		case "GET":
			w.Write([]byte(`{"member":{"handle":"brennan"},"prefs":{"send_key":"mod"},"settings":` + settings + `}`))
		case "PATCH":
			_ = json.NewDecoder(r.Body).Decode(&patched)
			if patched["send_key"] == "space" {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":{"code":"invalid","message":"send_key must be one of mod|enter|shift|alt"}}`))
				return
			}
			w.Write([]byte(`{"member":{"handle":"brennan"},"prefs":{"send_key":"enter"},"settings":` + settings +
				`,"changed":[{"key":"send_key","from":"mod","to":"enter"}]}`))
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("prefs"); code != 0 || !strings.Contains(ta.out.String(), "send_key = mod") || !strings.Contains(ta.out.String(), "* mod") ||
		!strings.Contains(ta.out.String(), "enter   Return sends") {
		t.Fatalf("prefs: %d %s %s", code, ta.out, ta.errb)
	}
	if code := ta.do("prefs", "set", "send_key=enter"); code != 0 || !strings.Contains(ta.out.String(), "send_key: mod → enter") || patched["send_key"] != "enter" {
		t.Fatalf("prefs set: %d %s %s %v", code, ta.out, ta.errb, patched)
	}
	if code := ta.do("prefs", "set", "send_key=space"); code != 1 || !strings.Contains(ta.errb.String(), "mod|enter|shift|alt") {
		t.Fatalf("bad value: %d %s", code, ta.errb)
	}
	if code := ta.do("prefs", "set", "send_key"); code != 2 {
		t.Fatalf("no value: %d %s", code, ta.errb)
	}
}
