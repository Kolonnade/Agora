package web

// Artifacts (0075): /a/new publishes one from a pasted page or uploaded
// files, and /a/{id} shows one in a sandboxed frame with a form for a new
// version. Both go through the REST API like every other change. The list
// of artifacts and the cards in rooms are 0078.

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// artifactForm is the publish form, on /a/new and (for a new version) on
// /a/{id}.
type artifactForm struct {
	Action      string
	Title       string
	Description string
	HTML        string
	BaseVersion int
	Error       string
	MaxFiles    int
	MaxBytes    int64
}

// Next is the version the form publishes.
func (f artifactForm) Next() int { return f.BaseVersion + 1 }

// artifactVersionView is one row of the versions list.
type artifactVersionView struct {
	N     int
	By    store.ArtifactMember
	At    string
	Files int
	Size  int64
	Shown bool
}

// artifactData is the /a/{id} page.
type artifactData struct {
	A        store.Artifact
	Version  int // the version shown
	Current  bool
	Frame    string // the content link for the frame
	Files    []store.ArtifactFile
	Versions []artifactVersionView
	Updated  string
	CanEdit  bool
	Form     artifactForm
}

func (u *UI) newArtifactForm(action string) artifactForm {
	c := u.cfg.API.Config()
	return artifactForm{Action: action, MaxFiles: c.ArtifactMaxFiles, MaxBytes: c.ArtifactMaxBytes}
}

func (u *UI) artifactNew(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderArtifactNew(w, r, v, http.StatusOK, u.newArtifactForm("/a"))
}

func (u *UI) renderArtifactNew(w http.ResponseWriter, r *http.Request, v *viewer, status int, f artifactForm) {
	side, _, err := u.sidebar(r.Context(), v, "", "artifacts")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	u.render(w, r, status, "artifact_new", &page{Title: "New artifact · Agora", Me: &v.M, Side: side, Heading: "New artifact", Data: f})
}

// readArtifactForm reads the publish form: the pasted page becomes
// index.html, and each uploaded file keeps its name. Types come from the
// names, as the API guesses them.
func (u *UI) readArtifactForm(w http.ResponseWriter, r *http.Request, f *artifactForm) ([]map[string]any, error) {
	limit := u.cfg.API.Config().ArtifactMaxBytes + 1<<20
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := r.ParseMultipartForm(limit); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, fmt.Errorf("these files are larger than an artifact may be (%s in all)", humanSize(f.MaxBytes))
		}
		return nil, errors.New("the form could not be read; try again")
	}
	f.Title = strings.TrimSpace(r.FormValue("title"))
	f.Description = strings.TrimSpace(r.FormValue("description"))
	f.HTML = r.FormValue("html")
	f.BaseVersion, _ = strconv.Atoi(r.FormValue("base_version"))
	var files []map[string]any
	if strings.TrimSpace(f.HTML) != "" {
		files = append(files, map[string]any{"path": api.ArtifactEntry, "content": f.HTML})
	}
	if r.MultipartForm != nil {
		for _, fh := range r.MultipartForm.File["files"] {
			name := path.Base(strings.ReplaceAll(fh.Filename, "\\", "/"))
			if name == api.ArtifactEntry && strings.TrimSpace(f.HTML) != "" {
				return nil, errors.New("you pasted a page and uploaded an index.html too; use one of them")
			}
			fd, err := fh.Open()
			if err != nil {
				return nil, errors.New("an uploaded file could not be read; try again")
			}
			b, err := io.ReadAll(fd)
			fd.Close()
			if err != nil {
				return nil, errors.New("an uploaded file could not be read; try again")
			}
			files = append(files, map[string]any{"path": name, "content_base64": base64.StdEncoding.EncodeToString(b)})
		}
	}
	return files, nil
}

