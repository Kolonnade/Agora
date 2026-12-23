package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestInvite: kolo invite and kolo invites (0211).
func TestInvite(t *testing.T) {
	var made []map[string]any
	var deleted []string
	limit, scoped := 100, true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !scoped {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"missing_scope","message":"no","scope":"people:invite"}}`))
			return
		}
		switch {
		case r.Method == "POST" && r.URL.Path == "/api/v1/signup-invites":
			if len(made) >= limit {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":{"code":"invite_limit","message":"you already have the most invites"}}`))
				return
			}
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			made = append(made, b)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"invite":{"id":"%08d-x","note":%q,"max_uses":1,"uses":0,"expires_at":"2099-01-02T03:04:05Z"},"url":"https://a.example/join/c%d"}`, len(made), b["note"], len(made))
		case r.Method == "GET" && r.URL.Path == "/api/v1/signup-invites":
			w.Write([]byte(`{"invites":[
				{"id":"aaaa1111-x","note":"Ada","room":"general","max_uses":1,"uses":0,"expires_at":"2099-01-02T03:04:05Z"},
				{"id":"bbbb2222-x","note":"Bo\u001b[31m","max_uses":1,"uses":1,"expires_at":"2099-01-02T03:04:05Z"},
				{"id":"aaaa3333-x","note":"Cy","max_uses":1,"uses":0,"expires_at":"2001-01-02T03:04:05Z"}]}`))
		case r.Method == "DELETE":
			deleted = append(deleted, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	run := func(want int, args ...string) string {
		t.Helper()
		ta.out.Reset()
		ta.errb.Reset()
		if code := ta.do(args...); code != want {
			t.Fatalf("%q: exit %d, want %d: %s %s", args, code, want, ta.out, ta.errb)
		}
		return ta.out.String() + ta.errb.String()
	}
	// The default profile points nowhere: the one named invites is used.
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	run(0, "config", "set", "--url", "http://127.0.0.1:1", "--key", "-", "--no-verify")
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	run(0, "config", "set", "--profile", "invites", "--url", srv.URL, "--key", "-", "--no-verify")

	file := filepath.Join(t.TempDir(), "friends.txt")
	if err := os.WriteFile(file, []byte("Linus\r\n\n Mary Ann\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := run(0, "invite", "Ada", "--room", "#general", "Grace", "--days", "14", "--file", file)
	if len(made) != 4 || made[3]["note"] != "Mary Ann" || made[0]["room"] != "general" || made[0]["days"] != 14.0 || made[0]["max_uses"] != 1.0 {
		t.Fatalf("requests %+v", made)
	}
	if !strings.Contains(out, "Ada       https://a.example/join/c1") || !strings.Contains(out, "Mary Ann  https://a.example/join/c4") {
		t.Errorf("output:\n%s", out)
	}
	for _, args := range [][]string{{"invite"}, {"invite", " "}, {"invite", "Ada", "ada"}, {"invite", "a\nb"}, {"invite", "Ada", "--days", "0"},
		{"invites", "delete", "aaaa1111"}, {"invites", "revoke"}, {"invites", "revoke", "aa"}} {
		run(exitUsage, args...)
	}
	if len(made) != 4 {
		t.Errorf("usage errors made invites: %+v", made[4:])
	}
	// The limit is reached part way: what was made is still shown.
	limit = 5
	if out := run(1, "invite", "Zed", "Yan"); !strings.Contains(out, "join/c5") || !strings.Contains(out, "made 1 of 2") {
		t.Errorf("part way: %s", out)
	}
	var js struct{ Invites []struct{ Name, URL string } }
	limit = 6
	if err := json.Unmarshal([]byte(run(0, "invite", "Kim", "--json")), &js); err != nil || len(js.Invites) != 1 || js.Invites[0].Name != "Kim" {
		t.Errorf("json %v %+v", err, js)
	}

	out = run(0, "invites")
	if strings.Contains(out, "\x1b") || strings.Contains(out, "/join/") || !strings.Contains(out, "aaaa1111  Ada") || strings.Count(out, "expired") != 1 || strings.Count(out, "used") != 1 {
		t.Errorf("list:\n%q", out)
	}
	run(1, "invites", "revoke", "aaaa")     // two start so
	run(1, "invites", "revoke", "bbbb2222") // used
	run(1, "invites", "revoke", "zzzz")
	if len(deleted) != 0 {
		t.Fatalf("deleted %v", deleted)
	}
	if out := run(0, "invites", "revoke", "aaaa1"); !strings.Contains(out, "invite for Ada") || len(deleted) != 1 || deleted[0] != "/api/v1/signup-invites/aaaa1111-x" {
		t.Errorf("%s %v", out, deleted)
	}
	scoped = false
	if out := run(1, "invite", "Ada"); !strings.Contains(out, "Invites choice") {
		t.Errorf("no scope: %s", out)
	}
	run(1, "--profile", "default", "invites") // a named profile is respected
}
