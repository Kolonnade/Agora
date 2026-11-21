package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/store"
)

// Pins: lasting facts of a room (a pinned message or a standalone note).
// Every room member may pin, unpin and edit notes; each change is posted in
// the room as a notice, so everyone sees who did what.

func (a *API) listPins(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.room(w, r)
	if !ok {
		return
	}
	pins, err := a.st.ListPins(r.Context(), rm.ID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if pins == nil {
		pins = []store.Pin{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"room": rm.Slug, "pins": pins})
}

// checkNote validates a note's text.
func checkNote(w http.ResponseWriter, body string) (string, bool) {
	body = strings.TrimSpace(body)
	if body == "" {
		bad(w, "body is required")
		return "", false
	}
	if utf8.RuneCountInString(body) > store.MaxNote {
		bad(w, fmt.Sprintf("a note is at most %d characters; pin a message with a file for more", store.MaxNote))
		return "", false
	}
	return body, true
}

func (a *API) pinFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrTooManyPins):
		writeErr(w, http.StatusConflict, "too_many_pins", fmt.Sprintf("this room already has %d pins; unpin one first", store.MaxPins))
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", "that message is already pinned (or a pinned message can't be edited here; edit the message itself)")
	case errors.Is(err, store.ErrNotFound):
		notFound(w)
	default:
		a.fail(w, r, err)
	}
}

func (a *API) createPin(w http.ResponseWriter, r *http.Request) {
	rm, ok := a.writableRoom(w, r)
	if !ok {
		return
	}
	var in struct {
		MessageID string `json:"message_id"`
		Body      string `json:"body"`
	}
	if !decode(w, r, &in) {
		return
	}
	p := principal(r)
	var pin store.Pin
	var err error
	switch {
	case in.MessageID != "" && strings.TrimSpace(in.Body) != "":
		bad(w, "give message_id (pin a message) or body (a note), not both")
		return
	case in.MessageID != "":
		pin, err = a.st.PinMessage(r.Context(), rm.ID, in.MessageID, p.MemberID)
		if errors.Is(err, store.ErrNotFound) {
			bad(w, "message_id is not a message in this room")
			return
		}
	default:
		body, ok := checkNote(w, in.Body)
		if !ok {
			return
		}
		pin, err = a.st.AddNote(r.Context(), rm.ID, body, p.MemberID)
	}
	if err != nil {
		a.pinFail(w, r, err)
		return
	}
	a.pinNotice(r, store.PinAdded, pin)
	writeJSON(w, http.StatusCreated, map[string]any{"pin": pin})
}

// pin loads a pin in a room the caller may see and change (not retired).
func (a *API) pin(w http.ResponseWriter, r *http.Request) (store.Pin, bool) {
	pin, err := a.st.PinByID(r.Context(), r.PathValue("id"))
	if err != nil {
		notFound(w)
		return pin, false
	}
	rm, ok := a.roomByID(w, r, pin.RoomID)
	if !ok || refuseRetired(w, rm) {
		return pin, false
	}
	return pin, true
}

func (a *API) updatePin(w http.ResponseWriter, r *http.Request) {
	pin, ok := a.pin(w, r)
	if !ok {
		return
	}
	var in struct {
		Body string `json:"body"`
	}
	if !decode(w, r, &in) {
		return
	}
	if pin.Kind != "note" {
		writeErr(w, http.StatusConflict, "not_a_note", "only a note's text can be edited; to change a pinned message, edit the message")
		return
	}
	body, ok := checkNote(w, in.Body)
	if !ok {
		return
	}
	pin, err := a.st.EditNote(r.Context(), pin.ID, body, principal(r).MemberID)
	if err != nil {
		a.pinFail(w, r, err)
		return
	}
	a.pinNotice(r, store.PinEdited, pin)
	writeJSON(w, http.StatusOK, map[string]any{"pin": pin})
}

func (a *API) deletePin(w http.ResponseWriter, r *http.Request) {
	pin, ok := a.pin(w, r)
	if !ok {
		return
	}
	pin, err := a.st.Unpin(r.Context(), pin.ID)
	if err != nil {
		a.pinFail(w, r, err)
		return
	}
	a.pinNotice(r, store.PinRemoved, pin)
	writeJSON(w, http.StatusOK, map[string]any{"pin": pin})
}

// pinNotice posts the change into the room and audits a key's change. A
// failed notice does not undo the change.
func (a *API) pinNotice(r *http.Request, action string, pin store.Pin) {
	p := principal(r)
	if p.IsKey() {
		a.audit(r, "pin."+action, pin.RoomID, pin.ID)
	}
	base := store.Post{AuthorID: p.MemberID, KeyID: p.KeyID, KeyLabel: p.KeyLabel}
	if _, err := a.st.PinNotice(r.Context(), base, action, pin, a.cfg.Limits); err != nil {
		a.log.Warn("pin notice", "room", pin.Room, "pin", pin.ID, "err", err)
	}
}
