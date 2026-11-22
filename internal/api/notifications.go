package api

// Away notifications (issue 0027, docs/notifications.md): Clear, a person's
// notification settings and the per-room mute. Only people are notified, so
// hosted agents can't reach any of this, not even for their owner.

import (
	"errors"
	"net/http"

	"github.com/Kolonnade/Agora/internal/store"
)

// personOnly refuses hosted agents (run tokens). A person's own key passes.
func personOnly(w http.ResponseWriter, r *http.Request) bool {
	if principal(r).IsAgent() {
		writeErr(w, http.StatusForbidden, "people_only", "notifications are a person's own setting; agents can't read or change them")
		return false
	}
	return true
}

// clearNotifications is Clear: the person is back on a page. The page calls
// it on load and whenever it becomes visible, with the browser's time zone.
// The route is session-only (routes.go): a key, even the person's own, is
// not the person being back, just as a key's socket doesn't count as
// presence (0027 review).
func (a *API) clearNotifications(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	var req struct {
		Timezone string `json:"timezone"`
	}
	if r.ContentLength != 0 && !decode(w, r, &req) {
		return
	}
	p := principal(r)
	if err := a.st.SetTimezone(r.Context(), p.MemberID, req.Timezone); err != nil {
		a.fail(w, r, err)
		return
	}
	n, pushed, err := a.st.ClearNotifications(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if pushed > 0 && a.cfg.OnCleared != nil {
		// A push is on their devices: close it there too (0028).
		a.cfg.OnCleared(p.MemberID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"cleared": n})
}

func (a *API) notifyBody(r *http.Request, s store.NotifySettings) (map[string]any, error) {
	pending, err := a.st.PendingNotifications(r.Context(), principal(r).MemberID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"settings": s, "levels": store.NotifyLevels, "pending": len(pending)}, nil
}

func (a *API) getNotifySettings(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	s, err := a.st.NotifySettingsFor(r.Context(), principal(r).MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out, err := a.notifyBody(r, s)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// setNotifySettings changes any of the settings; fields left out keep their
// value.
func (a *API) setNotifySettings(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	var req struct {
		NotifyLevel  *string `json:"notify_level"`
		PushEnabled  *bool   `json:"push_enabled"`
		HidePreviews *bool   `json:"hide_previews"`
		EmailEnabled *bool   `json:"email_enabled"`
		EmailHour    *int    `json:"email_hour"`
		Timezone     *string `json:"timezone"`
	}
	if !decode(w, r, &req) {
		return
	}
	p := principal(r)
	s, err := a.st.NotifySettingsFor(r.Context(), p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if req.NotifyLevel != nil {
		s.NotifyLevel = *req.NotifyLevel
	}
	if req.PushEnabled != nil {
		s.PushEnabled = *req.PushEnabled
	}
	if req.HidePreviews != nil {
		s.HidePreviews = *req.HidePreviews
	}
	if req.EmailEnabled != nil {
		s.EmailEnabled = *req.EmailEnabled
	}
	if req.EmailHour != nil {
		s.EmailHour = *req.EmailHour
	}
	if req.Timezone != nil {
		s.Timezone = *req.Timezone
	}
	s, err = a.st.SetNotifySettings(r.Context(), p.MemberID, s)
	if errors.Is(err, store.ErrBadSetting) {
		bad(w, "notify_level must be all, mentions_and_dms or none; email_hour 0 to 23; timezone an IANA name such as Europe/Berlin")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "notifications.update", "", s.NotifyLevel)
	out, err := a.notifyBody(r, s)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// setRoomMute mutes or unmutes a room for the caller: its messages then
// create no notification items, except @mentions of them.
func (a *API) setRoomMute(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	var req struct {
		Muted bool `json:"muted"`
	}
	if !decode(w, r, &req) {
		return
	}
	if err := a.st.SetRoomMuted(r.Context(), rm.ID, principal(r).MemberID, req.Muted); err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": rm.Slug, "muted": req.Muted})
}

func (a *API) getRoomMute(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	m, err := a.st.RoomMuted(r.Context(), rm.ID, principal(r).MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": rm.Slug, "muted": m})
}
