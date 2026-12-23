package api

// Copies into an artifact (0090): a file entry {"path", "avatar": handle}
// or {"path", "asset": id} that Agora fills in itself, so an agent can put
// members' avatars and room files in a page without their bytes passing
// through it (a hosted run's shell has no credentials to fetch them, and
// the page itself cannot load them: it has no session and its CSP allows
// only its own files).

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// fillArtifactCopies loads the bytes of the avatar and asset entries among
// files, checking that the caller may read each. It answers the request
// and returns false when one is refused.
func (a *API) fillArtifactCopies(w http.ResponseWriter, r *http.Request, files []newArtifactFile) bool {
	// The files sent count against the version's size as the copies are
	// read, so many large copies stop at the limit, not after reading all.
	if len(files) > a.cfg.ArtifactMaxFiles {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_many_files", fmt.Sprintf("an artifact version has at most %d files; this one would have %d", a.cfg.ArtifactMaxFiles, len(files)))
		return false
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	for i := range files {
		f := &files[i]
		var ok bool
		switch {
		case f.avatar != "":
			ok = a.copyAvatar(w, r, f)
		case f.asset != "":
			ok = a.copyAsset(w, r, f)
		default:
			continue
		}
		if !ok {
			return false
		}
		sum := sha256.Sum256(f.data)
		f.Size, f.SHA256 = int64(len(f.data)), hex.EncodeToString(sum[:])
		if total += f.Size; total > a.cfg.ArtifactMaxBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("an artifact version has at most %d bytes in all; with %s it would have more", a.cfg.ArtifactMaxBytes, f.Path))
			return false
		}
	}
	return true
}

// copyAvatar fills f with a member's current avatar (a PNG). The caller may
// copy its own, its owner's and its owner's agents', and those of members
// it shares a room with; anyone else is not found.
func (a *API) copyAvatar(w http.ResponseWriter, r *http.Request, f *newArtifactFile) bool {
	ctx := r.Context()
	p := principal(r)
	ref := f.avatar
	var m store.Member
	var err error
	switch {
	case store.IsUUID(ref):
		m, err = a.st.MemberByID(ctx, ref)
	case strings.Contains(ref, "@"):
		err = store.ErrNotFound // a handle, not an email address
	default:
		m, err = a.st.MemberByHandleOrEmail(ctx, ref)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		a.fail(w, r, err)
		return false
	}
	ok := err == nil && avatarVisible(p, m)
	if err == nil && !ok {
		shared, serr := a.st.SharesRoom(ctx, p.MemberID, m.ID)
		if serr != nil {
			a.fail(w, r, serr)
			return false
		}
		ok = shared
	}
	if !ok {
		writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("%s: avatar: no member %q in your rooms; use a handle from list_room_members", f.Path, ref))
		return false
	}
	img, _, err := a.st.Avatar(ctx, m.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusUnprocessableEntity, "no_avatar", fmt.Sprintf("%s: @%s has no avatar (has_avatar is false in list_room_members); leave it out and show their initials instead", f.Path, m.Handle))
		return false
	}
	if err != nil {
		a.fail(w, r, err)
		return false
	}
	f.data, f.ContentType = img, "image/png"
	return true
}

// avatarVisible: the caller itself, its person (a hosted agent's owner) or
// one of that person's agents.
func avatarVisible(p *authz.Principal, m store.Member) bool {
	return m.ID == p.MemberID || m.ID == p.Person() || (m.Kind == "agent" && m.OwnerID == p.Person())
}

// copyAsset fills f with a room file's original bytes: a ready file in a
// room the caller is in (and its key allows), as a download would check:
// with assets:read too (0228).
func (a *API) copyAsset(w http.ResponseWriter, r *http.Request, f *newArtifactFile) bool {
	ctx := r.Context()
	p := principal(r)
	missing := func() bool {
		writeErr(w, http.StatusNotFound, "not_found", fmt.Sprintf("%s: asset: no file %q in your rooms", f.Path, f.asset))
		return false
	}
	if !p.Has(authz.AssetsRead) {
		missingScope(w, authz.AssetsRead)
		return false
	}
	if !store.IsUUID(f.asset) {
		return missing()
	}
	as, err := a.st.Asset(ctx, f.asset)
	if err != nil || as.Status != "ready" {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return false
		}
		return missing()
	}
	rm, err := a.st.RoomFor(ctx, as.RoomID, p.MemberID)
	if err != nil || !p.AllowsRoom(rm.ID) {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.fail(w, r, err)
			return false
		}
		return missing()
	}
	if as.Size > a.cfg.ArtifactMaxBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("%s: asset: the file is %d bytes; an artifact version has at most %d bytes in all", f.Path, as.Size, a.cfg.ArtifactMaxBytes))
		return false
	}
	body, _, err := a.cfg.Assets.Open(ctx, rm.Bucket, as, "")
	if err != nil {
		a.log.Error("artifact asset copy", "asset", as.ID, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not read the file to copy; try again")
		return false
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, a.cfg.ArtifactMaxBytes+1))
	if err != nil {
		a.log.Error("artifact asset copy", "asset", as.ID, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not read the file to copy; try again")
		return false
	}
	if int64(len(data)) > a.cfg.ArtifactMaxBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("%s: asset: the file is larger than an artifact version may be (%d bytes)", f.Path, a.cfg.ArtifactMaxBytes))
		return false
	}
	f.data, f.ContentType = data, as.ContentType
	return true
}
