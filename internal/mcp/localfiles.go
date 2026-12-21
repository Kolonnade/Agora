package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Local files in artifacts (0197): an agent publishes a file it has on
// disk by naming it, {"path": "index.html", "file": "plans/index.html"},
// instead of copying its text into content. Agora's server can't read the
// agent's disk, so kolo (the runner's per-run MCP server, and kolo mcp)
// uploads each named file to the room and passes its asset id on; the
// server itself refuses "file".

// FileUploader uploads the local file path to room and returns its asset id.
type FileUploader func(ctx context.Context, room, path string) (string, error)

// fileTools take files with "file" entries.
var fileTools = map[string]bool{"create_artifact": true, "update_artifact": true}

// LocalFiles is middleware that uploads the "file" entries of
// create_artifact and update_artifact calls, directly or through
// agora_call, to the call's room (else defRoom) and turns each into an
// "asset" entry.
func LocalFiles(upload FileUploader, defRoom string) sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			p, ok := req.GetParams().(*sdk.CallToolParamsRaw)
			if !ok {
				return next(ctx, method, req)
			}
			name, args, via := p.Name, p.Arguments, p.Name == "agora_call"
			if via {
				n, a, err := agoraCallArgs(p.Arguments)
				if err != nil {
					return next(ctx, method, req)
				}
				name, args = n, a
			}
			if !fileTools[name] {
				return next(ctx, method, req)
			}
			out, changed, err := uploadFiles(ctx, args, upload, defRoom)
			if err != nil {
				return toolError(fmt.Sprintf("%s: %v", name, err)), nil
			}
			if !changed {
				return next(ctx, method, req)
			}
			if via {
				out, _ = json.Marshal(map[string]any{"tool": name, "arguments": json.RawMessage(out)})
			}
			p.Arguments = out
			return next(ctx, method, req)
		}
	}
}

func uploadFiles(ctx context.Context, raw json.RawMessage, upload FileUploader, defRoom string) (json.RawMessage, bool, error) {
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return raw, false, nil
	}
	files, _ := args["files"].([]any)
	room, _ := args["room"].(string)
	if strings.TrimSpace(room) == "" {
		room = defRoom
	}
	changed := false
	for i, f := range files {
		m, ok := f.(map[string]any)
		if !ok {
			continue
		}
		path, ok := m["file"].(string)
		if !ok {
			continue
		}
		if strings.TrimSpace(path) == "" {
			return nil, false, fmt.Errorf("files[%d]: file is empty", i)
		}
		if room == "" {
			return nil, false, fmt.Errorf("files[%d]: give room, the room to publish in, to send a file from disk", i)
		}
		id, err := upload(ctx, room, path)
		if err != nil {
			return nil, false, fmt.Errorf("files[%d] (%s): %v", i, path, err)
		}
		delete(m, "file")
		m["asset"] = id
		changed = true
	}
	if !changed {
		return raw, false, nil
	}
	out, err := json.Marshal(args)
	return out, true, err
}

// checkNoFile refuses "file" entries on the server, which can't read them.
func checkNoFile(files []artifactFile) error {
	for i, f := range files {
		if f.File != nil {
			return fmt.Errorf("files[%d]: \"file\" (a path on disk) works only through kolo: a hosted agent's run or kolo mcp. Here, send the file as content, content_base64 or a room file's asset id", i)
		}
	}
	return nil
}
