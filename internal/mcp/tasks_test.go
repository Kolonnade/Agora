package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// create_task and update_task offer the status-driven fields (0152,
// 0156), and update_task passes a reviewer through.
func TestTaskToolSchemas(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.TeamRoom(alex, "General", blake)
	_, agent := e.AgentKey(alex, "agent")
	cs := connect(t, e, agent)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	props := map[string]string{}
	for _, tl := range res.Tools {
		raw, _ := json.Marshal(tl.InputSchema)
		props[tl.Name] = string(raw)
	}
	for tool, fields := range map[string][]string{
		"create_task": {`"reviewers"`},
		"update_task": {`"reviewer"`, `"reviewers"`, `"waits_on"`},
	} {
		for _, f := range fields {
			if !strings.Contains(props[tool], f) {
				t.Errorf("%s has no %s: %s", tool, f, props[tool])
			}
		}
	}

	var task struct {
		Task struct {
			ID string `json:"id"`
		} `json:"task"`
	}
	json.Unmarshal([]byte(ok(t, call(t, cs, "create_task", map[string]any{"room": rm.Slug, "title": "Review me", "reviewers": []string{"@blake"}}))), &task)
	if s := ok(t, call(t, cs, "update_task", map[string]any{"task_id": task.Task.ID, "status": "needs_review", "reviewer": "@blake"})); !strings.Contains(s, `"reviewer": "blake"`) {
		t.Fatalf("update_task reviewer %s", s)
	}
}
