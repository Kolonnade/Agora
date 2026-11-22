package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestTaskMove: kolo task move sends one task's PATCH {team, room}, or the
// bulk POST {from, team, status}, and prints what moved and what didn't.
func TestTaskMove(t *testing.T) {
	type req struct {
		Method, Path string
		Body         map[string]any
	}
	var got []req
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, req{r.Method, r.URL.Path, body})
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "PATCH" && r.URL.Path == "/api/v1/tasks/abc":
			w.Write([]byte(`{"task":{"id":"abc","team":"core","room":"dev","title":"Fix it","status":"open"}}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/tasks/move":
			w.Write([]byte(`{"moved":[{"id":"t1","team":"core","room":"dev","title":"One","status":"open"}],
				"skipped":[{"task":{"id":"t2","team":"old","room":"ops","title":"Two","status":"open"},"code":"not_allowed","message":"only the task's creator or the owner of team old can move it"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}

	if code := ta.do("task", "move", "abc", "--team", "core", "--room", "dev"); code != 0 || !strings.Contains(ta.out.String(), "moved: abc") || !strings.Contains(ta.out.String(), "core #dev") {
		t.Fatalf("move: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last.Method != "PATCH" || last.Body["team"] != "core" || last.Body["room"] != "dev" {
		t.Fatalf("move request %+v", last)
	}
	if code := ta.do("task", "move", "--from", "old", "--team", "core", "--status", "open"); code != 0 ||
		!strings.Contains(ta.out.String(), "moved: t1") || !strings.Contains(ta.out.String(), "skipped: t2") || !strings.Contains(ta.out.String(), "1 moved, 1 skipped") {
		t.Fatalf("bulk move: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last.Path != "/api/v1/tasks/move" || last.Body["from"] != "old" || last.Body["team"] != "core" || last.Body["status"] != "open" {
		t.Fatalf("bulk request %+v", last)
	}
	n := len(got)
	for _, args := range [][]string{{"task", "move", "abc"}, {"task", "move", "--team", "core"}, {"task", "move", "abc", "--team", "core", "--status", "open"}, {"task", "move", "abc", "--from", "old", "--team", "core"}} {
		if code := ta.do(args...); code != exitUsage {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if len(got) != n {
		t.Errorf("usage errors sent requests: %+v", got[n:])
	}
}

// TestTaskMoveWorktree: kolo task move-worktree finds the task by the start
// of its id and sends {runner, remote, from_main} (0055).
func TestTaskMoveWorktree(t *testing.T) {
	const id = "1a2b3c4d-0000-4000-8000-000000000001"
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/tasks":
			w.Write([]byte(`{"tasks":[{"id":"` + id + `","title":"Fix it"},{"id":"9a2b3c4d-0000-4000-8000-000000000002","title":"Other 1a2b3c4d"}]}`))
		case r.Method == "POST" && r.URL.Path == "/api/v1/tasks/"+id+"/move-worktree":
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Write([]byte(`{"task":{"id":"` + id + `","team":"core","room":"dev","title":"Fix it","status":"claimed","pipeline_runner":{"name":"mini","moving":true}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ta := newTestApp(t)
	ta.stdin = strings.NewReader(kolotest.Key + "\n")
	if code := ta.do("config", "set", "--url", srv.URL, "--key", "-"); code != 0 {
		t.Fatalf("config set: %d %s", code, ta.errb)
	}
	if code := ta.do("task", "move-worktree", "1a2b3c4d", "--to", "mini", "--remote", "shared"); code != 0 ||
		!strings.Contains(ta.out.String(), "moved to mini: "+id) || !strings.Contains(ta.out.String(), "fetches branch agora/1a2b3c4d from shared") {
		t.Fatalf("move-worktree: %d %s %s", code, ta.out, ta.errb)
	}
	if body["runner"] != "mini" || body["remote"] != "shared" || body["from_main"] != false {
		t.Fatalf("request %+v", body)
	}
	for _, args := range [][]string{{"task", "move-worktree", "1a2b3c4d"}, {"task", "move-worktree", "--to", "mini"},
		{"task", "move-worktree", "1a2b3c4d", "--to", "mini", "--remote", "x", "--from-main"}} {
		if code := ta.do(args...); code != exitUsage {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if code := ta.do("task", "move-worktree", "ffff", "--to", "mini"); code == 0 || !strings.Contains(ta.errb.String(), "no task of yours has an id starting with ffff") {
		t.Errorf("unknown task: %d %s", code, ta.errb)
	}
}
