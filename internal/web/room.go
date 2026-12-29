package web

import (
	"context"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/shortid"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/voice"
)

const pageSize = 50

type roomPageData struct {
	Msgs          []msgView
	LastDay       string
	Earlier       string
	EarlierBefore int64
	// Start: nothing is older than Msgs (the start of the room, or of
	// the thread's replies).
	Start    bool
	InThread bool // a page of a thread's replies (messagesPartial)
	// Newer links to the room's latest messages when the page shows an
	// older stretch (opened at a search result), and stops the live
	// stream from appending past the gap.
	Newer     string
	Thread    *threadData
	Composer  composerData
	RoomAgent string // an agent in the room, for the empty state's example
	// Onboarding is the starter room's Getting started card (0106).
	Onboarding *onboardingCard
}

type threadData struct {
	Root    msgView
	Replies []msgView
	// Earlier and EarlierBefore load older replies (a long thread shows
	// its latest page first).
	Earlier       string
	EarlierBefore int64
	Count         string
	RoomURL       string
	Composer      composerData
	// Jobs are the pipeline's build and merge jobs of the root's task
	// (0050), oldest first.
	Jobs []jobView
	// Home is where the root's pipeline task has its worktree (0055).
	Home *homeView
	// TaskCost sums what the viewer's agents' runs on the root's task
	// cost (0097): "≈ $0.42 · 310k tokens · 6 runs".
	TaskCost string
}

// homeView is a pipeline task's home runner in its thread, with the move
// form for the coder's owner.
type homeView struct {
	Name           string // "" before a runner has run its coder
	Online, Moving bool
	// Action and Runners: the move form (the coder's owner, who has
	// other runners), and the runners it can move to.
	Action  string
	Runners []homeTarget
	// Next is the thread, where the form comes back to.
	Next string
}

type homeTarget struct{ ID, Name string }

// taskHome is the thread's view of a pipeline task's home runner, or nil
// when the task's team has no pipeline.
func (u *UI) taskHome(ctx context.Context, v *viewer, roomURL, taskID string) *homeView {
	t, err := u.st.Task(ctx, taskID)
	if err != nil || t.Status == "done" || t.Status == "cancelled" {
		return nil
	}
	if tp, err := u.st.TeamPipelineOf(ctx, t.TeamID); err != nil || !tp.On {
		return nil
	}
	h := &homeView{}
	if p := t.PipelineRunner; p != nil {
		h.Name, h.Online, h.Moving = p.Name, p.Online, p.Moving
	}
	owner := ""
	if c, ok, err := u.st.TaskClaimant(ctx, t.ID); err == nil && ok {
		owner = c.OwnerID
	} else if hr, err := u.st.TaskHome(ctx, t.ID); err == nil && hr != nil {
		owner = hr.MemberID
	}
	if owner == v.M.ID {
		if rs, err := u.st.Runners(ctx, v.M.ID); err == nil {
			for _, r := range rs {
				if t.PipelineRunner != nil && r.KeyID == t.PipelineRunner.ID && !t.PipelineRunner.Moving {
					continue
				}
				name := r.Name
				if name == "" {
					name = r.Hostname
				}
				h.Runners = append(h.Runners, homeTarget{ID: r.KeyID, Name: name})
			}
		}
		if len(h.Runners) > 0 {
			h.Action, h.Next = roomURL+"/tasks/"+t.ID+"/worktree", roomURL+"/t/"+t.MessageID
		}
	}
	if h.Name == "" && h.Action == "" {
		return nil
	}
	return h
}

// jobView is a pipeline job in a task's thread.
type jobView struct {
	Kind, Status, Pill  string
	Agent, Commit       string
	When, WhenISO, Took string
	Attempt             int
	Output, Diff        string
	Waiting             bool // queued or running
}

// jobPill is the pill class of a job's status.
func jobPill(status string) string {
	switch status {
	case "queued", "running":
		return "pill-" + status
	case store.JobPassed:
		return "pill-done"
	case "cancelled":
		return "pill-cancelled"
	}
	return "pill-blocked" // failed, conflict, error
}

// maxJobText bounds a job's output or diff on the page; GET
// /api/v1/tasks/{id}/jobs has all of it.
const maxJobText = 20000

