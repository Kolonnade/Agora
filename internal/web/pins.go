package web

import (
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/Kolonnade/Agora/internal/store"
)

// The room's Pins tab: pinned messages and standalone notes, which every
// agent run in the room is given. Changes go through the REST API, which
// announces them in the room.

type pinsData struct {
	Rows   []pinRow
	Action string // new note
	Body   string // the note form's text after an error
	Error  string
	Max    int
}

type pinRow struct {
	ID, Kind       string
	Author, Pinner string
	When           string
	HTML           template.HTML
	Files          []string
	MessageURL     string
	EditAction     string // notes only
	RemoveAction   string
	Body           string // a note's Markdown, for editing
	Edited         bool
	AgentAuthor    bool
	AuthorIsPinner bool
}

func (u *UI) pinsPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.renderPins(w, r, v, http.StatusOK, "", "")
}

func (u *UI) renderPins(w http.ResponseWriter, r *http.Request, v *viewer, status int, body, errText string) {
	ctx := r.Context()
	rc, err := u.loadRoom(ctx, v, r.PathValue("room"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	base := roomURL(rc.Room.Slug)
	d := &pinsData{Action: base + "/pins", Body: body, Error: errText, Max: store.MaxNote}
	for _, p := range rc.Pins {
		row := pinRow{ID: p.ID, Kind: p.Kind, Author: nameOf(p.Author), Pinner: nameOf(p.PinnedBy), Files: p.Files,
			HTML: MarkdownIn(p.Body, v.M.Handle, rc.Agents, rc.Rooms), AgentAuthor: p.Author.Kind == "agent",
			RemoveAction: base + "/pins/" + url.PathEscape(p.ID) + "/remove", AuthorIsPinner: p.Author.ID == p.PinnedBy.ID}
		when := p.CreatedAt
		if p.MessageAt != nil {
			when = *p.MessageAt
		}
		row.When = when.In(v.Loc).Format("2 Jan 2006 15:04")
		if p.Kind == "message" && p.MessageID != nil {
			row.MessageURL = base + "#m-" + url.PathEscape(*p.MessageID)
		} else {
			row.EditAction = base + "/pins/" + url.PathEscape(p.ID)
			row.Body = p.Body
			row.Edited = p.Edited
		}
		d.Rows = append(d.Rows, row)
	}
	p := &page{Title: "Pins · " + rc.Room.Slug + " · Agora", Me: &v.M, Room: rc.View, Tab: "pins", Data: d}
	if p.Side, _, err = u.sidebar(ctx, v, rc.Room.Slug, ""); err != nil {
		u.serverError(w, r, err)
		return
	}
	cursor, _ := u.st.LatestEventID(ctx)
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, RoomID: rc.Room.ID, Room: rc.Room.Slug, Page: "pins"}
	if status == http.StatusOK {
		p.Notice = pinNotice(r)
	}
	u.render(w, r, status, "pins", p)
}

func nameOf(a store.Author) string {
	if a.Name != "" {
		return a.Name
	}
	return "@" + a.Handle
}

func pinNotice(r *http.Request) *notice {
	switch r.URL.Query().Get("done") {
	case "pinned":
		return &notice{Kind: "success", Title: "Pinned.", Text: "Every agent run in this room is given it from now on. The room was told."}
	case "already":
		return &notice{Kind: "warning", Title: "That message is already pinned."}
	case "edited":
		return &notice{Kind: "success", Title: "Note updated."}
	case "unpinned":
		return &notice{Kind: "success", Title: "Unpinned.", Text: "Agents are no longer given it. The message itself stays."}
	}
	return nil
}

// createPin pins a message (message_id, from a message's Pin button) or
// writes a note (body, from the Pins tab).
func (u *UI) createPin(w http.ResponseWriter, r *http.Request, v *viewer) {
	room := r.PathValue("room")
	msgID := strings.TrimSpace(r.PostFormValue("message_id"))
	body := strings.TrimSpace(r.PostFormValue("body"))
	in := map[string]string{"message_id": msgID}
	if msgID == "" {
		if body == "" {
			u.renderPins(w, r, v, http.StatusUnprocessableEntity, "", "Write the note first.")
			return
		}
		in = map[string]string{"body": body}
	}
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(room)+"/pins", in)
	next := roomURL(room) + "/pins"
	if msgID != "" {
		next = localNext(r.PostFormValue("next"), roomURL(room)) + "#m-" + url.PathEscape(msgID)
	}
	switch {
	case res.OK():
		if msgID == "" {
			next = addQuery(next, "done", "pinned")
		}
	case res.Status == http.StatusConflict && msgID != "" && !strings.Contains(string(res.Body), "too_many"):
		// Someone pinned it first: the message shows it pinned.
	case res.Status == http.StatusConflict || res.Status == http.StatusBadRequest:
		u.renderPins(w, r, v, http.StatusUnprocessableEntity, body, res.Message())
		return
	default:
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (u *UI) updatePin(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "PATCH", "/api/v1/pins/"+url.PathEscape(r.PathValue("id")), map[string]string{"body": r.PostFormValue("body")})
	switch {
	case res.OK():
	case res.Status == http.StatusBadRequest || res.Status == http.StatusConflict:
		u.renderPins(w, r, v, http.StatusUnprocessableEntity, "", res.Message())
		return
	default:
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, roomURL(r.PathValue("room"))+"/pins?done=edited", http.StatusSeeOther)
}

func (u *UI) removePin(w http.ResponseWriter, r *http.Request, v *viewer) {
	res := u.apiCall(r, "DELETE", "/api/v1/pins/"+url.PathEscape(r.PathValue("id")), nil)
	if !res.OK() && res.Status != http.StatusNotFound {
		u.apiFailure(w, r, res)
		return
	}
	next := localNext(r.PostFormValue("next"), "")
	if next == "" {
		next = roomURL(r.PathValue("room")) + "/pins?done=unpinned"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// deleteMessage deletes a message (0129): the viewer's own, or one of
// their agents'. The API decides; the room shows the tombstone.
func (u *UI) deleteMessage(w http.ResponseWriter, r *http.Request, v *viewer) {
	room, id := r.PathValue("room"), r.PathValue("id")
	res := u.apiCall(r, "DELETE", "/api/v1/messages/"+url.PathEscape(id), nil)
	if !res.OK() {
		u.apiFailure(w, r, res)
		return
	}
	http.Redirect(w, r, localNext(r.PostFormValue("next"), roomURL(room))+"#m-"+url.PathEscape(id), http.StatusSeeOther)
}
