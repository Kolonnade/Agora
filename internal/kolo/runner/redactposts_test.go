package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// What an agent posts with a tool is checked like its reply (0263).
func TestPostsAreRedacted(t *testing.T) {
	const key = "ghp_q7Zk2mW9xT4vB8nL1pR6sD3fG5hJ0aYcQ2wE" // made up
	var got string
	logged := 0
	srv := sdk.NewServer(&sdk.Implementation{Name: "t"}, nil)
	for _, n := range []string{"post_message", "agora_call", "create_artifact"} {
		srv.AddTool(&sdk.Tool{Name: n, InputSchema: json.RawMessage(`{"type":"object"}`)},
			func(_ context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				got = string(req.Params.Arguments)
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "done"}}}, nil
			})
	}
	srv.AddReceivingMiddleware(redactPosts(func(string, ...any) { logged++ }))
	a, b := sdk.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, a, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "c"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	for _, c := range []struct {
		name string
		args any
		kept bool
	}{
		{"post_message", map[string]any{"body": "the key is " + key, "n": 12345678901234567}, false},
		{"agora_call", map[string]any{"tool": "create_task", "arguments": map[string]any{"title": "x", "body": key}}, false},
		{"agora_call", map[string]any{"tool": "reply", "arguments": `{"body":"` + key + `"}`}, false},
		{"create_artifact", map[string]any{"html": key}, true},
	} {
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: c.name, Arguments: c.args})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, key) != c.kept {
			t.Errorf("%s: %s", c.name, got)
		}
		if told := len(res.Content) == 2; told == c.kept {
			t.Errorf("%s: the agent was told: %v", c.name, told)
		}
		if c.name == "post_message" && !strings.Contains(got, "12345678901234567") {
			t.Errorf("a number changed: %s", got)
		}
	}
	if _, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: "post_message", Arguments: map[string]any{"body": "hello <b> & co"}}); err != nil || !strings.Contains(got, "hello") {
		t.Errorf("%s %v", got, err)
	}
	if logged != 3 {
		t.Errorf("%d log lines, want 3", logged)
	}
}
