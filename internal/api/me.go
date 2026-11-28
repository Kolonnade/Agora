package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// A person's name and handle (issue 0046, docs/design.md#handles-and-names).

// profileFail answers a refused name or handle change.
func (a *API) profileFail(w http.ResponseWriter, r *http.Request, err error) {
	var pe *store.ProfileError
	if !errors.As(err, &pe) {
		a.fail(w, r, err)
		return
	}
	status := http.StatusBadRequest
	switch pe.Code {
	case "handle_taken":
		status = http.StatusConflict
	case "handle_rate_limited":
		status = http.StatusTooManyRequests
		w.Header().Set("Retry-After", pe.RetryAt.UTC().Format(http.TimeFormat))
	}
	writeErr(w, status, pe.Code, pe.Message)
}

// auditProfileChanges records each change, in the caller's log and, for a
// hosted agent, in its owner's too.
func (a *API) auditProfileChanges(r *http.Request, ownerID string, changes []store.FieldChange) {
	p := principal(r)
	for _, c := range changes {
		action, what := "member.name_changed", c.From+" → "+c.To
		if c.Field == "handle" {
			action, what = "member.handle_changed", "@"+c.From+" → @"+c.To
		}
		a.audit(r, action, "", what)
		if p.IsAgent() {
			a.st.Audit(r.Context(), ownerID, p.KeyID, p.KeyLabel, action, "", "@"+p.Handle+": "+what)
		}
	}
}

// updateMe changes the caller's name and handle {name, handle}. A person
// (browser session, or their own key with prefs:write) changes both; a
// handle at most once a day, and the old one stays reserved for them for
// 30 days. A hosted agent with prefs:write changes its owner's name, only
// in a run its owner started with a message of their own (0016's rules),
// with a notice in that thread; never the handle.
func (a *API) updateMe(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	var in struct {
		Name        *string `json:"name"`
		Handle      *string `json:"handle"`
		Description *string `json:"description"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Name == nil && in.Handle == nil && in.Description == nil {
		bad(w, "give name, handle and/or description")
		return
	}
	target := p.MemberID
	var req store.OwnerRequest
	if p.IsAgent() {
		if in.Description != nil {
			a.audit(r, "profile.refused", "", "description")
			writeErr(w, http.StatusForbidden, "description_not_for_agents",
				"a person writes their own description; your owner changes it in Settings → Profile")
			return
		}
		if in.Handle != nil {
			a.audit(r, "profile.refused", "", "handle")
			writeErr(w, http.StatusForbidden, "handle_not_for_agents",
				"an agent can change its owner's name, never their handle; your owner changes their handle in Settings → Profile")
			return
		}
		var err error
		req, err = a.st.OwnerRequestedRun(r.Context(), p.KeyID, p.OwnerID)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				a.fail(w, r, err)
				return
			}
			a.audit(r, "profile.refused", "", "not asked by the owner")
			writeErr(w, http.StatusForbidden, "not_from_owner",
				"an agent may change its owner's name only in a run its owner started with a message of their own; ask your owner to request it themselves")
			return
		}
		target = p.OwnerID
	}
	// The description first (0103): it is checked on its own, and a
	// refused one changes nothing else.
	descChanged := false
	if in.Description != nil {
		if _, pe := store.CheckDescription(*in.Description); pe != nil {
			a.profileFail(w, r, pe)
			return
		}
	}
	m, changes, err := a.st.ChangeProfile(r.Context(), store.ProfileChange{MemberID: target, Name: in.Name, Handle: in.Handle, ByID: p.Person()})
	if err != nil {
		a.profileFail(w, r, err)
		return
	}
	if in.Description != nil {
		if descChanged, err = a.st.SetDescription(r.Context(), target, *in.Description); err != nil {
			a.profileFail(w, r, err)
			return
		}
	}
	if changes == nil {
		changes = []store.FieldChange{}
	}
	a.auditProfileChanges(r, target, changes)
	if descChanged {
		// The text stays out of the log, like other profile text.
		a.audit(r, "member.description_changed", "", "")
		changes = append(changes, store.FieldChange{Field: "description"})
	}
	desc, err := a.st.Description(r.Context(), target)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	out := map[string]any{"member": m, "changed": changes, "description": desc}
	if p.IsAgent() && len(changes) > 0 {
		base := store.Post{AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel}
		if n, err := a.st.NameNotice(r.Context(), base, p.OwnerID, m.Handle, req, changes[0], a.cfg.Limits); err != nil {
			a.log.Warn("name notice", "agent", p.Handle, "err", err)
		} else {
			out["notice_id"] = n.ID
		}
		m.Email = "" // the owner's address is not the agent's business
		out["member"] = m
	}
	writeJSON(w, http.StatusOK, out)
}

// adminSetHandle renames a person's handle {handle}, for example after a
// dispute: no daily limit, recorded as the admin's change and audited in
// both logs. The old handle stays reserved for the person for 30 days.
func (a *API) adminSetHandle(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.IsAdmin {
		notFound(w)
		return
	}
	var in struct {
		Handle string `json:"handle"`
	}
	if !decode(w, r, &in) {
		return
	}
	id := r.PathValue("id")
	m, changes, err := a.st.ChangeProfile(r.Context(), store.ProfileChange{MemberID: id, Handle: &in.Handle, ByID: p.MemberID, Admin: true})
	if err != nil {
		a.profileFail(w, r, err)
		return
	}
	for _, c := range changes {
		what := "@" + c.From + " → @" + c.To
		a.st.Audit(r.Context(), p.MemberID, "", "", "member.handle_changed", "", "by admin, for "+m.ID+": "+what)
		if m.ID != p.MemberID {
			a.st.Audit(r.Context(), m.ID, "", "", "member.handle_changed", "", "by admin @"+strings.TrimPrefix(p.Handle, "@")+": "+what)
		}
	}
	if changes == nil {
		changes = []store.FieldChange{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"member": m, "changed": changes})
}
