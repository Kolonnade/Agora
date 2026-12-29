package api

// Artifacts (0075): a small hosted web page, its files sent inline (text)
// or as base64, stored in the artifact's own bucket, one version per create
// or update. The page is untrusted HTML and JavaScript, so it is never
// served as the viewer on Agora's origin: /a/{id} (the web UI) frames
// /a/{short id}/c/{token}/index.html, a short-lived signed link whose responses carry a
// CSP sandbox without allow-same-origin (artifact_content.go).

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
)

// Default bounds on one artifact version (ARTIFACT_MAX_FILES,
// ARTIFACT_MAX_BYTES).
const (
	DefaultArtifactMaxFiles = 50
	DefaultArtifactMaxBytes = 25 << 20
)

// ArtifactEntry is the file a browser opens first.
const ArtifactEntry = "index.html"

// ArtifactAccess is what a caller may do with one artifact.
type ArtifactAccess struct {
	View  bool // see it, its files and its versions
	Edit  bool // publish a new version
	Share bool // grant and revoke access (0076); a key also needs artifacts:share
	Owner bool // the owner, or one of the owner's hosted agents
	// Role is "owner", or the best role the caller's grants give: "editor"
	// or "viewer". "" is no access.
	Role string
}

// ArtifactAccessFor decides what p may do with art. This is the one check
// the API, MCP, the /a page and the content links all call.
//
//   - The owner may do anything: the person who owns it, through their
//     session or keys, or one of their hosted agents (whose Person is the
//     owner).
//   - Otherwise the grants decide (0076): a viewer grant gives View, an
//     editor grant View and Edit. Grants count for p's member itself (a
//     person, or an agent as itself, not its owner's grants), the rooms it
//     is in and the teams it is on, as they are now.
//   - Editors also Share when the owner allows it (editors_can_share);
//     never a hosted agent, which shares only its owner's artifacts.
//
// A key limited to particular rooms reaches no artifacts.
func (a *API) ArtifactAccessFor(ctx context.Context, p *authz.Principal, art store.Artifact) (ArtifactAccess, error) {
	if p == nil || (p.IsKey() && p.RoomIDs != nil) {
		return ArtifactAccess{}, nil
	}
	if p.Person() == art.OwnerID() {
		return ArtifactAccess{View: true, Edit: true, Share: true, Owner: true, Role: "owner"}, nil
	}
	role, err := a.st.ArtifactRoleFor(ctx, art.ID, p.MemberID)
	if err != nil {
		return ArtifactAccess{}, err
	}
	switch role {
	case store.ArtifactEditor:
		return ArtifactAccess{View: true, Edit: true, Share: art.EditorsCanShare && !p.IsAgent(), Role: role}, nil
	case store.ArtifactViewer:
		return ArtifactAccess{View: true, Role: role}, nil
	}
	return ArtifactAccess{}, nil
}

// idParam is the {id} in the path as a UUID: links show artifacts and
// messages by their short id (0092), and either form is accepted.
func idParam(r *http.Request) string {
	if id, _, ok := shortid.Resolve(r.PathValue("id")); ok {
		return id
	}
	return r.PathValue("id")
}

// ArtifactURL is an artifact's page on Agora, by its short id (0092).
func (a *API) ArtifactURL(id string) string {
	return strings.TrimSuffix(a.cfg.BaseURL, "/") + "/a/" + shortid.Of(id)
}

// artifact loads the artifact named in the path that the caller may see,
// and what they may do with it. Missing and not allowed are the same 404.
func (a *API) artifact(w http.ResponseWriter, r *http.Request) (store.Artifact, ArtifactAccess, bool) {
	art, err := a.st.GetArtifact(r.Context(), idParam(r))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			notFound(w)
		} else {
			a.fail(w, r, err)
		}
		return art, ArtifactAccess{}, false
	}
	acc, err := a.ArtifactAccessFor(r.Context(), principal(r), art)
	if err != nil {
		a.fail(w, r, err)
		return art, acc, false
	}
	if !acc.View {
		notFound(w)
		return art, acc, false
	}
	return art, acc, true
}

