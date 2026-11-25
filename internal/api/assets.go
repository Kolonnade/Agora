package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/store"
)

func (a *API) listAssets(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	var before time.Time
	if b := r.URL.Query().Get("before"); b != "" {
		before, _ = time.Parse(time.RFC3339Nano, b)
	}
	list, err := a.st.ListAssets(r.Context(), rm.ID, before, int(qint(r, "limit")))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if list == nil {
		list = []store.Asset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"assets": list, "bytes_used": rm.BytesUsed, "bytes_budget": a.cfg.RoomBudget})
}

// cleanFilename keeps a display name safe to show and to put in a
// Content-Disposition header. It never reaches storage.
func cleanFilename(s string) string {
	s = path.Base(strings.ReplaceAll(strings.TrimSpace(s), "\\", "/"))
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' {
			return -1
		}
		return r
	}, s)
	if s == "." || s == "/" || s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) > 200 {
		s = string([]rune(s)[:200])
	}
	return s
}

func (a *API) createAsset(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.writableRoom(w, r)
	if !ok {
		return
	}
	var in struct {
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
		Size        int64  `json:"size"`
	}
	if !decode(w, r, &in) {
		return
	}
	name := cleanFilename(in.Filename)
	if name == "" {
		bad(w, "filename is required")
		return
	}
	ct, err := assets.NormalizeType(in.ContentType)
	if err != nil {
		bad(w, "content_type is required and must be a MIME type, e.g. text/markdown, application/json, image/png, application/pdf, application/zip")
		return
	}
	if in.Size <= 0 {
		bad(w, "size (in bytes) is required")
		return
	}
	if in.Size > a.cfg.MaxFileBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("files are limited to %d bytes", a.cfg.MaxFileBytes))
		return
	}
	if rm.BytesUsed+in.Size > a.cfg.RoomBudget {
		writeErr(w, http.StatusRequestEntityTooLarge, "room_full", "this room has used its storage budget; delete files to make space")
		return
	}
	if a.cfg.DailyUpload > 0 {
		recent, err := a.st.UploadedSince(r.Context(), rm.ID, 24*time.Hour)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if recent+in.Size > a.cfg.DailyUpload {
			writeErr(w, http.StatusRequestEntityTooLarge, "daily_limit",
				fmt.Sprintf("this room may take %d bytes of uploads in 24 hours and has had %d; try again later", a.cfg.DailyUpload, recent))
			return
		}
	}
	p := principal(r)
	as, err := a.st.CreateAsset(r.Context(), rm.ID, p.MemberID, p.KeyID, name, ct, in.Size)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"asset": as,
		"upload": map[string]any{
			"method":  "PUT",
			"url":     strings.TrimSuffix(a.cfg.BaseURL, "/") + "/api/v1/assets/" + as.ID + "/content",
			"headers": map[string]string{"Content-Type": ct},
			"note":    "send the same Authorization header; the body is the raw file bytes",
		},
	})
}

func (a *API) uploadContent(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	as, err := a.st.Asset(r.Context(), r.PathValue("id"))
	if err != nil || as.UploaderID != p.MemberID {
		notFound(w)
		return
	}
	rm, ok := a.roomByID(w, r, as.RoomID)
	if !ok || refuseRetired(w, rm) {
		return
	}
	if as.Status != "pending" {
		writeErr(w, http.StatusConflict, "conflict", "this file was already uploaded")
		return
	}
	if got := assets.BaseType(r.Header.Get("Content-Type")); got != assets.BaseType(as.ContentType) {
		bad(w, "Content-Type must be "+as.ContentType+", the type declared when the upload started")
		return
	}
	if r.ContentLength >= 0 && r.ContentLength != as.Size {
		bad(w, fmt.Sprintf("Content-Length must be %d, the size declared when the upload started", as.Size))
		return
	}
	body := http.MaxBytesReader(w, r.Body, as.Size+1)
	ready, err := a.cfg.Assets.Store(r.Context(), rm.Bucket, as, body)
	if err != nil {
		_ = a.cfg.Assets.Delete(r.Context(), rm.Bucket, as)
		_, _ = a.st.DeleteAsset(r.Context(), as.ID)
		switch {
		case errors.Is(err, assets.ErrSizeMismatch):
			bad(w, fmt.Sprintf("the body was not %d bytes; start the upload again", as.Size))
		case errors.Is(err, assets.ErrNotImage):
			writeErr(w, http.StatusUnprocessableEntity, "type_mismatch", "declared "+as.ContentType+", but the bytes are not an image")
		default:
			a.log.Error("store upload", "asset", as.ID, "err", err)
			writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not store the file; try again")
		}
		return
	}
	out, err := a.st.MarkAssetReady(r.Context(), as.ID, ready, a.cfg.RoomBudget, a.cfg.DailyUpload)
	if err != nil {
		as.Variants = ready.Variants
		_ = a.cfg.Assets.Delete(r.Context(), rm.Bucket, as)
		_, _ = a.st.DeleteAsset(r.Context(), as.ID)
		if errors.Is(err, store.ErrBudget) {
			writeErr(w, http.StatusRequestEntityTooLarge, "room_full", "this room has used its storage budget; delete files to make space")
			return
		}
		if errors.Is(err, store.ErrDailyLimit) {
			writeErr(w, http.StatusRequestEntityTooLarge, "daily_limit", "this room has reached its 24-hour upload limit; try again later")
			return
		}
		a.fail(w, r, err)
		return
	}
	a.audit(r, "asset.upload", as.RoomID, as.ID)
	resp := map[string]any{"asset": out}
	if out.SniffedType != "" && !strings.HasPrefix(assets.BaseType(out.ContentType), "text/") &&
		out.SniffedType != assets.BaseType(out.ContentType) && out.SniffedType != "application/octet-stream" {
		resp["warning"] = "declared " + out.ContentType + " but the bytes look like " + out.SniffedType
	}
	writeJSON(w, http.StatusOK, resp)
}

