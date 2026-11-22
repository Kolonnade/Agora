package api

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// --- room archives (0033) ---
//
// A room's owner can ask for a zip archive of the room (and whoever retires
// it, with retire's {"archive": true}). The server builds it in the
// background (internal/archive) and keeps it for ROOM_ARCHIVE_HOURS (48 by
// default). Only the person who asked for it and the room's owner can
// download it; the requester only while still in the room.

// archiveJSON is an archive with its absolute download URL.
func (a *API) archiveJSON(x store.Archive) store.Archive {
	x.URL = strings.TrimSuffix(a.cfg.BaseURL, "/") + x.Path
	return x
}

// requestArchive asks for an archive of rm for the caller and wakes the
// builder. created is false when one was already being prepared.
func (a *API) requestArchive(w http.ResponseWriter, r *http.Request, rm store.Room) (store.Archive, bool, bool) {
	p := principal(r)
	bkt, err := a.cfg.Assets.ExportsBucket(rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return store.Archive{}, false, false
	}
	x, created, err := a.st.RequestArchive(r.Context(), rm.ID, p.MemberID, bkt)
	if err != nil {
		a.fail(w, r, err)
		return x, false, false
	}
	if created {
		a.audit(r, "room.archive", rm.ID, rm.Slug)
		if a.cfg.OnArchive != nil {
			a.cfg.OnArchive()
		}
	}
	return a.archiveJSON(x), created, true
}

// createArchive: POST /api/v1/rooms/{room}/archives (owner only). 202 with
// status preparing; 200 with the archive already being prepared.
func (a *API) createArchive(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok || !ownerOnly(w, rm) {
		return
	}
	x, created, ok := a.requestArchive(w, r, rm)
	if !ok {
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(w, status, map[string]any{"archive": x})
}

// listArchives: GET /api/v1/rooms/{room}/archives. The owner sees every
// archive of the room, anyone else the ones they asked for.
func (a *API) listArchives(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	who := principal(r).MemberID
	if rm.Role == "owner" {
		who = ""
	}
	list, err := a.st.RoomArchives(r.Context(), rm.ID, who)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	for i := range list {
		list[i] = a.archiveJSON(list[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{"archives": list})
}

// downloadArchive: GET /api/v1/rooms/{room}/archives/{id}. It works for a
// retired room, and for the owner of a room pending deletion or deleted.
func (a *API) downloadArchive(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	x, err := a.st.ArchiveByID(r.Context(), r.PathValue("id"))
	ref := r.PathValue("room")
	if err != nil || (ref != x.Room && (x.RoomID == "" || ref != x.RoomID)) || !p.AllowsRoom(x.RoomID) {
		notFound(w)
		return
	}
	allowed := p.MemberID == x.OwnerID
	if !allowed && p.MemberID == x.RequestedByID && x.RoomID != "" {
		_, err := a.st.RoomFor(r.Context(), x.RoomID, p.MemberID)
		allowed = err == nil
	}
	if !allowed {
		notFound(w)
		return
	}
	switch {
	case x.Status == "preparing":
		writeErr(w, http.StatusConflict, "not_ready", "the archive is still being prepared; try again in a moment")
		return
	case x.Status == "failed":
		writeErr(w, http.StatusConflict, "archive_failed", x.Error)
		return
	case x.Status == "expired" || x.ExpiresAt == nil || !time.Now().Before(*x.ExpiresAt):
		writeErr(w, http.StatusGone, "expired", "this archive has expired and was deleted; ask for a new one")
		return
	}
	body, info, err := a.cfg.Assets.Provider.Get(r.Context(), x.Bucket, store.ArchiveKey(x.ID))
	if err != nil {
		a.log.Error("archive download", "archive", x.ID, "err", err)
		writeErr(w, http.StatusGone, "expired", "this archive is no longer available; ask for a new one")
		return
	}
	defer body.Close()
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", `attachment; filename="`+x.Room+"-archive-"+x.CreatedAt.UTC().Format("2006-01-02")+`.zip"`)
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	size := info.Size
	if size <= 0 {
		size = x.Size
	}
	if size > 0 {
		h.Set("Content-Length", strconv.FormatInt(size, 10))
	}
	a.st.Audit(r.Context(), p.MemberID, p.KeyID, p.KeyLabel, "room.archive_download", x.RoomID, x.Room)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, body)
	}
}

// decodeOptional decodes a JSON body into v when there is one.
func decodeOptional(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return true
	}
	body := http.MaxBytesReader(w, r.Body, 1<<20)
	buf, err := io.ReadAll(body)
	if err != nil {
		bad(w, "invalid body: "+err.Error())
		return false
	}
	if strings.TrimSpace(string(buf)) == "" {
		return true
	}
	r.Body = io.NopCloser(strings.NewReader(string(buf)))
	return decode(w, r, v)
}