// refuseRoomKey answers 403 for a key limited to particular rooms, which
// cannot use artifacts (ArtifactAccessFor).
func refuseRoomKey(w http.ResponseWriter, p *authz.Principal) bool {
	if p.IsKey() && p.RoomIDs != nil {
		writeErr(w, http.StatusForbidden, "forbidden", "a key limited to particular rooms cannot use artifacts")
		return true
	}
	return false
}

// artifactView is an artifact as the API answers with it.
func (a *API) artifactView(art store.Artifact, files []store.ArtifactFile, version int) map[string]any {
	if files == nil {
		files = []store.ArtifactFile{}
	}
	return map[string]any{"artifact": art, "url": a.ArtifactURL(art.ID), "version": version, "files": files}
}

func (a *API) listArtifacts(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if refuseRoomKey(w, p) {
		return
	}
	list, err := a.st.ArtifactsOwnedBy(r.Context(), p.Person(), int(qint(r, "limit")))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, art := range list {
		out = append(out, map[string]any{"artifact": art, "url": a.ArtifactURL(art.ID), "role": "owner"})
	}
	// ?shared=1 adds the artifacts shared with the caller (0076), after its
	// own, each with the role its grants give.
	if s := r.URL.Query().Get("shared"); s == "1" || s == "true" {
		shared, err := a.st.ArtifactsSharedWith(r.Context(), p.MemberID, p.Person(), int(qint(r, "limit")))
		if err != nil {
			a.fail(w, r, err)
			return
		}
		for _, sa := range shared {
			out = append(out, map[string]any{"artifact": sa.Artifact, "url": a.ArtifactURL(sa.ID), "role": sa.Role})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifacts": out})
}

func (a *API) getArtifact(w http.ResponseWriter, r *http.Request) {
	art, _, ok := a.artifact(w, r)
	if !ok {
		return
	}
	v, ok := artifactVersion(w, r, art)
	if !ok {
		return
	}
	files, err := a.st.ArtifactFiles(r.Context(), art.ID, v)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	versions, err := a.st.ArtifactVersions(r.Context(), art.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := a.artifactView(art, files, v)
	out["versions"] = versions
	writeJSON(w, http.StatusOK, out)
}

// artifactVersion is ?version=, or the current version; one that does not
// exist is a 404.
func artifactVersion(w http.ResponseWriter, r *http.Request, art store.Artifact) (int, bool) {
	s := r.URL.Query().Get("version")
	if s == "" {
		return art.Version, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > art.Version {
		writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("no version %q; this artifact has versions 1 to %d", s, art.Version))
		return 0, false
	}
	return n, true
}

// getArtifactFile sends one file's bytes. It is a download, never a page on
// Agora's origin: Content-Disposition attachment and a CSP sandbox. To view
// an artifact, open its /a/{id} page.
func (a *API) getArtifactFile(w http.ResponseWriter, r *http.Request) {
	art, _, ok := a.artifact(w, r)
	if !ok {
		return
	}
	v, ok := artifactVersion(w, r, art)
	if !ok {
		return
	}
	p := r.URL.Query().Get("path")
	if p == "" {
		p = ArtifactEntry
	}
	f, err := a.st.GetArtifactFile(r.Context(), art.ID, v, p)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("version %d has no file %q", v, p))
			return
		}
		a.fail(w, r, err)
		return
	}
	body, _, err := a.cfg.Assets.OpenObject(r.Context(), art.Bucket, f.ObjectKey)
	if err != nil {
		a.log.Error("artifact file", "artifact", art.ID, "key", f.ObjectKey, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not read the file; try again")
		return
	}
	defer body.Close()
	h := w.Header()
	h.Set("Content-Type", f.ContentType)
	h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(f.Path)}))
	h.Set("X-Artifact-Version", strconv.Itoa(v))
	h.Set("ETag", `"`+f.SHA256+`"`)
	_, _ = io.Copy(w, body)
}

