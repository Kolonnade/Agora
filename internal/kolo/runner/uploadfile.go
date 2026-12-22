package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/mcp"
	"github.com/Kolonnade/Karyatid/confine"
)

// upload_file (0197): a hosted agent sends a file it made or found in its
// own folders to a room as its exact bytes, then attaches it to a message
// or publishes it with create_artifact {"path": "index.html", "asset": id}.
// Without it an agent could only pass a file through its own output, so a
// built 166 KB page could not be published at all.

// UploadFileDescription is the local upload_file tool's description.
const UploadFileDescription = "Upload a file from your working folders (the workspace or checkout you run in, your scratch folder or outbox, " +
	"this run's files folder) to a room, as its exact bytes, and get its asset id to attach with post_message. " +
	"To publish a page you have on disk, don't upload it: give create_artifact {\"path\": \"index.html\", \"file\": \"<its path>\"}. " +
	"The type is detected from the name unless you pass content_type. Files on the workspace's deny list (.env, keys) are refused."

type uploadFileIn struct {
	Path        string `json:"path" jsonschema:"the file: absolute, or relative to the folder you started in"`
	Room        string `json:"room,omitempty" jsonschema:"room slug or id (default: this run's room)"`
	Filename    string `json:"filename,omitempty" jsonschema:"display name (default: the file's base name)"`
	ContentType string `json:"content_type,omitempty" jsonschema:"MIME type, e.g. text/html; detected from the name if omitted"`
}

// uploadRoots are the folders a run's agent works in: the only places
// upload_file reads from.
func uploadRoots(run *Run) []string {
	var roots []string
	add := func(d string) {
		if d == "" {
			return
		}
		if real, err := filepath.EvalSymlinks(d); err == nil {
			d = real
		}
		if !slices.Contains(roots, d) {
			roots = append(roots, d)
		}
	}
	if ws := run.ws; ws != nil {
		add(ws.Dir)
		add(ws.Scratch)
		add(ws.Outbox)
	}
	for _, d := range []string{run.startDir, run.projectDir, run.worktree, run.repoDir, run.filesDir} {
		add(d)
	}
	return roots
}

// resolveUpload is p as a real path inside one of roots and not denied.
func resolveUpload(p, start string, roots []string, deny confine.Globs) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("path is required")
	}
	if !filepath.IsAbs(p) {
		if start == "" {
			return "", errors.New("give the file's absolute path")
		}
		p = filepath.Join(start, p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("cannot read %s: %w", p, err)
	}
	inside := false
	for _, r := range roots {
		if within(real, r) {
			inside = true
			break
		}
	}
	if !inside {
		return "", fmt.Errorf("%s is outside your working folders (%s); copy it into your outbox first if your owner wants it shared", p, strings.Join(roots, ", "))
	}
	if deny.Match(real) || deny.Match(p) {
		return "", fmt.Errorf("%s is on the workspace's deny list (secrets such as .env and keys are never uploaded)", p)
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	return real, nil
}

// uploader uploads a file from the run's working folders to a room (the
// run's when room is empty), for upload_file and for create_artifact's
// "file" entries.
type uploader func(ctx context.Context, room, path, filename, contentType string) (*client.Asset, json.RawMessage, error)

func runUploader(c *client.Client, run *Run) uploader {
	return func(ctx context.Context, room, path, filename, contentType string) (*client.Asset, json.RawMessage, error) {
		if run.isUntrusted() {
			return nil, nil, errors.New("files from disk can't be sent after reading third-party content (mail and the like) in this run")
		}
		var deny confine.Globs
		start := run.startDir
		if ws := run.ws; ws != nil {
			deny = append(confine.NewGlobs(ws.Deny), basenamePatterns(ws.Deny)...)
			if start == "" {
				start = ws.Dir
			}
		}
		p, err := resolveUpload(path, start, uploadRoots(run), deny)
		if err != nil {
			return nil, nil, err
		}
		room = strings.TrimSpace(room)
		if room == "" {
			room = orStr(run.Room.Slug, run.Room.ID)
		}
		if room == "" {
			return nil, nil, errors.New("room is required")
		}
		return c.Upload(ctx, room, p, strings.TrimSpace(filename), strings.TrimSpace(contentType))
	}
}

// addLocalFiles registers upload_file on the run's local MCP server, and
// lets create_artifact and update_artifact take "file" entries (0197).
func addLocalFiles(srv *sdk.Server, c *client.Client, run *Run) {
	up := runUploader(c, run)
	sdk.AddTool(srv, &sdk.Tool{Name: "upload_file", Description: UploadFileDescription},
		func(ctx context.Context, _ *sdk.CallToolRequest, in uploadFileIn) (*sdk.CallToolResult, any, error) {
			_, raw, err := up(ctx, in.Room, in.Path, in.Filename, in.ContentType)
			if err != nil {
				return textResult("refused: "+err.Error(), true), nil, nil
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}}, nil, nil
		})
	srv.AddReceivingMiddleware(mcp.LocalFiles(func(ctx context.Context, room, path string) (string, error) {
		a, _, err := up(ctx, room, path, "", "")
		if err != nil {
			return "", err
		}
		return a.ID, nil
	}, orStr(run.Room.Slug, run.Room.ID)))
}
