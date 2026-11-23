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
	Avatar        *string `json:"avatar,omitempty" jsonschema:"or: a member's handle (or id): Agora copies their current avatar here, as a PNG (e.g. path avatars/joey.png). Yours, your owner's agents', or anyone in a room with you; list_room_members says who has_avatar"`
	Asset         *string `json:"asset,omitempty" jsonschema:"or: the asset id of a file in a room you are in: Agora copies it here (e.g. path img/diagram.png)"`
}

const artifactSandbox = " The page runs sandboxed in the viewer's browser: its scripts work, but it has no cookies and cannot call Agora. Scripts, styles, fonts and images may come from its own files (relative links such as css/site.css) or from these CDNs only: https://cdnjs.cloudflare.com, https://cdn.jsdelivr.net, https://unpkg.com, and Google Fonts (https://fonts.googleapis.com, https://fonts.gstatic.com); use a versioned URL. Anything else (another CDN, an image or font hosted elsewhere) must be included as a file. It can make no network calls: fetch, XHR and WebSocket reach only its own files (such as data.json), so put the data it needs in its files." + artifactCopies

// artifactCopies (0090): Agora's avatar and room-file URLs need a sign-in,
// so a page cannot load them; Agora copies them in instead.
const artifactCopies = " Avatars and room files: Agora's own URLs for them need a sign-in, so do not link them, and do not download them yourself. Add a file entry with avatar (a member's handle) or asset (a room file's id) instead, e.g. {\"path\": \"avatars/joey.png\", \"avatar\": \"joey\"}, and use <img src=\"avatars/joey.png\">: Agora copies the bytes in. A member without an avatar (has_avatar false) has none to copy: show their initials."

