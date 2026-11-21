package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/kolotest"
)

// TestTaskWorkRoom: kolo task workroom opens a work room for a batch of a
// team's tasks; task move --room moves one task into a room of its team;
// task update --status-note sets (or clears) a task's status note (0023).
func TestTaskWorkRoom(t *testing.T) {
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
		case r.Method == "POST" && r.URL.Path == "/api/v1/teams/core/rooms":
			w.Write([]byte(`{"room":{"slug":"upload-batch","name":"Upload batch"},"members":[{"handle":"brennan"},{"handle":"paige"},{"handle":"elliot"}],
				"tasks":[{"id":"t1","team":"core","room":"upload-batch","title":"One","status":"open"}],
				"skipped":[{"task":{"id":"t2","team":"core","room":"core","title":"Two","status":"open"},"code":"missing_scope","message":"needs messages:write"}]}`))
		case r.Method == "PATCH" && r.URL.Path == "/api/v1/tasks/abc":
			w.Write([]byte(`{"task":{"id":"abc","team":"core","room":"upload-batch","title":"Fix it","status":"claimed","status_note":"Blocked on S3."}}`))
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

	if code := ta.do("task", "workroom", "--team", "core", "--member", "elliot, @rex", "--task", "t1,t2", "--topic", "Uploads", "Upload", "batch"); code != 0 ||
		!strings.Contains(ta.out.String(), "opened #upload-batch (Upload batch) for team core: @brennan @paige @elliot") ||
		!strings.Contains(ta.out.String(), "moved: t1") || !strings.Contains(ta.out.String(), "skipped: t2") {
		t.Fatalf("workroom: %d %s %s", code, ta.out, ta.errb)
	}
	last := got[len(got)-1]
	if last.Body["name"] != "Upload batch" || last.Body["topic"] != "Uploads" ||
		strings.Join(toStrings(last.Body["members"]), " ") != "elliot @rex" || strings.Join(toStrings(last.Body["tasks"]), " ") != "t1 t2" {
		t.Fatalf("workroom request %+v", last)
	}

	if code := ta.do("task", "move", "abc", "--room", "upload-batch"); code != 0 || !strings.Contains(ta.out.String(), "moved: abc") {
		t.Fatalf("move to room: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last.Method != "PATCH" || last.Body["room"] != "upload-batch" || last.Body["team"] != nil {
		t.Fatalf("move request %+v", last)
	}
	if code := ta.do("task", "update", "abc", "--status-note", "Blocked on S3."); code != 0 || !strings.Contains(ta.out.String(), "note: Blocked on S3.") {
		t.Fatalf("status note: %d %s %s", code, ta.out, ta.errb)
	}
	if last := got[len(got)-1]; last.Body["status_note"] != "Blocked on S3." || len(last.Body) != 1 {
		t.Fatalf("status note request %+v", last)
	}
	if code := ta.do("task", "update", "abc", "--status-note", ""); code != 0 {
		t.Fatalf("clear note: %d %s", code, ta.errb)
	}
	if last := got[len(got)-1]; last.Body["status_note"] != "" {
		t.Fatalf("clear request %+v", last)
	}
	n := len(got)
	for _, args := range [][]string{{"task", "workroom", "Batch"}, {"task", "workroom", "--team", "core"}, {"task", "move", "abc", "--room", "r", "--from", "x"}} {
		if code := ta.do(args...); code != exitUsage {
			t.Errorf("%q: exit %d, want 2 (%s)", args, code, ta.errb)
		}
	}
	if len(got) != n {
		t.Errorf("usage errors sent requests: %+v", got[n:])
	}
}

func toStrings(v any) []string {
	var out []string
	if xs, ok := v.([]any); ok {
		for _, x := range xs {
			s, _ := x.(string)
			out = append(out, s)
		}
	}
	return out
}
