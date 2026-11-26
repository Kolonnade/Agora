package mcp

import (
	"context"
	"encoding/json"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// leanToolList trims the input schemas tools/list sends (0117): every
// model turn of every run pays for them. It drops
// "additionalProperties": false and turns the optional fields' ["null", T]
// types into T. Only the listing changes: calls are still validated
// against the full schemas the server keeps.
func leanToolList(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		res, err := next(ctx, method, req)
		if err != nil || method != "tools/list" {
			return res, err
		}
		lr, ok := res.(*sdk.ListToolsResult)
		if !ok {
			return res, nil
		}
		out := *lr
		out.Tools = make([]*sdk.Tool, len(lr.Tools))
		for i, t := range lr.Tools {
			c := *t
			c.InputSchema = leanSchema(t.InputSchema)
			out.Tools[i] = &c
		}
		return &out, nil
	}
}

// leanSchema returns a trimmed copy of a JSON schema (the original is
// left alone), or s itself when it can't be copied.
func leanSchema(s any) any {
	b, err := json.Marshal(s)
	if err != nil {
		return s
	}
	var v any
	if json.Unmarshal(b, &v) != nil {
		return s
	}
	return trimSchema(v)
}

func trimSchema(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if ap, ok := x["additionalProperties"].(bool); ok && !ap {
			delete(x, "additionalProperties")
		}
		if ts, ok := x["type"].([]any); ok && len(ts) == 2 {
			for i, t := range ts {
				if t == "null" {
					x["type"] = ts[1-i]
					break
				}
			}
		}
		for k, c := range x {
			x[k] = trimSchema(c)
		}
	case []any:
		for i, c := range x {
			x[i] = trimSchema(c)
		}
	}
	return v
}
