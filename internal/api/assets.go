package api

import (
	"bytes"
	"context"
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
	"github.com/Kolonnade/Poikile/process/clean"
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
	// Two uploads of one asset can begin; only one at a time stores or removes
	// its content.
	mine := false
	begin := func() bool {
		if !mine {
			_, busy := a.storing.LoadOrStore(as.ID, true)
			mine = !busy
		}
		return mine
	}
	defer func() {
		if mine {
			a.storing.Delete(as.ID)
		}
	}()
	// discard removes what an upload that failed leaves behind, but not a file
	// that another one has finished.
	bkt := rm.Bucket
	discard := func(ready store.Ready) {
		if !begin() {
			return
		}
		ctx := context.WithoutCancel(r.Context())
		_, _ = a.st.DeletePendingAsset(ctx, as.ID)
		if _, err := a.st.Asset(ctx, as.ID); errors.Is(err, store.ErrNotFound) {
			as.Variants = ready.Variants
			_ = a.cfg.Assets.Delete(ctx, bkt, as)
		}
	}
	answered := false
	body := http.MaxBytesReader(w, r.Body, as.Size+1)
	ready, err := a.cfg.Assets.Store(r.Context(), bkt, as, body, func() bool {
		// All of it is here, and nothing is stored yet.
		answered = true
		if !a.stillAllowed(w, r) {
			return false
		}
		if rm, ok = a.roomByID(w, r, as.RoomID); !ok || refuseRetired(w, rm) {
			return false
		}
		if !begin() {
			writeErr(w, http.StatusConflict, "conflict", "this file is being uploaded already")
			return false
		}
		if now, err := a.st.Asset(r.Context(), as.ID); err != nil || now.Status != "pending" {
			writeErr(w, http.StatusConflict, "conflict", "this file was already uploaded")
			return false
		}
		answered = false
		return true
	})
	if answered {
		return // an upload that never finished is removed after a day
	}
	if err != nil {
		discard(ready)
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
		discard(ready)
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
	a.sendAsset(w, r, as, rm.Bucket, "private, max-age=3600", "same-origin", false)
}

// sendAsset writes a file (or its ?variant) with the headers that keep it
// from running as a page: only real raster images are inline.
//
// public: anyone may download it. A photo, video or recording then comes
// without the data that says where and with what it was made (0242). A photo
// that can't be cleaned, such as HEIC, comes in its display size, or not at
// all.
func (a *API) sendAsset(w http.ResponseWriter, r *http.Request, as store.Asset, bucket, cacheControl, corp string, public bool) {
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
	public = public && variant == "" // the variants have no such data
	if public {
		h.Set("ETag", `"`+as.SHA256+`-clean"`)
	} else if info.Size > 0 {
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
		var b []byte
		if public {
			var out bytes.Buffer
			if err := clean.Copy(&out, io.LimitReader(body, limit)); err != nil {
				notFound(w)
				return
			}
			b = out.Bytes()
		} else {
			b, err = io.ReadAll(io.LimitReader(body, limit+1))
		}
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
	if !public {
		_, _ = io.Copy(w, body)
		return
	}
	cw := &countingWriter{w: w}
	err = clean.Copy(cw, body)
	switch {
	case err == nil:
	case cw.n > 0:
		// Too late for another answer: end the connection, so that nobody
		// takes the part for the whole.
		panic(http.ErrAbortHandler)
	default:
		for _, k := range []string{"Content-Type", "Content-Disposition", "ETag", "Cache-Control"} {
			h.Del(k)
		}
		for _, v := range as.Variants {
			if v.Name == "display" {
				r.SetPathValue("variant", v.Name)
				a.sendAsset(w, r, as, bucket, cacheControl, corp, true)
				return
			}
		}
		writeErr(w, http.StatusNotFound, "not_public", "this photo may name the place it was taken, and Agora can't remove that from it; ask in the room for a JPEG")
	}
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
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
