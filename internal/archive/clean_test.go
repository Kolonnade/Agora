package archive

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

// An archive holds no id of an API key: not the poster's, and not that of
// the runner that holds a task's worktree (0252).
func TestCleanDropsKeyIDs(t *testing.T) {
	task := store.Task{Title: "Ship", PipelineRunner: &store.TaskRunner{ID: "key-1", Name: "mini"}}
	m := store.Message{Via: &store.Via{KeyID: "key-1", Label: "mini"}, Task: &task}
	for _, v := range []any{clean(m), cleanTask(task)} {
		b, err := json.Marshal(v)
		if err != nil || strings.Contains(string(b), "key-1") || !strings.Contains(string(b), "mini") {
			t.Errorf("%s %v", b, err)
		}
	}
	if task.PipelineRunner.ID != "key-1" || m.Via.KeyID != "key-1" {
		t.Error("clean changed its argument")
	}
}
