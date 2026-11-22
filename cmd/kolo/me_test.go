package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestMeSet(t *testing.T) {
	var patched map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/me" || r.Method != "PATCH" || r.Header.Get("Authorization") != "Bearer "+kolotest.Key {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		patched = nil
		_ = json.NewDecoder(r.Body).Decode(&patched)
		if patched["handle"] == "admin" {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"code":"reserved_handle","message":"@admin is reserved; choose another handle"}}`))
			return
		}
		w.Write([]byte(`{"member":{"name":"Bren","handle":"bren"},"changed":[{"field":"name","from":"Brennan","to":"Bren"},{"field":"handle","from":"brennan","to":"bren"}]}`))
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("me", "set", "--name", "Bren", "--handle", "@bren"); code != 0 || patched["name"] != "Bren" || patched["handle"] != "bren" ||
		!strings.Contains(ta.out.String(), "name: Brennan → Bren") || !strings.Contains(ta.out.String(), "handle: @brennan → @bren (@brennan stays reserved") {
		t.Fatalf("me set: %d %s %s %v", code, ta.out, ta.errb, patched)
	}
	if code := ta.do("me", "set", "--handle", "admin"); code != 1 || !strings.Contains(ta.errb.String(), "reserved") {
		t.Fatalf("reserved: %d %s", code, ta.errb)
	}
	if code := ta.do("me", "set"); code != 2 {
		t.Fatalf("nothing to set: %d %s", code, ta.errb)
	}
	if code := ta.do("me", "rename"); code != 2 {
		t.Fatalf("unknown subcommand: %d", code)
	}
}