// artifactFileIn is one file of a create or update.
type artifactFileIn struct {
	Path          string  `json:"path"`
	Content       *string `json:"content"`
	ContentBase64 *string `json:"content_base64"`
	ContentType   string  `json:"content_type"`
	// Avatar and Asset are copies Agora makes itself (0090): a member's
	// current avatar (handle or id), or a room file the caller can read
	// (asset id). The bytes never pass through the caller.
	Avatar *string `json:"avatar"`
	Asset  *string `json:"asset"`
}

// newArtifactFile is a checked file of a create or update, ready to store.
type newArtifactFile struct {
	store.ArtifactFile
	data []byte
	// avatar or asset: a copy still to fill in (fillArtifactCopies).
	avatar, asset string
}

// decodeArtifact reads a create or update body. Files come base64-encoded,
// so the body may be larger than the 1 MiB other routes take.
func (a *API) decodeArtifact(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, a.cfg.ArtifactMaxBytes*2+(1<<20))
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("an artifact version is limited to %d bytes", a.cfg.ArtifactMaxBytes))
			return false
		}
		bad(w, "invalid JSON body: "+err.Error())
		return false
	}
	return a.stillAllowed(w, r)
}

// cleanArtifactPath checks a file's path in an artifact: relative, with
// "/" between folders, no empty, "." or ".." parts, and nothing that a URL
// would read differently (?, #, %, \) or that cannot be shown (control
// characters). It returns the reason it is refused, or "".
func cleanArtifactPath(p string) string {
	switch {
	case p == "":
		return "path is required"
	case len(p) > 255:
		return "path is at most 255 bytes"
	case !utf8.ValidString(p):
		return "path must be UTF-8"
	case strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/"):
		return "path must be relative, like index.html or css/site.css, and name a file"
	case strings.ContainsAny(p, `?#%\`):
		return `path cannot contain ?, #, % or \`
	}
	for _, r := range p {
		if unicode.IsControl(r) || r == 0x7f {
			return "path cannot contain control characters"
		}
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part {
			return "path parts cannot be empty, . or .., or start or end with a space"
		}
	}
	return ""
}

// readArtifactFiles checks the files of a create or update and decodes
// their content. Each needs exactly one of content and content_base64; its
// type is content_type, or guessed from the path's extension.
func readArtifactFiles(in []artifactFileIn) ([]newArtifactFile, string) {
	seen := map[string]bool{}
	out := make([]newArtifactFile, 0, len(in))
	for _, f := range in {
		if why := cleanArtifactPath(f.Path); why != "" {
			return nil, fmt.Sprintf("%s (%q)", why, f.Path)
		}
		if seen[f.Path] {
			return nil, fmt.Sprintf("path %q appears twice", f.Path)
		}
		seen[f.Path] = true
		sources := 0
		for _, set := range []bool{f.Content != nil, f.ContentBase64 != nil, f.Avatar != nil, f.Asset != nil} {
			if set {
				sources++
			}
		}
		if sources > 1 {
			return nil, fmt.Sprintf("%s: send one of content, content_base64, avatar or asset", f.Path)
		}
		if f.Avatar != nil || f.Asset != nil {
			if f.ContentType != "" {
				return nil, fmt.Sprintf("%s: a copied avatar or asset keeps its own type; leave content_type out", f.Path)
			}
			nf := newArtifactFile{ArtifactFile: store.ArtifactFile{Path: f.Path}}
			if f.Avatar != nil {
				if nf.avatar = strings.TrimPrefix(strings.TrimSpace(*f.Avatar), "@"); nf.avatar == "" {
					return nil, fmt.Sprintf("%s: avatar is a member's handle or id", f.Path)
				}
			} else if nf.asset = strings.TrimSpace(*f.Asset); nf.asset == "" {
				return nil, fmt.Sprintf("%s: asset is a room file's asset id", f.Path)
			}
			out = append(out, nf)
			continue
		}
		var data []byte
		switch {
		case f.Content != nil:
			data = []byte(*f.Content)
		case f.ContentBase64 != nil:
			b, err := base64.StdEncoding.DecodeString(*f.ContentBase64)
			if err != nil {
				return nil, fmt.Sprintf("%s: content_base64 is not valid base64", f.Path)
			}
			data = b
		default:
			return nil, fmt.Sprintf("%s: content (text), content_base64, avatar (a member's handle) or asset (a room file's asset id) is required", f.Path)
		}
		ct := mime.TypeByExtension(path.Ext(f.Path))
		if f.ContentType != "" {
			n, err := assets.NormalizeType(f.ContentType)
			if err != nil {
				return nil, fmt.Sprintf("%s: content_type must be a MIME type such as text/html", f.Path)
			}
			ct = n
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		sum := sha256.Sum256(data)
		out = append(out, newArtifactFile{ArtifactFile: store.ArtifactFile{Path: f.Path, ContentType: ct, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}, data: data})
	}
	return out, ""
}

// checkArtifactVersion applies the bounds on a version's files: an
// index.html, at most ArtifactMaxFiles files and ArtifactMaxBytes in all.
func (a *API) checkArtifactVersion(w http.ResponseWriter, files []store.ArtifactFile) bool {
	var size int64
	entry := false
	for _, f := range files {
		size += f.Size
		entry = entry || f.Path == ArtifactEntry
	}
	switch {
	case len(files) > a.cfg.ArtifactMaxFiles:
		writeErr(w, http.StatusRequestEntityTooLarge, "too_many_files", fmt.Sprintf("an artifact version has at most %d files; this one would have %d", a.cfg.ArtifactMaxFiles, len(files)))
	case size > a.cfg.ArtifactMaxBytes:
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("an artifact version has at most %d bytes in all; this one would have %d", a.cfg.ArtifactMaxBytes, size))
	case !entry:
		bad(w, "an artifact needs an "+ArtifactEntry+", the page a browser opens first")
	default:
		return true
	}
	return false
}

// checkArtifactText checks a title (required on create) and a description.
func checkArtifactText(w http.ResponseWriter, title, desc *string, create bool) bool {
	if title != nil {
		*title = strings.TrimSpace(*title)
	}
	if (create || title != nil) && (title == nil || !validName(*title, 200)) {
		bad(w, "title is required, up to 200 characters, one line")
		return false
	}
	if desc != nil {
		*desc = strings.TrimSpace(*desc)
		if utf8.RuneCountInString(*desc) > 2000 {
			bad(w, "description is at most 2000 characters")
			return false
		}
	}
	return true
}

// errArtifactStorage is a failed write of an artifact's files.
var errArtifactStorage = errors.New("artifact storage")

// putArtifactFiles stores the new files of version under fresh keys, which
// it sets on each, and returns them for cleanup if the version is not
// recorded.
func (a *API) putArtifactFiles(ctx context.Context, bkt string, version int, files []newArtifactFile) ([]string, func() error) {
	var keys []string
	for i := range files {
		files[i].ObjectKey = assets.ArtifactObjectKey(version, store.NewUUID())
		keys = append(keys, files[i].ObjectKey)
	}
	return keys, func() error {
		for _, f := range files {
			if err := a.cfg.Assets.PutObject(ctx, bkt, f.ObjectKey, f.ContentType, f.data); err != nil {
				return fmt.Errorf("%w: %v", errArtifactStorage, err)
			}
		}
		return nil
	}
}

// dropObjects deletes objects that were stored for a version that was not
// recorded. Best effort: what is left is logged.
func (a *API) dropObjects(ctx context.Context, bkt string, keys []string) {
	for _, k := range keys {
		if err := a.cfg.Assets.DeleteObject(context.WithoutCancel(ctx), bkt, k); err != nil {
			a.log.Error("artifact cleanup", "bucket", bkt, "key", k, "err", err)
		}
	}
}

func (a *API) createArtifact(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if refuseRoomKey(w, p) {
		return
	}
	var in struct {
		Title       *string          `json:"title"`
		Description *string          `json:"description"`
		Files       []artifactFileIn `json:"files"`
		Room        string           `json:"room"`
	}
	if !a.decodeArtifact(w, r, &in) || !checkArtifactText(w, in.Title, in.Description, true) {
		return
	}
	rm, ok := a.artifactRoom(w, r, in.Room)
	if !ok {
		return
	}
	files, why := readArtifactFiles(in.Files)
	if why != "" {
		bad(w, why)
		return
	}
	if !a.fillArtifactCopies(w, r, files) {
		return
	}
	list := make([]store.ArtifactFile, len(files))
	for i, f := range files {
		list[i] = f.ArtifactFile
	}
	if !a.checkArtifactVersion(w, list) {
		return
	}
	id := store.NewUUID()
	bkt, err := a.cfg.Assets.ArtifactBucket(id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	// The bucket comes first, as a room's does: an artifact never exists
	// without its storage.
	if err := a.cfg.Assets.EnsureBucket(r.Context(), bkt); err != nil {
		a.log.Error("create artifact bucket", "bucket", bkt, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not create the artifact's storage; try again")
		return
	}
	keys, put := a.putArtifactFiles(r.Context(), bkt, 1, files)
	for i, f := range files {
		list[i] = f.ArtifactFile
	}
	art, err := a.st.CreateArtifact(r.Context(), store.ArtifactWrite{
		ID: id, OwnerID: p.Person(), Bucket: bkt, Title: in.Title, Description: in.Description,
		By: p.MemberID, KeyID: p.KeyID, Files: list, RoomID: rm.ID,
	}, put)
	if err != nil {
		a.dropObjects(r.Context(), bkt, keys)
		if derr := a.cfg.Assets.DeleteBucket(context.WithoutCancel(r.Context()), bkt); derr != nil {
			a.log.Error("artifact cleanup", "bucket", bkt, "err", derr)
		}
		a.artifactWriteFailed(w, r, err)
		return
	}
	a.audit(r, "artifact.create", "", art.ID)
	if rm.ID != "" {
		a.audit(r, "artifact.share", rm.ID, art.ID+" #"+rm.Slug+" viewer (published in the room)")
	}
	writeJSON(w, http.StatusCreated, a.artifactView(art, list, 1))
}

// artifactRoom resolves the room an artifact is published in (0076), which
// gets a viewer grant: one the caller is in. No room is fine; a room the
// caller is not in is a 404.
func (a *API) artifactRoom(w http.ResponseWriter, r *http.Request, ref string) (store.Room, bool) {
	ref = strings.TrimPrefix(strings.TrimSpace(ref), "#")
	if ref == "" {
		return store.Room{}, true
	}
	p := principal(r)
	rm, err := a.st.RoomFor(r.Context(), ref, p.MemberID)
	if err != nil || !p.AllowsRoom(rm.ID) {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return rm, false
		}
		writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("room: you are not in a room %q", ref))
		return rm, false
	}
	return rm, true
}

// artifactWriteFailed answers a create or update that was not recorded.
func (a *API) artifactWriteFailed(w http.ResponseWriter, r *http.Request, err error) {
	var stale *store.StaleVersionError
	switch {
	case errors.As(err, &stale):
		writeStale(w, stale.Current)
	case errors.Is(err, errArtifactStorage):
		a.log.Error("store artifact", "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not store the artifact's files; try again")
	default:
		a.fail(w, r, err)
	}
}

// writeStale is the 409 for an update from a version that is no longer
// current: someone else published one first.
func writeStale(w http.ResponseWriter, current int) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": map[string]string{"code": "stale_version",
			"message": fmt.Sprintf("this artifact is now at version %d: get it, apply your change to that version, and send base_version %d", current, current)},
		"current_version": current,
	})
}