// clipJobText keeps a long output's end (where a build says what failed),
// or a long diff's start.
func clipJobText(s string, end bool) string {
	if len(s) <= maxJobText {
		return s
	}
	if end {
		s = s[len(s)-maxJobText:]
		for len(s) > 0 && !utf8.RuneStart(s[0]) {
			s = s[1:]
		}
		return "…\n" + s
	}
	s = s[:maxJobText]
	for len(s) > 0 && !utf8.RuneStart(s[len(s)-1]) {
		s = s[:len(s)-1]
	}
	if len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1] // a rune cut at its start byte
	}
	return s + "\n… (cut here)"
}

// taskJobs loads the jobs of a task for its thread.
func (u *UI) taskJobs(ctx context.Context, v *viewer, taskID string) []jobView {
	js, err := u.st.TaskJobs(ctx, taskID)
	if err != nil {
		return nil
	}
	now := v.Now.In(v.Loc)
	out := make([]jobView, 0, len(js))
	for _, j := range js {
		jv := jobView{Kind: j.Kind, Status: j.Status, Pill: jobPill(j.Status), Agent: j.Agent, Attempt: j.Attempt,
			When: ago(j.CreatedAt.In(v.Loc), now), WhenISO: j.CreatedAt.UTC().Format(time.RFC3339),
			Output: clipJobText(strings.TrimSpace(j.Output), true), Diff: clipJobText(strings.TrimSpace(j.Diff), false),
			Waiting: j.Status == "queued" || j.Status == "running"}
		if len(j.Commit) >= 8 {
			jv.Commit = j.Commit[:8]
		}
		if j.ClaimedAt != nil && j.FinishedAt != nil {
			jv.Took = duration(j.FinishedAt.Sub(*j.ClaimedAt).Round(time.Second))
		}
		out = append(out, jv)
	}
	return out
}

type composerData struct {
	Action      string
	Room        string
	ThreadID    string
	InputID     string
	Placeholder string
	Body        string
	Error       string
	// SendKey and SendKeyTouch are the viewer's send keys (store.Prefs).
	SendKey      string
	SendKeyTouch string
	// Retired: the room is read-only (0024), so there is no composer.
	Retired bool
	// Voice: the server transcribes voice messages (0120). VoiceLang is
	// the viewer's voice_language preference ("auto" or a code), the
	// composer's choice until one is made in the room; Languages fill the
	// language select.
	Voice     bool
	VoiceLang string
	// VoiceEnd, VoiceWait and VoiceReplies are the viewer's settings for
	// talking hands-free (0271) and hearing the answer (0272).
	VoiceEnd, VoiceWait, VoiceReplies string
	Languages                         []voice.Language
}

func roomURL(slug string) string { return "/r/" + url.PathEscape(slug) }

func (u *UI) roomPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.room(w, r, v, "", "")
}

func (u *UI) threadPage(w http.ResponseWriter, r *http.Request, v *viewer) {
	u.room(w, r, v, r.PathValue("id"), "")
}

