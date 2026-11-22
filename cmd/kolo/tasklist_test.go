package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestTaskListQuery: kolo task list --query sends ?q= (0044) with the
// other filters.
func TestTaskListQuery(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path+"?"+r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"tasks":[{"id":"abc12345","team":"core","room":"dev","title":"#0024 — The board scrolls","status":"open"}]}`))
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("task", "list", "--team", "core", "--status", "open", "--query", "#0024 board"); code != 0 || !strings.Contains(ta.out.String(), "The board scrolls") {
		t.Fatalf("list: %d %s %s", code, ta.out, ta.errb)
	}
	last := got[len(got)-1]
	if !strings.HasPrefix(last, "/api/v1/tasks?") || !strings.Contains(last, "q=%230024+board") ||
		!strings.Contains(last, "team=core") || !strings.Contains(last, "status=open") {
		t.Fatalf("request %q", last)
	}
}