// editableArtifact is the artifact in the path, for a caller who may change it.
func (a *API) editableArtifact(w http.ResponseWriter, r *http.Request) (store.Artifact, ArtifactAccess, bool) {
	art, acc, ok := a.artifact(w, r)
	if ok && !acc.Edit {
		writeErr(w, http.StatusForbidden, "forbidden", "you can see this artifact but not change it")
		return art, acc, false
	}
	return art, acc, ok
}

func (a *API) updateArtifact(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if _, _, ok := a.editableArtifact(w, r); !ok {
		return
	}
	var in struct {
		BaseVersion int              `json:"base_version"`
		Title       *string          `json:"title"`
		Description *string          `json:"description"`
		Files       []artifactFileIn `json:"files"`
		Remove      []string         `json:"remove"`
		Replace     bool             `json:"replace"`
		Room        string           `json:"room"`
	}
	if !a.decodeArtifact(w, r, &in) || !checkArtifactText(w, in.Title, in.Description, false) {
		return
	}
	art, acc, ok := a.editableArtifact(w, r) // as it is now that the files are here
	if !ok {
		return
	}
	// Publishing in a room shares the artifact with it, so it takes the
	// right to share (an editor without it publishes without the room).
	if strings.TrimSpace(in.Room) != "" && !acc.Share {
		writeErr(w, http.StatusForbidden, "forbidden", "room: only those who can share this artifact can publish it in a room; leave room out")
		return
	}
	rm, ok := a.artifactRoom(w, r, in.Room)
	if !ok {
		return
	}
	newRoom := false
	if rm.ID != "" {
		grants, err := a.st.ArtifactGrants(r.Context(), art.ID)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		newRoom = !slices.ContainsFunc(grants, func(g store.ArtifactGrant) bool { return g.Room != nil && g.Room.ID == rm.ID })
	}
	if in.BaseVersion < 1 {
		bad(w, fmt.Sprintf("base_version is required: the version your change starts from (now %d)", art.Version))
		return
	}
	if in.BaseVersion != art.Version {
		writeStale(w, art.Version)
		return
	}
	files, why := readArtifactFiles(in.Files)
	if why != "" {
		bad(w, why)
		return
	}
	if !a.fillArtifactCopies(w, r, files) {
		return
	}
	// The new version: the files sent, and, unless replace, the base
	// version's other files, which keep their objects.
	sent := map[string]bool{}
	for _, f := range files {
		sent[f.Path] = true
	}
	remove := map[string]bool{}
	for _, rp := range in.Remove {
		remove[rp] = true
	}
	var list []store.ArtifactFile
	if !in.Replace {
		base, err := a.st.ArtifactFiles(r.Context(), art.ID, in.BaseVersion)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		known := map[string]bool{}
		for _, f := range base {
			known[f.Path] = true
			if !sent[f.Path] && !remove[f.Path] {
				list = append(list, f)
			}
		}
		for rp := range remove {
			if !known[rp] {
				bad(w, fmt.Sprintf("remove: version %d has no file %q", in.BaseVersion, rp))
				return
			}
		}
	} else if len(in.Remove) > 0 {
		bad(w, "remove is for keeping the other files; with replace, send the whole version")
		return
	}
	if len(files) == 0 && len(in.Remove) == 0 && in.Title == nil && in.Description == nil {
		bad(w, "nothing to change: send files, remove, title or description")
		return
	}
	next := art.Version + 1
	keys, put := a.putArtifactFiles(r.Context(), art.Bucket, next, files)
	for _, f := range files {
		list = append(list, f.ArtifactFile)
	}
	if !a.checkArtifactVersion(w, list) {
		return
	}
	out, err := a.st.UpdateArtifact(r.Context(), store.ArtifactWrite{
		ID: art.ID, Title: in.Title, Description: in.Description,
		By: p.MemberID, KeyID: p.KeyID, Base: in.BaseVersion, Files: list, RoomID: rm.ID,
	}, put)
	if err != nil {
		a.dropObjects(r.Context(), art.Bucket, keys)
		a.artifactWriteFailed(w, r, err)
		return
	}
	a.audit(r, "artifact.update", "", art.ID+" v"+strconv.Itoa(out.Version))
	if newRoom {
		a.audit(r, "artifact.share", rm.ID, art.ID+" #"+rm.Slug+" viewer (published in the room)")
	}
	files2, err := a.st.ArtifactFiles(r.Context(), art.ID, out.Version)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, a.artifactView(out, files2, out.Version))
}