func (u *UI) createArtifact(w http.ResponseWriter, r *http.Request, v *viewer) {
	f := u.newArtifactForm("/a")
	files, err := u.readArtifactForm(w, r, &f)
	if err == nil && len(files) == 0 {
		err = errors.New("paste a page, or choose its files (one named index.html)")
	}
	if err != nil {
		f.Error = err.Error()
		u.renderArtifactNew(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	res := u.apiCall(r, "POST", "/api/v1/artifacts", map[string]any{"title": f.Title, "description": f.Description, "files": files})
	if !res.OK() {
		f.Error = res.Message()
		u.renderArtifactNew(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	var out struct {
		Artifact store.Artifact `json:"artifact"`
	}
	_ = res.Decode(&out)
	http.Redirect(w, r, "/a/"+url.PathEscape(out.Artifact.ID), http.StatusSeeOther)
}

// artifactFor loads the artifact in the path if v may see it.
func (u *UI) artifactFor(r *http.Request, v *viewer) (store.Artifact, api.ArtifactAccess, error) {
	art, err := u.st.GetArtifact(r.Context(), r.PathValue("id"))
	if err != nil {
		return art, api.ArtifactAccess{}, err
	}
	acc, err := u.cfg.API.ArtifactAccessFor(r.Context(), &authz.Principal{MemberID: v.M.ID, Handle: v.M.Handle, OwnerID: v.M.OwnerID}, art)
	if err == nil && !acc.View {
		err = store.ErrNotFound
	}
	return art, acc, err
}

func (u *UI) artifactPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	art, acc, err := u.artifactFor(r, v)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	f := u.newArtifactForm("/a/" + art.ID)
	f.BaseVersion, f.Title, f.Description = art.Version, art.Title, art.Description
	u.renderArtifact(w, r, v, http.StatusOK, art, acc, f)
}

func (u *UI) renderArtifact(w http.ResponseWriter, r *http.Request, v *viewer, status int, art store.Artifact, acc api.ArtifactAccess, f artifactForm) {
	ver := art.Version
	if s := r.URL.Query().Get("version"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > art.Version {
			u.notFound(w, r)
			return
		}
		ver = n
	}
	files, err := u.st.ArtifactFiles(r.Context(), art.ID, ver)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	versions, err := u.st.ArtifactVersions(r.Context(), art.ID)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	side, _, err := u.sidebar(r.Context(), v, "", "artifacts")
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	d := artifactData{A: art, Version: ver, Current: ver == art.Version, Files: files,
		Frame: u.cfg.API.ArtifactContentURL(art.ID, ver, v.M.ID), Updated: instructionTime(art.UpdatedAt, v), CanEdit: acc.Edit, Form: f}
	for _, x := range versions {
		d.Versions = append(d.Versions, artifactVersionView{N: x.Version, By: x.CreatedBy, At: instructionTime(x.CreatedAt, v), Files: x.Files, Size: x.Size, Shown: x.Version == ver})
	}
	u.render(w, r, status, "artifact", &page{Title: art.Title + " · Agora", Me: &v.M, Side: side, Heading: art.Title, Data: d})
}

func (u *UI) updateArtifact(w http.ResponseWriter, r *http.Request, v *viewer) {
	art, acc, err := u.artifactFor(r, v)
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	f := u.newArtifactForm("/a/" + art.ID)
	files, err := u.readArtifactForm(w, r, &f)
	if err == nil && len(files) == 0 && f.Title == art.Title && f.Description == art.Description {
		err = errors.New("nothing to publish: paste a page, choose files, or change the title or description")
	}
	if err != nil {
		f.Error = err.Error()
		u.renderArtifact(w, r, v, http.StatusUnprocessableEntity, art, acc, f)
		return
	}
	body := map[string]any{"base_version": f.BaseVersion, "files": files}
	if f.Title != "" && f.Title != art.Title {
		body["title"] = f.Title
	}
	if f.Description != art.Description {
		body["description"] = f.Description
	}
	res := u.apiCall(r, "POST", "/api/v1/artifacts/"+url.PathEscape(art.ID)+"/versions", body)
	if !res.OK() {
		f.Error = res.Message()
		if res.Status == http.StatusConflict {
			f.Error = "Someone published a new version while you were working. This page now shows it; send your change again if it still applies."
			if fresh, err := u.st.GetArtifact(r.Context(), art.ID); err == nil {
				art = fresh
			}
		}
		f.BaseVersion = art.Version
		u.renderArtifact(w, r, v, http.StatusUnprocessableEntity, art, acc, f)
		return
	}
	http.Redirect(w, r, "/a/"+url.PathEscape(art.ID), http.StatusSeeOther)
}
