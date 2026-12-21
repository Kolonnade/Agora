package mcp

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/authz"
)

// listedTools lists the tools a key holding scopes is served, as a client
// sees them over the wire.
func listedTools(t *testing.T, scopes []string) []*sdk.Tool {
	t.Helper()
	srv := BuildWithOptions(nil, scopes, "test", nil)
	ct, st := sdk.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "budget"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res.Tools
}

func allScopes() []string {
	var s []string
	for _, sc := range authz.AllScopes {
		s = append(s, string(sc))
	}
	return s
}

// toolTokens estimates a tool's cost in a model's prompt: compact JSON
// characters / 4 (0117).
func toolTokens(t *testing.T, tl *sdk.Tool) int {
	b, err := json.Marshal(tl)
	if err != nil {
		t.Fatal(err)
	}
	return len(b) / 4
}

// ToolBudget is the most a full-scope key's tool list may cost, in tokens
// (chars / 4 of the compact JSON, as a client receives it). It was about
// 15,400 before 0117's trim and 12,450 after. Raise it only on purpose:
// every model turn of every run pays for it. 0126 raised it by 100 for
// list_schedules (about 85 tokens), which is in the manager profile: hosted
// runs on the chat and work profiles don't pay for it. 0137 raised it by
// 300 for create_schedule, update_schedule and delete_schedule (about 285),
// also manager-profile only. 0162 raised it by 50 for their restricted
// field, which kolo sets. 0197 raised it by 50 for the artifact files'
// "file" entry (about 30): it saves retyping a whole page on disk.
const ToolBudget = 13100

func TestToolListBudget(t *testing.T) {
	tools := listedTools(t, allScopes())
	type row struct {
		name string
		n    int
	}
	var rows []row
	total := 0
	for _, tl := range tools {
		n := toolTokens(t, tl)
		total += n
		rows = append(rows, row{tl.Name, n})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].n > rows[j].n })
	var top []string
	for _, r := range rows[:min(10, len(rows))] {
		top = append(top, r.name+" "+itoa(int64(r.n)))
	}
	t.Logf("%d tools, about %d tokens; largest: %s", len(tools), total, strings.Join(top, ", "))
	if total > ToolBudget {
		t.Errorf("the tool list costs about %d tokens, over the budget of %d", total, ToolBudget)
	}
}

// The listing drops additionalProperties: false and null type pairs
// (0117), but calls are still checked against the full schema.
func TestToolListIsLean(t *testing.T) {
	for _, tl := range listedTools(t, allScopes()) {
		b, _ := json.Marshal(tl.InputSchema)
		if strings.Contains(string(b), `"additionalProperties":false`) || strings.Contains(string(b), `"null"`) {
			t.Errorf("%s: %s", tl.Name, b)
		}
	}
	srv := BuildWithOptions(nil, allScopes(), "test", nil)
	ct, st := sdk.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "lean"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "list_rooms", Arguments: map[string]any{"bogus": 1}})
	if err == nil && (res == nil || !res.IsError) {
		t.Errorf("an unknown argument was accepted: %+v", res)
	}
}
