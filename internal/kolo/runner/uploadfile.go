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
// upload_file reads from. A folder inside the workspace or the scratch
// folder is not listed by itself: the agent can replace it with a link, and
// the link's target must not become a root (0256).
func uploadRoots(run *Run) []string {
	var roots []string
	add := func(d string) {
		if d == "" {
			return
		}
		real, err := filepath.EvalSymlinks(d)
		if err != nil {
			real = d
		}
		for _, r := range roots {
			if within(d, r) {
				return
			}
		}
		for _, x := range []string{d, real} {
			if !slices.Contains(roots, x) {
				roots = append(roots, x)
			}
		}
	}
	if ws := run.ws; ws != nil {
		add(ws.Dir)
		add(ws.Scratch)
		add(ws.Outbox)
	}
	for _, d := range []string{run.projectDir, run.repoDir, run.worktree, run.startDir, run.filesDir} {
		add(d)
	}
	return roots
}

// openUpload opens p, a file that is really inside one of roots and not
// denied, and returns its size. The path is checked before and after it is
// opened through the root's handle: the agent may change it meanwhile, and
// what is sent must be what was checked.
func openUpload(p, start string, roots []string, deny confine.Globs) (*os.File, int64, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return nil, 0, errors.New("path is required")
	}
	if !filepath.IsAbs(p) {
		if start == "" {
			return nil, 0, errors.New("give the file's absolute path")
		}
		p = filepath.Join(start, p)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, 0, fmt.Errorf("cannot read %s: %w", p, err)
	}
	i := slices.IndexFunc(roots, func(r string) bool { return within(real, r) })
	if i < 0 {
		return nil, 0, fmt.Errorf("%s is outside your working folders (%s); copy it into your outbox first if your owner wants it shared", p, strings.Join(roots, ", "))
	}
	if deny.Match(real) || deny.Match(p) {
		return nil, 0, fmt.Errorf("%s is on the workspace's deny list (secrets such as .env and keys are never uploaded)", p)
	}
	rel, err := filepath.Rel(roots[i], real)
	if err != nil {
		return nil, 0, err
	}
	root, err := os.OpenRoot(roots[i])
	if err != nil {
		return nil, 0, err
	}
	defer root.Close()
	f, size, err := openRegular(root, rel)
	if err != nil {
		return nil, 0, fmt.Errorf("cannot read %s: %w", p, err)
	}
	if again, err := filepath.EvalSymlinks(real); err != nil || again != real || !isFile(f, real) {
		f.Close()
		return nil, 0, fmt.Errorf("%s changed while it was read; try again", p)
	}
	return f, size, nil
}

// isFile reports whether the open file f is the one at path.
func isFile(f *os.File, path string) bool {
	a, err := f.Stat()
	if err != nil {
		return false
	}
	b, err := os.Lstat(path)
	return err == nil && os.SameFile(a, b)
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
		f, size, err := openUpload(path, start, uploadRoots(run), deny)
		if err != nil {
			return nil, nil, err
		}
		defer f.Close()
		room = strings.TrimSpace(room)
		if room == "" {
			room = orStr(run.Room.Slug, run.Room.ID)
		}
		if room == "" {
			return nil, nil, errors.New("room is required")
		}
		return c.UploadFrom(ctx, room, f, size, orStr(strings.TrimSpace(filename), filepath.Base(f.Name())), strings.TrimSpace(contentType))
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