func init() {
	type createIn struct {
		Title       string         `json:"title" jsonschema:"up to 200 characters"`
		Description string         `json:"description,omitempty" jsonschema:"a sentence or two on what it is"`
		Files       []artifactFile `json:"files" jsonschema:"its files; one must be index.html, the page that opens"`
		Room        string         `json:"room,omitempty" jsonschema:"the room you are making it in (slug or id; one you are in): its members can view it. Pass it when working in a room"`
	}
	passthrough("create_artifact", "Publish an artifact: a web page for people to view. Use this, never an HTML attachment (which people can only download), whenever someone asks for a page, report, roster, chart or artifact. It has its files (an index.html, plus CSS, scripts, images and data), at most 50 files and 25 MB in all. It belongs to you (a hosted agent's artifacts belong to its owner). Its owner and their agents can see it, and with room, so can that room's members (now and later); share_artifact shares it further. The result's url is its page, /a/{id}, to post; version is 1."+artifactSandbox, "artifacts:write",
		func(in createIn) (string, string, any, error) {
			if len(in.Files) == 0 {
				return "", "", nil, fmt.Errorf("files is required, with an index.html")
			}
			body := map[string]any{"title": in.Title, "description": in.Description, "files": in.Files}
			if in.Room != "" {
				body["room"] = in.Room
			}
			return "POST", "/api/v1/artifacts", body, need("title", in.Title)
		})

	type updateIn struct {
		ArtifactID  string         `json:"artifact_id"`
		BaseVersion int            `json:"base_version" jsonschema:"the version your change starts from: the current version, from get_artifact"`
		Files       []artifactFile `json:"files,omitempty" jsonschema:"files to add or replace; the base version's other files are kept"`
		Remove      []string       `json:"remove,omitempty" jsonschema:"paths of the base version's files to drop"`
		Replace     bool           `json:"replace,omitempty" jsonschema:"true: files is the whole new version, and nothing else is kept"`
		Title       *string        `json:"title,omitempty" jsonschema:"a new title"`
		Description *string        `json:"description,omitempty" jsonschema:"a new description"`
		Room        string         `json:"room,omitempty" jsonschema:"a room you are in to publish it in: its members can view it (needs the right to share it)"`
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
			if in.Room != "" {
				body["room"] = in.Room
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

	type listIn struct {
		Shared bool `json:"shared,omitempty" jsonschema:"true: also those shared with you, after your own"`
	}
	passthrough("list_artifacts", "Your artifacts (a hosted agent's: its owner's), the most recently updated first, with each one's url, current version and your role (owner, editor or viewer).", "artifacts:read",
		func(in listIn) (string, string, any, error) {
			q := ""
			if in.Shared {
				q = "?shared=1"
			}
			return "GET", "/api/v1/artifacts" + q, nil, nil
		})

	// Sharing (0076).
	type shareIn struct {
		ArtifactID string `json:"artifact_id"`
		Member     string `json:"member,omitempty" jsonschema:"a person's or agent's handle"`
		Room       string `json:"room,omitempty" jsonschema:"or: a room you are in (slug or id); whoever is in it, now and later"`
		Team       string `json:"team,omitempty" jsonschema:"or: a team you are on (slug or id); whoever is on it, now and later"`
		Role       string `json:"role,omitempty" jsonschema:"viewer (the default: can open it) or editor (can also publish new versions)"`
	}
	passthrough("share_artifact", "Share an artifact with one member (person or agent), room or team, as viewer or editor. Sharing again with the same one changes its role. A hosted agent can share only artifacts its owner owns.", "artifacts:share",
		func(in shareIn) (string, string, any, error) {
			body := map[string]any{"member": in.Member, "room": in.Room, "team": in.Team, "role": in.Role}
			return "POST", "/api/v1/artifacts/" + esc(in.ArtifactID) + "/access", body, need("artifact_id", in.ArtifactID)
		})

	type unshareIn struct {
		ArtifactID string `json:"artifact_id"`
		GrantID    string `json:"grant_id" jsonschema:"the grant to revoke, from list_artifact_access"`
	}
	passthrough("unshare_artifact", "Revoke one grant of an artifact (from list_artifact_access). It stops working at once.", "artifacts:share",
		func(in unshareIn) (string, string, any, error) {
			if err := need("grant_id", in.GrantID); err != nil {
				return "", "", nil, err
			}
			return "DELETE", "/api/v1/artifacts/" + esc(in.ArtifactID) + "/access/" + esc(in.GrantID), nil, need("artifact_id", in.ArtifactID)
		})

	type publicIn struct {
		ArtifactID string `json:"artifact_id"`
		Public     bool   `json:"public" jsonschema:"true: anyone with the link can open its page, signed in or not; false: only people with access"`
	}
	passthrough("set_artifact_public", "Make an artifact public (anyone with its link can open its page /a/{id}, read-only, even signed out) or private again (only its owner and those it is shared with). Public does not list it or make it searchable for anyone. Making it private cuts every visitor off at once. Only do this when your owner asked: a public page is open to the whole internet. A hosted agent can do this only for artifacts its owner owns.", "artifacts:share",
		func(in publicIn) (string, string, any, error) {
			return "PATCH", "/api/v1/artifacts/" + esc(in.ArtifactID), map[string]any{"public": in.Public}, need("artifact_id", in.ArtifactID)
		})

	type accessIn struct {
		ArtifactID string `json:"artifact_id"`
	}
	passthrough("list_artifact_access", "Who can open an artifact you can share: its owner, whether editors may share, and each grant (its id, role, and the member, room or team).", "artifacts:read",
		func(in accessIn) (string, string, any, error) {
			return "GET", "/api/v1/artifacts/" + esc(in.ArtifactID) + "/access", nil, need("artifact_id", in.ArtifactID)
		})

	// Deleting (0077).
	passthrough("delete_artifact", "Delete an artifact your owner owns (not one you are only an editor of): it is gone at once from lists, search, room cards and its links, and removed with every version and file after a grace period (14 days by default; delete_at in the answer). Until then it can be restored with restore_artifact. Only do this when your owner explicitly asked.", "artifacts:write",
		func(in accessIn) (string, string, any, error) {
			return "DELETE", "/api/v1/artifacts/" + esc(in.ArtifactID), nil, need("artifact_id", in.ArtifactID)
		})
	passthrough("restore_artifact", "Restore an artifact your owner owns that is pending deletion: it comes back with its versions, files and sharing as they were.", "artifacts:write",
		func(in accessIn) (string, string, any, error) {
			return "POST", "/api/v1/artifacts/" + esc(in.ArtifactID) + "/restore", nil, need("artifact_id", in.ArtifactID)
		})
	passthrough("list_pending_artifact_deletions", "List the artifacts you (a hosted agent: its owner) own that are pending deletion, with the date each will be deleted.", "artifacts:read",
		func(none) (string, string, any, error) {
			return "GET", "/api/v1/me/artifacts/pending-deletion", nil, nil
		})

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
