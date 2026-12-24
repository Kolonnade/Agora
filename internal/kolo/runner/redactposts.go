package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// postTools put text an agent wrote where others read it.
var postTools = map[string]bool{
	"post_message": true, "reply": true, "edit_message": true, "post_update": true, "create_task": true, "update_task": true,
	"pin": true, "update_pin": true, "report_progress": true,
}

// redactPosts replaces secrets in what a run posts with these tools, as is
// done with its reply (0263).
func redactPosts(logf func(string, ...any)) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			p, ok := req.GetParams().(*sdk.CallToolParamsRaw)
			if method != "tools/call" || !ok {
				return next(ctx, method, req)
			}
			name := p.Name
			if name == "agora_call" {
				var in struct {
					Tool string `json:"tool"`
				}
				_ = json.Unmarshal(p.Arguments, &in)
				name = in.Tool
			}
			if !postTools[name] {
				return next(ctx, method, req)
			}
			args, kinds := redactJSON(p.Arguments)
			if len(kinds) == 0 {
				return next(ctx, method, req)
			}
			p.Arguments = args
			what := strings.Join(kinds, ", ")
			logf("%s: replaced a secret (%s) before posting", name, what)
			res, err := next(ctx, method, req)
			if r, ok := res.(*sdk.CallToolResult); ok && err == nil {
				r.Content = append(r.Content, &sdk.TextContent{Text: fmt.Sprintf("Note: this text held what looks like a secret (%s). It was replaced before posting.", what)})
			}
			return res, err
		}
	}
}

// redactJSON redacts every string value in raw, and reports the kinds found.
// Without any, raw is returned as it is.
func redactJSON(raw json.RawMessage) (json.RawMessage, []string) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw, nil
	}
	var kinds []string
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			s, k := Redact(v)
			kinds = append(kinds, k...)
			return s
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k])
			}
		}
		return v
	}
	v = walk(v)
	if len(kinds) == 0 {
		return raw, nil
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw, nil
	}
	return out, kinds
}
