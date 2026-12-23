package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/keys"
	"github.com/Kolonnade/Agora/internal/store"
)

func (a *API) listKeys(w http.ResponseWriter, r *http.Request) {
	ks, err := a.st.ListKeys(r.Context(), principal(r).MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if ks == nil {
		ks = []store.APIKey{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": ks})
}

// KeyRequest is what the create-key form sends.
type KeyRequest struct {
	Label         string   `json:"label"`
	Preset        string   `json:"preset"`
	Scopes        []string `json:"scopes"`
	RoomIDs       []string `json:"room_ids"`
	MentionPolicy string   `json:"mention_policy"`
	ExpiresInDays int      `json:"expires_in_days"`
}

// CreateKey validates a request and creates the key, returning the secret
// once. It is shared by the JSON API and the web form.
func (a *API) CreateKey(r *http.Request, p *authz.Principal, in KeyRequest) (store.APIKey, string, int, string) {
	label := strings.ToLower(strings.TrimSpace(in.Label))
	if !keys.ValidLabel(label) {
		return store.APIKey{}, "", http.StatusBadRequest, "label must be 1–32 lowercase letters, digits or hyphens (it is how the agent is mentioned: @" + p.Handle + "/label)"
	}
	var scopes []string
	if ps, ok := authz.Presets[in.Preset]; ok && in.Preset != "" {
		for _, s := range ps {
			scopes = append(scopes, string(s))
		}
	} else if in.Preset != "" && in.Preset != "custom" {
		return store.APIKey{}, "", http.StatusBadRequest, "preset must be read-only, agent, runner, invites or custom"
	} else {
		seen := map[string]bool{}
		for _, s := range in.Scopes {
			if !authz.ValidScope(s) {
				return store.APIKey{}, "", http.StatusBadRequest, "unknown scope " + s
			}
			if !seen[s] {
				seen[s] = true
				scopes = append(scopes, s)
			}
		}
	}
	if len(scopes) == 0 {
		return store.APIKey{}, "", http.StatusBadRequest, "choose at least one scope"
	}
	var rooms []string
	if len(in.RoomIDs) > 0 {
		mine, err := a.st.RoomIDsFor(r.Context(), p.MemberID)
		if err != nil {
			return store.APIKey{}, "", http.StatusInternalServerError, "internal error"
		}
		rooms = []string{}
		for _, id := range in.RoomIDs {
			if !mine[id] {
				return store.APIKey{}, "", http.StatusBadRequest, "room_ids may only name rooms you belong to"
			}
			rooms = append(rooms, id)
		}
	}
	policy := in.MentionPolicy
	if policy == "" {
		policy = "owner"
	}
	if policy != "owner" && policy != "room" {
		return store.APIKey{}, "", http.StatusBadRequest, "mention_policy must be owner or room"
	}
	var exp *time.Time
	if in.ExpiresInDays < 0 || in.ExpiresInDays > 3650 {
		return store.APIKey{}, "", http.StatusBadRequest, "expires_in_days must be between 0 (never) and 3650"
	}
	if in.ExpiresInDays > 0 {
		t := time.Now().Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour)
		exp = &t
	}
	secret, hash, hint, err := keys.New()
	if err != nil {
		return store.APIKey{}, "", http.StatusInternalServerError, "internal error"
	}
	k, err := a.st.CreateKey(r.Context(), store.NewKey{MemberID: p.MemberID, Label: label, Hash: hash, Hint: hint,
		Scopes: scopes, RoomIDs: rooms, MentionPolicy: policy, ExpiresAt: exp})
	if err == store.ErrConflict {
		return store.APIKey{}, "", http.StatusConflict, "you already have a live key labelled " + label
	}
	if err != nil {
		a.log.Error("create key", "err", err)
		return store.APIKey{}, "", http.StatusInternalServerError, "internal error"
	}
	a.st.Audit(r.Context(), p.MemberID, "", "", "key.create", "", label)
	return k, secret, 0, ""
}

func (a *API) createKey(w http.ResponseWriter, r *http.Request) {
	var in KeyRequest
	if !decode(w, r, &in) {
		return
	}
	k, secret, status, msg := a.CreateKey(r, principal(r), in)
	if status != 0 {
		writeErr(w, status, codeFor(status), msg)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": secret,
		"note": "copy the secret now; it is not shown again"})
}

func (a *API) revokeKey(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if err := a.st.RevokeKey(r.Context(), p.MemberID, r.PathValue("id")); err != nil {
		a.fail(w, r, err)
		return
	}
	a.st.Audit(r.Context(), p.MemberID, "", "", "key.revoke", "", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) auditLog(w http.ResponseWriter, r *http.Request) {
	es, err := a.st.AuditFor(r.Context(), principal(r).MemberID, 200)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if es == nil {
		es = []store.AuditEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": es})
}

func (a *API) adminMembers(w http.ResponseWriter, r *http.Request) {
	if !principal(r).IsAdmin {
		notFound(w)
		return
	}
	ms, err := a.st.ListMembers(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": ms})
}

func (a *API) adminSetStatus(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.IsAdmin {
		notFound(w)
		return
	}
	var in struct {
		Status string `json:"status"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Status != "active" && in.Status != "disabled" {
		bad(w, "status must be active or disabled")
		return
	}
	if r.PathValue("id") == p.MemberID {
		bad(w, "you cannot disable yourself")
		return
	}
	if err := a.st.SetMemberStatus(r.Context(), r.PathValue("id"), in.Status); err != nil {
		a.fail(w, r, err)
		return
	}
	a.st.Audit(r.Context(), p.MemberID, "", "", "member."+in.Status, "", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}
