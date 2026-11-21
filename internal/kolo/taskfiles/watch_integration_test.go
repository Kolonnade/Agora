package taskfiles_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/taskfiles"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// TestWatcherFollowsTasks runs a Watcher against a real Agora: creating,
// claiming, updating, cancelling and deleting tasks changes the files.
func TestWatcherFollowsTasks(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake, casey, drew := e.Member("alex"), e.Member("blake"), e.Member("casey"), e.Member("drew")
	rm := e.TeamRoom(alex, "Dev", blake, casey)
	_, key := e.AgentKey(alex, "fizz")

	// A task that exists before the watcher connects is written at start.
	var out struct {
		Task store.Task `json:"task"`
	}
	e.As(blake).Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Write docs", "body": "All of them."}).Expect(t, http.StatusCreated).JSON(t, &out)
	first := out.Task

	root := filepath.Join(t.TempDir(), "tasks")
	w := &taskfiles.Watcher{Client: client.New(e.URL, key), Mirror: &taskfiles.Mirror{Root: root}, Resync: 500 * time.Millisecond, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("watcher: %v", err)
		}
	}()

	read := func(tk store.Task) *taskfiles.File {
		b, err := os.ReadFile(filepath.Join(root, *rm.Team, taskfiles.ShortID(tk.ID)+".md"))
		if err != nil {
			return nil
		}
		f, _ := taskfiles.Parse(b)
		return f
	}
	status := func(tk store.Task, want string) {
		t.Helper()
		tu.Eventually(t, 5*time.Second, "file with status "+want, func() bool {
			f := read(tk)
			return f != nil && f.Fields["status"] == want
		})
	}

	status(first, "open")
	if f := read(first); f.Title != "Write docs" || f.Body != "All of them." || f.TaskID() != first.ID || f.Fields["room"] != "#"+rm.Slug {
		t.Fatalf("file %+v", f)
	}

	// Claimed with the key, then updated and cancelled.
	var task struct {
		Task store.Task `json:"task"`
	}
	e.Bearer(key).Do("POST", "/api/v1/tasks/"+first.ID+"/claim", nil).Expect(t, http.StatusOK).JSON(t, &task)
	status(first, "claimed")
	if f := read(first); f.Fields["claimed by"] != "@alex/fizz" {
		t.Fatalf("claimed by %q", f.Fields["claimed by"])
	}
	e.As(blake).Do("PATCH", "/api/v1/tasks/"+first.ID, map[string]any{"title": "Write the docs", "body": "Most of them."}).Expect(t, http.StatusOK)
	tu.Eventually(t, 5*time.Second, "new title", func() bool {
		f := read(first)
		return f != nil && f.Title == "Write the docs" && f.Body == "Most of them."
	})
	e.As(alex).Do("PATCH", "/api/v1/tasks/"+first.ID, map[string]any{"status": "cancelled"}).Expect(t, http.StatusOK)
	status(first, "cancelled")

	// A task announced in a team room the key's member is not in arrives
	// with no event, at the next full sync.
	other := e.Room(blake, "Ops")
	e.As(blake).Do("PATCH", "/api/v1/rooms/"+other.Slug, map[string]any{"team": *rm.Team}).Expect(t, http.StatusOK)
	e.As(blake).Do("POST", "/api/v1/tasks", map[string]any{"room": other.Slug, "title": "Rotate logs"}).Expect(t, http.StatusCreated).JSON(t, &out)
	status(out.Task, "open")

	// Deleting removes the file. The creator or the team's owner may
	// delete; another team member may not, and a stranger sees no task.
	e.As(casey).Do("DELETE", "/api/v1/tasks/"+out.Task.ID, nil).Expect(t, http.StatusForbidden)
	e.As(drew).Do("DELETE", "/api/v1/tasks/"+out.Task.ID, nil).Expect(t, http.StatusNotFound)
	e.As(blake).Do("DELETE", "/api/v1/tasks/"+first.ID, nil).Expect(t, http.StatusOK)
	tu.Eventually(t, 5*time.Second, "file removed", func() bool { return read(first) == nil })
	if read(out.Task) == nil {
		t.Fatal("the other task's file went too")
	}
	e.As(alex).Do("DELETE", "/api/v1/tasks/"+out.Task.ID, nil).Expect(t, http.StatusOK)
	e.As(alex).Do("GET", "/api/v1/tasks/"+out.Task.ID, nil).Expect(t, http.StatusNotFound)
	tu.Eventually(t, 5*time.Second, "second file removed at the next sync", func() bool { return read(out.Task) == nil })
	// The announcement stays, as an ordinary message.
	var msgs struct {
		Messages []store.Message `json:"messages"`
	}
	e.As(blake).Do("GET", "/api/v1/rooms/"+other.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &msgs)
	if len(msgs.Messages) != 1 || msgs.Messages[0].Task != nil {
		t.Fatalf("announcement after delete %+v", msgs.Messages)
	}
}