// room renders the chat view, with the thread panel open when threadID is set.
func (u *UI) room(w http.ResponseWriter, r *http.Request, v *viewer, threadID, composerErr string) {
	ctx := r.Context()
	rc, err := u.loadRoom(ctx, v, r.PathValue("room"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	rm := rc.Room
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	at := r.URL.Query().Get("at")
	var (
		msgs              []store.Message
		hasEarlier, newer bool
		around            bool
	)
	if before == 0 && at != "" {
		if msgs, hasEarlier, newer, around, err = u.around(ctx, rm.ID, at); err != nil {
			u.serverError(w, r, err)
			return
		}
	}
	if !around {
		at = ""
		if msgs, err = u.st.ListMessages(ctx, rm.ID, store.ListOptions{Before: before, Limit: pageSize}); err != nil {
			u.serverError(w, r, err)
			return
		}
		hasEarlier = len(msgs) == pageSize && msgs[0].Seq > 1
	}
	// latest: the page ends at the room's newest message.
	latest := before == 0 && !newer
	base := roomURL(rm.Slug)
	b := u.newMsgBuilder(r.Context(), v, rc, false)
	b.next = base
	b.hit = at
	if latest && !around {
		b.lastRead = rm.LastReadSeq
	}
	data := &roomPageData{Composer: composerData{Action: base + "/messages", Room: rm.Slug, InputID: "composer-input",
		Placeholder: "Message #" + rm.Slug, Retired: rm.Retired()}}
	u.composerPrefs(ctx, v, &data.Composer)
	data.Onboarding = u.starterCard(ctx, v, rm)
	b.loadUsage(msgs...)
	for _, m := range msgs {
		data.Msgs = append(data.Msgs, b.build(m))
	}
	data.LastDay = b.lastDay
	for _, m := range rc.Members {
		if m.Kind == "agent" && m.Status == "active" {
			data.RoomAgent = m.Handle
			break
		}
	}
	if hasEarlier {
		data.EarlierBefore = msgs[0].Seq
		data.Earlier = base + "?before=" + strconv.FormatInt(msgs[0].Seq, 10)
	} else if len(msgs) > 0 {
		data.Start = true
	}
	if newer {
		data.Newer = base
		if threadID != "" {
			data.Newer = base + "/t/" + url.PathEscape(threadID)
		}
	}
	if threadID == "" && composerErr != "" {
		data.Composer.Error = composerErr
		data.Composer.Body = r.PostFormValue("body")
	}

	p := &page{Title: rm.Slug + " · Agora", Me: &v.M, Room: rc.View, Tab: "chat", Data: data}
	if threadID != "" {
		td, err := u.thread(r, v, rc, threadID)
		if err != nil {
			u.serverError(w, r, err)
			return
		}
		if composerErr != "" {
			td.Composer.Error = composerErr
			td.Composer.Body = r.PostFormValue("body")
		}
		data.Thread = td
		p.HasThread = true
		p.Title = "Thread · " + p.Title
	}
	if p.Side, _, err = u.sidebar(ctx, v, rm.Slug, ""); err != nil {
		u.serverError(w, r, err)
		return
	}
	cursor, _ := u.st.LatestEventID(ctx)
	p.Live = &liveData{Cursor: cursor, MeID: v.M.ID, Me: v.M.Handle, RoomID: rm.ID, Room: rm.Slug, ThreadID: threadID, LastSeq: rm.LastSeq, Page: "chat"}

	// Viewing the latest page reads the room, mentions included.
	if latest {
		_ = u.st.MarkRead(ctx, rm.ID, v.M.ID, rm.LastSeq)
		_ = u.st.AckRoom(ctx, v.M.ID, rm.ID)
	}
	u.render(w, r, http.StatusOK, "room", p)
}

func (u *UI) thread(r *http.Request, v *viewer, rc *roomContext, id string) (*threadData, error) {
	root, err := u.st.MessageByID(r.Context(), id)
	if err != nil || root.RoomID != rc.Room.ID {
		return nil, store.ErrNotFound
	}
	if root.ThreadID != nil {
		// A reply's link opens its thread.
		if root, err = u.st.MessageByID(r.Context(), *root.ThreadID); err != nil || root.RoomID != rc.Room.ID {
			return nil, store.ErrNotFound
		}
	}
	// ?replies_before=: an earlier page of replies (the "Load earlier"
	// link without script). Its own parameter: ?before= pages the main
	// list, and seqs are the room's, so sharing it would move both.
	before, _ := strconv.ParseInt(r.URL.Query().Get("replies_before"), 10, 64)
	replies, err := u.st.ListMessages(r.Context(), rc.Room.ID, store.ListOptions{ThreadID: root.ID, Before: before, Limit: pageSize})
	if err != nil {
		return nil, err
	}
	hasEarlier := len(replies) == pageSize
	// ?at=: a search result (0026). A reply older than the latest page
	// opens the thread at it: half a page up to it and every reply after
	// it (at most 200; with more, the thread opens at its latest page).
	hit := r.URL.Query().Get("at")
	if before == 0 && hit != "" && hasEarlier {
		if hm, err := u.st.MessageByID(r.Context(), hit); err == nil && hm.ThreadID != nil && *hm.ThreadID == root.ID && !hm.Deleted && hm.Seq < replies[0].Seq {
			upTo, err := u.st.ListMessages(r.Context(), rc.Room.ID, store.ListOptions{ThreadID: root.ID, Before: hm.Seq + 1, Limit: pageSize / 2})
			if err != nil {
				return nil, err
			}
			rest, err := u.st.ListMessages(r.Context(), rc.Room.ID, store.ListOptions{ThreadID: root.ID, Since: hm.Seq, Limit: 200})
			if err != nil {
				return nil, err
			}
			if len(rest) < 200 {
				replies, hasEarlier = append(upTo, rest...), len(upTo) == pageSize/2
			}
		}
	}
	base := roomURL(rc.Room.Slug)
	b := u.newMsgBuilder(r.Context(), v, rc, true)
	b.panel = true
	b.next = base + "/t/" + root.ID
	b.hit = hit
	b.loadUsage(append([]store.Message{root}, replies...)...)
	td := &threadData{Root: b.build(root), RoomURL: base, Count: plural(int64(root.ReplyCount), "reply", "replies"),
		Composer: composerData{Action: base + "/messages", Room: rc.Room.Slug, ThreadID: root.ID, InputID: "thread-input", Placeholder: "Reply in thread", Retired: rc.Room.Retired()}}
	u.composerPrefs(r.Context(), v, &td.Composer)
	if root.ReplyCount == 0 {
		td.Count = "No replies yet"
	}
	for _, m := range replies {
		td.Replies = append(td.Replies, b.build(m))
	}
	if td.Root.Task != nil {
		td.Jobs = u.taskJobs(r.Context(), v, td.Root.Task.ID)
		td.Home = u.taskHome(r.Context(), v, base, td.Root.Task.ID)
		td.TaskCost = u.taskCost(r.Context(), v, td.Root.Task.ID, root.CreatedAt)
	}
	if hasEarlier {
		td.EarlierBefore = replies[0].Seq
		td.Earlier = base + "/t/" + root.ID + "?replies_before=" + strconv.FormatInt(replies[0].Seq, 10)
	}
	return td, nil
}

// around loads the messages around id, for opening a search result: half a
// page up to it (or, for a reply, its thread's root) and half a page after.
// ok is false when id is not a live message of the room; the room then
// opens as usual.
func (u *UI) around(ctx context.Context, roomID, id string) (msgs []store.Message, earlier, newer, ok bool, err error) {
	m, err := u.st.MessageByID(ctx, id)
	if err != nil || m.RoomID != roomID || m.Deleted {
		return nil, false, false, false, nil
	}
	anchor := m.Seq
	if m.ThreadID != nil {
		root, err := u.st.MessageByID(ctx, *m.ThreadID)
		if err != nil || root.RoomID != roomID {
			return nil, false, false, false, nil
		}
		anchor = root.Seq
	}
	half := pageSize / 2
	upTo, err := u.st.ListMessages(ctx, roomID, store.ListOptions{Before: anchor + 1, Limit: half})
	if err != nil {
		return nil, false, false, false, err
	}
	after, err := u.st.ListMessages(ctx, roomID, store.ListOptions{Since: anchor, Limit: half + 1})
	if err != nil {
		return nil, false, false, false, err
	}
	if len(after) > half {
		after, newer = after[:half], true
	}
	earlier = len(upTo) == half && upTo[0].Seq > 1
	return append(upTo, after...), earlier, newer, true, nil
}

// messagePartial renders one message as list items, for the live stream.
// ?in=thread renders it for the thread panel; ?after_day=YYYY-MM-DD adds a
// day separator when the message starts a new day; ?bare=1 never adds one.
func (u *UI) messagePartial(w http.ResponseWriter, r *http.Request, v *viewer) {
	rc, err := u.loadRoom(r.Context(), v, r.PathValue("room"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	m, err := u.st.MessageByID(r.Context(), r.PathValue("id"))
	if err != nil || m.RoomID != rc.Room.ID {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	inThread := q.Get("in") == "thread"
	b := u.newMsgBuilder(r.Context(), v, rc, inThread)
	b.panel = inThread
	b.next = localNext(q.Get("next"), roomURL(rc.Room.Slug))
	b.lastDay = q.Get("after_day")
	b.loadUsage(m)
	mv := b.build(m)
	if q.Get("bare") == "1" || inThread {
		mv.DaySep = false
	}
	u.renderPartial(w, "msg", mv)
}

// linkedMessage finds the message a short link names, in a room the viewer
// can see. Anything else is a plain not-found, so a link reveals nothing
// about a room the viewer isn't in.
func (u *UI) linkedMessage(w http.ResponseWriter, r *http.Request, v *viewer) (store.Message, store.Room, bool) {
	// The link names the message by its short id (0092); an older link
	// with the UUID moves to the short one.
	id, wasUUID, ok := shortid.Resolve(r.PathValue("id"))
	if !ok {
		u.notFound(w, r)
		return store.Message{}, store.Room{}, false
	}
	if wasUUID {
		http.Redirect(w, r, strings.TrimSuffix(r.URL.Path, r.PathValue("id"))+shortid.Of(id), http.StatusMovedPermanently)
		return store.Message{}, store.Room{}, false
	}
	m, err := u.st.MessageByID(r.Context(), id)
	if err != nil {
		u.notFound(w, r)
		return store.Message{}, store.Room{}, false
	}
	rm, err := u.st.RoomFor(r.Context(), m.RoomID, v.M.ID)
	if err != nil {
		u.notFound(w, r)
		return store.Message{}, store.Room{}, false
	}
	return m, rm, true
}

// messageLinkPath is where a message is read: its room at it, or its
// thread at it when it is a reply. ?at= highlights it there (0026).
func messageLinkPath(slug string, m store.Message) string {
	id := url.PathEscape(m.ID)
	if m.ThreadID != nil {
		return roomURL(slug) + "/t/" + url.PathEscape(*m.ThreadID) + "?at=" + id + "#tm-" + id
	}
	return roomURL(slug) + "?at=" + id + "#m-" + id
}

// messageLink serves /m/{id}, a message's short link (0074).
func (u *UI) messageLink(w http.ResponseWriter, r *http.Request, v *viewer) {
	m, rm, ok := u.linkedMessage(w, r, v)
	if !ok {
		return
	}
	http.Redirect(w, r, messageLinkPath(rm.Slug, m), http.StatusSeeOther)
}

// threadLink serves /t/{id}, a thread's short link (0074). The link of a
// reply opens the thread it is in.
func (u *UI) threadLink(w http.ResponseWriter, r *http.Request, v *viewer) {
	m, rm, ok := u.linkedMessage(w, r, v)
	if !ok {
		return
	}
	root := m.ID
	if m.ThreadID != nil {
		root = *m.ThreadID
	}
	http.Redirect(w, r, roomURL(rm.Slug)+"/t/"+url.PathEscape(root), http.StatusSeeOther)
}

// messagesPartial renders an earlier page of the room, for "load earlier".
func (u *UI) messagesPartial(w http.ResponseWriter, r *http.Request, v *viewer) {
	rc, err := u.loadRoom(r.Context(), v, r.PathValue("room"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	if before <= 0 {
		http.NotFound(w, r)
		return
	}
	// ?thread=<root id>: an earlier page of that thread's replies.
	threadID := r.URL.Query().Get("thread")
	base := roomURL(rc.Room.Slug)
	var b *msgBuilder
	if threadID != "" {
		root, err := u.st.MessageByID(r.Context(), threadID)
		if err != nil || root.RoomID != rc.Room.ID || root.ThreadID != nil {
			http.NotFound(w, r)
			return
		}
		b = u.newMsgBuilder(r.Context(), v, rc, true)
		b.panel = true
		b.next = base + "/t/" + root.ID
	} else {
		b = u.newMsgBuilder(r.Context(), v, rc, false)
		b.next = base
	}
	msgs, err := u.st.ListMessages(r.Context(), rc.Room.ID, store.ListOptions{ThreadID: threadID, Before: before, Limit: pageSize})
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	data := &roomPageData{InThread: threadID != ""}
	b.loadUsage(msgs...)
	for _, m := range msgs {
		data.Msgs = append(data.Msgs, b.build(m))
	}
	switch {
	case len(msgs) == pageSize && threadID != "":
		data.EarlierBefore = msgs[0].Seq
		data.Earlier = b.next + "?replies_before=" + strconv.FormatInt(msgs[0].Seq, 10)
	case len(msgs) == pageSize && msgs[0].Seq > 1:
		data.EarlierBefore = msgs[0].Seq
		data.Earlier = base + "?before=" + strconv.FormatInt(msgs[0].Seq, 10)
	case threadID == "":
		data.Start = true
	}
	u.renderPartial(w, "msgs", data)
}

// maxFormFiles bounds the files one no-script post may carry.
const maxFormFiles = 10

// postMessage is the composer without script: a normal form post, with any
// attached files uploaded through the same two API steps the script uses.
func (u *UI) postMessage(w http.ResponseWriter, r *http.Request, v *viewer) {
	rc, err := u.loadRoom(r.Context(), v, r.PathValue("room"))
	if err != nil {
		u.serverError(w, r, err)
		return
	}
	slug := rc.Room.Slug
	maxBytes := u.cfg.API.Config().MaxFileBytes
	r.Body = http.MaxBytesReader(w, r.Body, maxFormFiles*maxBytes+(1<<20))
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		err = r.ParseMultipartForm(8 << 20)
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
	} else {
		err = r.ParseForm()
	}
	if !u.stillSignedIn(w, r) {
		return
	}
	threadID := r.PostFormValue("thread_id")
	fail := func(msg string) {
		w.Header().Set("Cache-Control", "no-store")
		u.room(w, r, v, threadID, msg)
	}
	if err != nil {
		fail("The message was not sent. The files are larger than the upload limit. Nothing was sent.")
		return
	}
	var attachments []string
	if r.MultipartForm != nil {
		files := r.MultipartForm.File["files"]
		if len(files) > maxFormFiles {
			fail("The message was not sent. Attach at most 10 files at a time.")
			return
		}
		for _, fh := range files {
			if fh.Size == 0 && fh.Filename == "" {
				continue // the empty file input
			}
			id, msg := u.uploadFormFile(r, slug, fh)
			if msg != "" {
				fail("The message was not sent. " + fh.Filename + ": " + msg)
				return
			}
			attachments = append(attachments, id)
		}
	}
	body := r.PostFormValue("body")
	if strings.TrimSpace(body) == "" && len(attachments) == 0 {
		http.Redirect(w, r, backTo(slug, threadID), http.StatusSeeOther)
		return
	}
	in := map[string]any{"body": body, "attachments": attachments}
	if threadID != "" {
		in["thread_id"] = threadID
	}
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(rc.Room.ID)+"/messages", in)
	if !res.OK() {
		fail("The message was not sent. " + res.Message())
		return
	}
	var out struct {
		Message store.Message `json:"message"`
	}
	_ = res.Decode(&out)
	to := backTo(slug, threadID)
	if out.Message.ID != "" {
		if threadID != "" {
			to += "#tm-" + out.Message.ID
		} else {
			to += "#m-" + out.Message.ID
		}
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func backTo(slug, threadID string) string {
	if threadID != "" {
		return roomURL(slug) + "/t/" + url.PathEscape(threadID)
	}
	return roomURL(slug)
}

// uploadFormFile runs the two-step upload for one form file and returns the
// asset id, or a message saying why it failed.
func (u *UI) uploadFormFile(r *http.Request, slug string, fh *multipart.FileHeader) (string, string) {
	ct := fh.Header.Get("Content-Type")
	if ct == "" || ct == "application/octet-stream" {
		ct = guessType(fh.Filename)
	}
	if _, err := assets.NormalizeType(ct); err != nil {
		ct = "application/octet-stream"
	}
	res := u.apiCall(r, "POST", "/api/v1/rooms/"+url.PathEscape(slug)+"/assets", map[string]any{
		"filename": fh.Filename, "content_type": ct, "size": fh.Size})
	if !res.OK() {
		return "", res.Message()
	}
	var created struct {
		Asset store.Asset `json:"asset"`
	}
	if err := res.Decode(&created); err != nil || created.Asset.ID == "" {
		return "", "The upload could not start."
	}
	f, err := fh.Open()
	if err != nil {
		return "", "The file could not be read."
	}
	defer f.Close()
	res = u.apiCallType(r, "PUT", "/api/v1/assets/"+created.Asset.ID+"/content", created.Asset.ContentType, fh.Size, f)
	if !res.OK() {
		return "", res.Message()
	}
	return created.Asset.ID, ""
}

// guessType names a file's type from its extension when the browser did not.
func guessType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	switch ext {
	case ".md", ".markdown":
		return "text/markdown"
	case ".diff", ".patch":
		return "text/x-diff"
	case ".log", ".txt":
		return "text/plain"
	case ".json":
		return "application/json"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".toml":
		return "application/toml"
	case ".csv":
		return "text/csv"
	case ".go", ".py", ".rs", ".c", ".h", ".swift", ".sh", ".ts", ".js":
		return "text/plain"
	}
	if t := mime.TypeByExtension(ext); t != "" {
		return t
	}
	return "application/octet-stream"
}

// composerPrefs fills a composer from the viewer's preferences (or the
// defaults): its send keys and, when the server has voice, its language.
func (u *UI) composerPrefs(ctx context.Context, v *viewer, c *composerData) {
	p, err := u.st.Prefs(ctx, v.M.ID)
	if err != nil {
		p = store.DefaultPrefs
	}
	c.SendKey, c.SendKeyTouch = p.SendKey, p.SendKeyTouch
	c.Voice, c.VoiceLang = u.cfg.Voice, p.VoiceLanguage
	c.VoiceEnd, c.VoiceWait, c.VoiceReplies = p.VoiceEnd, p.VoiceWait, "off"
	if u.cfg.Speech {
		c.VoiceReplies = p.VoiceReplies
	}
	if c.Voice {
		c.Languages = voice.ByEnglish()
	}
}
