package mcp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Artifacts (0075): web pages with their files, published by people and
// agents and opened at /a/{id}.

// artifactFile is one file of create_artifact and update_artifact.
type artifactFile struct {
	Path          string  `json:"path" jsonschema:"the file's path in the artifact, e.g. index.html, css/site.css, img/logo.png"`
	Content       *string `json:"content,omitempty" jsonschema:"the file as text (HTML, CSS, JavaScript, JSON, SVG, Markdown)"`
	ContentBase64 *string `json:"content_base64,omitempty" jsonschema:"or: the file as base64, for binary files such as images"`
	ContentType   string  `json:"content_type,omitempty" jsonschema:"MIME type; default from the extension (.html text/html, .css text/css, .js text/javascript, .png image/png)"`
}

const artifactSandbox = " The page runs sandboxed in the viewer's browser: its scripts work, but it has no cookies, cannot call Agora, and can load and fetch only its own files (relative links such as css/site.css or data.json), so put everything it needs in its files, with no CDN links."

func init() {
	type createIn struct {
		Title       string         `json:"title" jsonschema:"up to 200 characters"`
		Description string         `json:"description,omitempty" jsonschema:"a sentence or two on what it is"`
		Files       []artifactFile `json:"files" jsonschema:"its files; one must be index.html, the page that opens"`
	}
	passthrough("create_artifact", "Publish an artifact: a web page with its files (an index.html, plus CSS, scripts, images and data), at most 50 files and 25 MB in all. It belongs to you (a hosted agent's artifacts belong to its owner), and only its owner and their agents can see it. The result's url is its page, /a/{id}, to share; version is 1."+artifactSandbox, "artifacts:write",
		func(in createIn) (string, string, any, error) {
			if len(in.Files) == 0 {
				return "", "", nil, fmt.Errorf("files is required, with an index.html")
			}
			return "POST", "/api/v1/artifacts", map[string]any{"title": in.Title, "description": in.Description, "files": in.Files}, need("title", in.Title)
		})

	type updateIn struct {
		ArtifactID  string         `json:"artifact_id"`
		BaseVersion int            `json:"base_version" jsonschema:"the version your change starts from: the current version, from get_artifact"`
		Files       []artifactFile `json:"files,omitempty" jsonschema:"files to add or replace; the base version's other files are kept"`
		Remove      []string       `json:"remove,omitempty" jsonschema:"paths of the base version's files to drop"`
		Replace     bool           `json:"replace,omitempty" jsonschema:"true: files is the whole new version, and nothing else is kept"`
		Title       *string        `json:"title,omitempty" jsonschema:"a new title"`
		Description *string        `json:"description,omitempty" jsonschema:"a new description"`
	}
	passthrough("update_artifact", "Publish a new version of an artifact. Send the files that change; the rest of base_version's files are kept unless named in remove (or replace is true). If base_version is no longer current (someone else published first), you get 409 stale_version with current_version: call get_artifact, redo your change on that version, and send it again."+artifactSandbox, "artifacts:write",
		func(in updateIn) (string, string, any, error) {
			if in.BaseVersion < 1 {
				return "", "", nil, fmt.Errorf("base_version is required: the artifact's current version, from get_artifact")
			}
			body := map[string]any{"base_version": in.BaseVersion, "files": in.Files, "remove": in.Remove, "replace": in.Replace}
			if in.Title != nil {
				body["title"] = *in.Title
			}
			if in.Description != nil {
				body["description"] = *in.Description
			}
			return "POST", "/api/v1/artifacts/" + esc(in.ArtifactID) + "/versions", body, need("artifact_id", in.ArtifactID)
		})

	type getIn struct {
		ArtifactID string `json:"artifact_id"`
		Version    int    `json:"version,omitempty" jsonschema:"a version's files (default: the current version)"`
	}
	passthrough("get_artifact", "An artifact: title, description, owner, current version, url, the files of a version (path, content_type, size) and its versions with who made each. read_artifact_file reads a file.", "artifacts:read",
		func(in getIn) (string, string, any, error) {
			return "GET", "/api/v1/artifacts/" + esc(in.ArtifactID) + query("version", strconv.Itoa(in.Version)), nil, need("artifact_id", in.ArtifactID)
		})

	passthrough("list_artifacts", "Your artifacts (a hosted agent's: its owner's), the most recently updated first, with each one's url and current version.", "artifacts:read",
		func(none) (string, string, any, error) { return "GET", "/api/v1/artifacts", nil, nil })

	type readIn struct {
		ArtifactID string `json:"artifact_id"`
		Path       string `json:"path,omitempty" jsonschema:"the file's path (default index.html)"`
		Version    int    `json:"version,omitempty" jsonschema:"default: the current version"`
	}
	def("read_artifact_file", "Read one file of an artifact: text (HTML, CSS, JavaScript, JSON, SVG) up to 1 MB as text, other files as base64.", "artifacts:read",
		func(k call, in readIn) (*sdk.CallToolResult, error) {
			if err := need("artifact_id", in.ArtifactID); err != nil {
				return nil, err
			}
			p := in.Path
			if p == "" {
				p = "index.html"
			}
			status, hdr, body, err := k.c.Do(k.ctx, k.auth, "GET", "/api/v1/artifacts/"+esc(in.ArtifactID)+"/file"+query("path", p, "version", strconv.Itoa(in.Version)), nil, nil)
			if err != nil {
				return nil, err
			}
			if status != http.StatusOK {
				return nil, &apiError{status: status, body: strings.TrimSpace(string(body))}
			}
			ct := hdr.Get("Content-Type")
			base := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
			meta := map[string]any{"path": p, "content_type": ct, "size": len(body), "version": hdr.Get("X-Artifact-Version")}
			textual := strings.HasPrefix(base, "text/") || base == "application/json" || strings.HasSuffix(base, "+json") ||
				base == "application/xml" || strings.HasSuffix(base, "+xml") || base == "application/javascript"
			if textual && len(body) <= 1<<20 {
				raw, _ := json.Marshal(meta)
				res := jsonResult(raw)
				res.Content = append(res.Content, &sdk.TextContent{Text: string(body)})
				return res, nil
			}
			meta["content_base64"] = base64.StdEncoding.EncodeToString(body)
			return jsonResult(mustJSON(meta)), nil
		})
}
