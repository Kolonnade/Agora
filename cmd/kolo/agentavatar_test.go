package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

func TestAgentsAvatar(t *testing.T) {
	type req struct {
		method, path, ct string
		body             []byte
	}
	var got []req
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+kolotest.Key {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got = append(got, req{r.Method, r.URL.Path, r.Header.Get("Content-Type"), b})
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/agents/sibling/avatar":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"forbidden","message":"with agents:avatar an agent can only change its own avatar; changing another agent's needs agents:manage"}}`))
		case r.Method == "DELETE":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Write([]byte(`{"agent":{"handle":"painter","avatar":"/api/v1/members/x/avatar?v=1"}}`))
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	img := filepath.Join(t.TempDir(), "Face.PNG")
	if err := os.WriteFile(img, []byte("\x89PNG fake"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := ta.do("agents", "avatar", "@painter", img); code != 0 || !strings.Contains(ta.out.String(), "@painter: avatar set") {
		t.Fatalf("file: %d %s %s", code, ta.out, ta.errb)
	}
	if r := got[len(got)-1]; r.method != "PUT" || r.path != "/api/v1/agents/painter/avatar" || r.ct != "image/png" || string(r.body) != "\x89PNG fake" {
		t.Fatalf("file request %+v", r)
	}
	if code := ta.do("agents", "avatar", "painter", "--asset", "A1"); code != 0 {
		t.Fatalf("asset: %d %s", code, ta.errb)
	}
	var in map[string]string
	if r := got[len(got)-1]; r.method != "PUT" || r.ct != "application/json" || json.Unmarshal(r.body, &in) != nil || in["asset_id"] != "A1" {
		t.Fatalf("asset request %+v", r)
	}
	if code := ta.do("agents", "avatar", "painter", "--clear"); code != 0 || !strings.Contains(ta.out.String(), "@painter: avatar removed") ||
		got[len(got)-1].method != "DELETE" {
		t.Fatalf("clear: %d %s %s", code, ta.out, ta.errb)
	}
	// The server's refusal is shown.
	if code := ta.do("agents", "avatar", "sibling", "--clear"); code != 1 || !strings.Contains(ta.errb.String(), "only change its own avatar") {
		t.Fatalf("refused: %d %s", code, ta.errb)
	}
	// Usage mistakes never reach the server.
	n := len(got)
	for _, args := range [][]string{
		{"agents", "avatar", "painter"},
		{"agents", "avatar", "painter", img, "--clear"},
		{"agents", "avatar", "painter", "--asset", "A1", "--clear"},
		{"agents", "avatar", "painter", filepath.Join(t.TempDir(), "face.svg")},
	} {
		if code := ta.do(args...); code != 2 {
			t.Errorf("%q: exit %d %s", args, code, ta.errb)
		}
	}
	if len(got) != n {
		t.Fatalf("usage mistakes sent %d requests", len(got)-n)
	}
}
