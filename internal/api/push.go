package api

// Web Push subscriptions (issue 0028, docs/notifications.md#web-push). A
// person turns notifications on from a page, so every route here is
// browser-session only: a key is never a browser that can show them.

import (
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Kolonnade/Agora/internal/push"
	"github.com/Kolonnade/Agora/internal/store"
)

// pushOn refuses the push routes when the server has no VAPID keys.
func (a *API) pushOn(w http.ResponseWriter) bool {
	if a.cfg.PushKey == "" {
		writeErr(w, http.StatusServiceUnavailable, "push_off", "browser push isn't set up on this server")
		return false
	}
	return true
}

func (a *API) listPushSubscriptions(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	subs, err := a.st.PushSubscriptions(r.Context(), principal(r).MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if subs == nil {
		subs = []store.PushSubscription{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"subscriptions": subs, "public_key": a.cfg.PushKey, "enabled": a.cfg.PushKey != ""})
}

// decodeKey reads a base64url key, padded or not.
func decodeKey(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	return base64.RawURLEncoding.DecodeString(s)
}

func (a *API) addPushSubscription(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) || !a.pushOn(w) {
		return
	}
	var req struct {
		Endpoint string `json:"endpoint"`
		// PushSubscription.toJSON() sends it; Agora doesn't use it (a
		// 404 or 410 from the service removes an expired subscription).
		ExpirationTime *float64 `json:"expirationTime"`
		Keys           struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	if !decode(w, r, &req) {
		return
	}
	hosts := a.cfg.PushHosts
	if hosts == nil {
		hosts = push.DefaultHosts
	}
	if err := push.CheckEndpoint(req.Endpoint, hosts); err != nil {
		bad(w, strings.TrimPrefix(err.Error(), "push: "))
		return
	}
	pk, err := decodeKey(req.Keys.P256dh)
	if err == nil {
		_, err = ecdh.P256().NewPublicKey(pk)
	}
	if err != nil {
		bad(w, "keys.p256dh must be the subscription's P-256 public key (base64url)")
		return
	}
	if au, err := decodeKey(req.Keys.Auth); err != nil || len(au) != 16 {
		bad(w, "keys.auth must be the subscription's 16-byte auth secret (base64url)")
		return
	}
	p := principal(r)
	sub, err := a.st.AddPushSubscription(r.Context(), p.MemberID, store.PushSubscription{
		Endpoint: req.Endpoint, P256dh: req.Keys.P256dh, Auth: req.Keys.Auth, UserAgent: r.UserAgent()})
	if errors.Is(err, store.ErrTooMany) {
		writeErr(w, http.StatusConflict, "too_many", "you have "+strconv.Itoa(store.MaxPushSubscriptions)+" devices with notifications on; remove one first")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "push.subscribe", "", sub.Device)
	writeJSON(w, http.StatusCreated, sub)
}

// removePushSubscription turns notifications off for one device: by id
// (the settings list) or ?endpoint= (the browser turning itself off).
func (a *API) removePushSubscription(w http.ResponseWriter, r *http.Request) {
	if !personOnly(w, r) {
		return
	}
	p := principal(r)
	var err error
	if id := r.PathValue("id"); id != "" {
		n, perr := strconv.ParseInt(id, 10, 64)
		if perr != nil {
			notFound(w)
			return
		}
		err = a.st.RemovePushSubscription(r.Context(), p.MemberID, n)
	} else {
		err = a.st.RemovePushEndpoint(r.Context(), p.MemberID, r.URL.Query().Get("endpoint"))
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "push.unsubscribe", "", "")
	w.WriteHeader(http.StatusNoContent)
}
