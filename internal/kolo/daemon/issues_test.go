package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
)

// kolo daemon with an issue sync and nothing else (0051): it keeps the
// team's tasks in step with the checkout's issues/ folder on its own, so a
// new issue file gets its task on the next pass.
func TestAgentSyncsIssues(t *testing.T) {
	var mu sync.Mutex
	var tasks []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v1/tasks":
			if r.URL.Query().Get("team") != "core" {
				t.Errorf("team %q", r.URL.Query().Get("team"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"tasks": tasks})
		case r.Method == "POST" && r.URL.Path == "/api/v1/tasks":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			k := map[string]any{"id": "task-" + strconv.Itoa(len(tasks)+1), "title": in["title"], "body": in["body"], "status": "open", "issue": in["issue"],
				"updated_at": "2026-11-21T00:00:00Z"}
			tasks = append(tasks, k)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"task": k})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(tasks)
	}
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, ".git"), 0o700)
	os.MkdirAll(filepath.Join(repo, "issues"), 0o700)
	write := func(n, title string) {
		t.Helper()
		b := "# " + n + " — " + title + "\n\n| | |\n|---|---|\n| **Status** | open |\n\n## Description\n\nIt breaks.\n"
		if err := os.WriteFile(filepath.Join(repo, "issues", n+".md"), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("0001", "First bug")
	d := config.Daemon{Issues: []config.IssueSync{{Team: "core", Repo: repo}}, IssuesEvery: "30ms"}
	if !d.Serves() {
		t.Fatal("a daemon with only an issue sync serves nothing")
	}
	a := &Agent{Profile: "pm", Client: client.New(srv.URL, "agora_test_key"), Config: d, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	waitFor(t, func() bool { return count() == 1 })
	write("0002", "Second bug")
	waitFor(t, func() bool { return count() == 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if tasks[1]["issue"] != "0002" || tasks[1]["title"] != "Second bug" {
		t.Errorf("task %v", tasks[1])
	}
}