// asset loads a ready asset the caller may see.
func (a *API) asset(w http.ResponseWriter, r *http.Request) (store.Asset, store.Room, bool) {
	as, err := a.st.Asset(r.Context(), r.PathValue("id"))
	if err != nil || as.Status != "ready" {
		notFound(w)
		return as, store.Room{}, false
	}
	rm, ok := a.roomByID(w, r, as.RoomID)
	return as, rm, ok
}

func (a *API) getAsset(w http.ResponseWriter, r *http.Request) {
	as, _, ok := a.asset(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"asset": as, "download": "/api/v1/assets/" + as.ID + "/content"})
}

// Inline reports whether a stored object may be shown in the page rather than
// downloaded: only raster images whose bytes really are images, and their
// re-encoded variants. Everything else, SVG and HTML included, is an attachment.
func Inline(as store.Asset, variant string) bool {
	if variant != "" {
		return true
	}
	return as.Kind == "image" && assets.IsProcessable(as.ContentType) && strings.HasPrefix(as.SniffedType, "image/") && as.SniffedType != "image/svg+xml"
}

func (a *API) download(w http.ResponseWriter, r *http.Request) {
	as, rm, ok := a.asset(w, r)
	if !ok {
		return
	}
	a.sendAsset(w, r, as, rm.Bucket, "private, max-age=3600", "same-origin")
}

// sendAsset writes a file (or its ?variant) with the headers that keep it
// from running as a page: only real raster images are inline.
func (a *API) sendAsset(w http.ResponseWriter, r *http.Request, as store.Asset, bucket, cacheControl, corp string) {
	variant := r.PathValue("variant")
	if variant != "" {
		found := false
		for _, v := range as.Variants {
			if v.Name == variant {
				found = true
			}
		}
		if !found {
			notFound(w)
			return
		}
	}
	body, info, err := a.cfg.Assets.Open(r.Context(), bucket, as, variant)
	if err != nil {
		notFound(w)
		return
	}
	defer body.Close()
	ct := as.ContentType
	if variant != "" {
		ct = info.ContentType
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("Cache-Control", cacheControl)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src 'self'; style-src 'unsafe-inline'")
	h.Set("Cross-Origin-Resource-Policy", corp)
	h.Set("ETag", `"`+as.SHA256+variant+`"`)
	if info.Size > 0 {
		h.Set("Content-Length", strconv.FormatInt(info.Size, 10))
	}
	disp := "attachment"
	if Inline(as, variant) && r.URL.Query().Get("download") == "" {
		disp = "inline"
	}
	name := as.Filename
	if variant != "" {
		name = strings.TrimSuffix(name, path.Ext(name)) + "-" + variant + ".jpg"
	}
	h.Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": name}))
	if variant == "" && Audio(as.ContentType) {
		// An <audio> player (Safari above all) asks for byte ranges and
		// will not play a file served without them (0120). Recordings are
		// small, so read the file and let ServeContent answer ranges,
		// HEAD and If-None-Match.
		limit := max(a.cfg.MaxFileBytes, 25<<20)
		b, err := io.ReadAll(io.LimitReader(body, limit+1))
		if err == nil && int64(len(b)) <= limit {
			h.Del("Content-Length")
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
			return
		}
	}
	if r.Header.Get("If-None-Match") == h.Get("ETag") {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, body)
}

func (a *API) deleteAsset(w http.ResponseWriter, r *http.Request) {
	as, rm, ok := a.asset(w, r)
	if !ok || refuseRetired(w, rm) {
		return
	}
	if as.UploaderID != principal(r).MemberID && rm.Role != "owner" {
		writeErr(w, http.StatusForbidden, "forbidden", "only the uploader or the room's owner can delete a file")
		return
	}
	// Evict and delete the objects first; the row goes last so a failure
	// leaves a record to retry from.
	if err := a.cfg.Assets.Delete(r.Context(), rm.Bucket, as); err != nil {
		a.log.Error("delete asset objects", "asset", as.ID, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not delete the file; try again")
		return
	}
	if _, err := a.st.DeleteAsset(r.Context(), as.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "asset.delete", as.RoomID, as.ID)
	w.WriteHeader(http.StatusNoContent)
}
