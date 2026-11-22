package archive_test

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/archive"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

func TestMain(m *testing.M) { tu.Main(m) }

func builder(e *tu.Env) *archive.Builder {
	return &archive.Builder{Store: e.Store, Assets: e.Assets, BaseURL: e.URL, TempDir: e.T.TempDir(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func at(t time.Time) func() time.Time { return func() time.Time { return t } }

type archiveResp struct {
	Archive store.Archive `json:"archive"`
}

func request(t *testing.T, c *tu.Client, room string, want int) store.Archive {
	t.Helper()
	var out archiveResp
	c.Do("POST", "/api/v1/rooms/"+room+"/archives", nil).Expect(t, want).JSON(t, &out)
	return out.Archive
}

func list(t *testing.T, c *tu.Client, room string) []store.Archive {
	t.Helper()
	var out struct {
		Archives []store.Archive `json:"archives"`
	}
	c.Do("GET", "/api/v1/rooms/"+room+"/archives", nil).Expect(t, http.StatusOK).JSON(t, &out)
	return out.Archives
}

// unzip reads a zip into name -> contents.
func unzip(t *testing.T, b []byte) (map[string]string, []string) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	files := map[string]string{}
	var names []string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(data)
		names = append(names, f.Name)
	}
	return files, names
}

// TestRoomArchive: asking for an archive returns at once (preparing) and a
// second request returns the same one; the builder makes a zip with every
// part, threads, a deleted and an edited message, a task and the files,
// and no email addresses, keys or key ids; the requester gets a notice in
// the room and an inbox item; only the requester and the owner can
// download it; it expires after 48 hours (0033).
func TestRoomArchive(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex, blake, carol := e.Member("alex"), e.Member("blake"), e.Member("carol")
	rm := e.TeamRoom(alex, "Studio", blake)
	a, b := e.As(alex), e.As(blake)

	notes := []byte("# Notes\n\nthe plan")
	file := a.Upload(rm.Slug, "notes (v2).md", "text/markdown", notes)
	img := b.Upload(rm.Slug, "photo.png", "image/png", tu.PNG(t, 64, 48))
	root := a.Post(rm.Slug, "Here is the plan @blake", map[string]any{"attachments": []string{file.ID}})
	b.Post(rm.Slug, "Looks good", map[string]any{"thread_id": root.ID})
	b.Post(rm.Slug, "One more thing", map[string]any{"thread_id": root.ID, "attachments": []string{img.ID}})
	gone := b.Post(rm.Slug, "secret plan, do not keep")
	b.Do("DELETE", "/api/v1/messages/"+gone.ID, nil).Expect(t, http.StatusNoContent)
	edited := a.Post(rm.Slug, "first draft")
	a.Do("PATCH", "/api/v1/messages/"+edited.ID, map[string]any{"body": "second draft"}).Expect(t, http.StatusOK)
	var task struct {
		Task store.Task `json:"task"`
	}
	a.Do("POST", "/api/v1/tasks", map[string]any{"room": rm.Slug, "title": "Ship the plan", "body": "Before Friday", "assignee": "blake"}).
		Expect(t, http.StatusCreated).JSON(t, &task)
	keyID, secret := e.AgentKey(alex, "helper")
	e.Bearer(secret).Post(rm.Slug, "posted with a key")

	// Only the owner may ask; a member and a stranger may not.
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/archives", nil).Expect(t, http.StatusForbidden)
	e.As(carol).Do("POST", "/api/v1/rooms/"+rm.Slug+"/archives", nil).Expect(t, http.StatusNotFound)
	// Returns at once, preparing; asking again returns the same one.
	x := request(t, a, rm.Slug, http.StatusAccepted)
	if x.Status != "preparing" || x.ID == "" || x.RequestedBy != "alex" || !strings.HasSuffix(x.URL, "/api/v1/rooms/"+rm.Slug+"/archives/"+x.ID) {
		t.Fatalf("requested %+v", x)
	}
	if again := request(t, a, rm.Slug, http.StatusOK); again.ID != x.ID {
		t.Fatalf("second request made %s, want %s", again.ID, x.ID)
	}
	if l := list(t, a, rm.Slug); len(l) != 1 || l[0].Status != "preparing" {
		t.Fatalf("owner's list %+v", l)
	}
	if l := list(t, b, rm.Slug); len(l) != 0 {
		t.Fatalf("member sees others' archives: %+v", l)
	}
	dl := "/api/v1/rooms/" + rm.Slug + "/archives/" + x.ID
	if r := a.Do("GET", dl, nil).Expect(t, http.StatusConflict); r.ErrCode() != "not_ready" {
		t.Fatalf("download while preparing: %s", r.Body)
	}

	start := time.Now()
	bl := builder(e)
	bl.BuildPending(ctx, at(start))
	l := list(t, a, rm.Slug)
	if len(l) != 1 || l[0].Status != "ready" || l[0].Size == 0 || l[0].ExpiresAt == nil || !l[0].ExpiresAt.Equal(start.Add(48*time.Hour).Truncate(time.Microsecond)) {
		t.Fatalf("after build %+v", l)
	}

	// The notice in the room and the requester's inbox item.
	var page struct {
		Messages []store.Message `json:"messages"`
	}
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &page)
	notice := page.Messages[len(page.Messages)-1]
	if !strings.Contains(notice.Body, "Archive ready.") || !strings.Contains(notice.Body, e.URL+dl) || notice.Author.Handle != "alex" {
		t.Fatalf("notice %+v", notice)
	}
	var item *store.InboxItem
	for _, it := range a.Inbox() {
		if it.Reason == "archive" {
			it := it
			item = &it
		}
	}
	if item == nil || item.Archive == nil || item.Archive.ID != x.ID || item.Archive.Status != "ready" || item.Archive.Path != dl ||
		item.Message == nil || item.Message.ID != notice.ID {
		t.Fatalf("inbox item %+v", item)
	}
	for _, it := range b.Inbox() {
		if it.Reason == "archive" {
			t.Fatalf("member got the archive item: %+v", it)
		}
	}

	// Permissions: a member who didn't ask, a stranger, the wrong room, a
	// key without assets:read and a key for another room get nothing.
	b.Do("GET", dl, nil).Expect(t, http.StatusNotFound)
	e.As(carol).Do("GET", dl, nil).Expect(t, http.StatusNotFound)
	other := e.Room(alex, "Other")
	a.Do("GET", "/api/v1/rooms/"+other.Slug+"/archives/"+x.ID, nil).Expect(t, http.StatusNotFound)
	_, ro := e.Key(alex, api.KeyRequest{Label: "reader", Scopes: []string{"rooms:read"}})
	e.Bearer(ro).Do("GET", dl, nil).Expect(t, http.StatusForbidden)
	_, elsewhere := e.Key(alex, api.KeyRequest{Label: "elsewhere", Scopes: []string{"rooms:read", "assets:read"}, RoomIDs: []string{other.ID}})
	e.Bearer(elsewhere).Do("GET", dl, nil).Expect(t, http.StatusNotFound)
	_, full := e.Key(alex, api.KeyRequest{Label: "full", Scopes: []string{"rooms:read", "assets:read"}})
	e.Bearer(full).Do("GET", dl, nil).Expect(t, http.StatusOK)

	// The owner downloads it, and the zip holds everything.
	r := a.Do("GET", dl, nil).Expect(t, http.StatusOK)
	if r.Header.Get("Content-Type") != "application/zip" || !strings.Contains(r.Header.Get("Content-Disposition"), `filename="`+rm.Slug+"-archive-") {
		t.Fatalf("headers %v", r.Header)
	}
	files, names := unzip(t, r.Body)
	for _, want := range []string{"room.json", "messages.jsonl", "transcript.md", "tasks.json", "members.json", "README.txt",
		"files/" + file.ID + "-notes (v2).md", "files/" + img.ID + "-photo.png"} {
		if _, ok := files[want]; !ok {
			t.Errorf("missing %s in %v", want, names)
		}
	}
	if files["files/"+file.ID+"-notes (v2).md"] != string(notes) || files["files/"+img.ID+"-photo.png"] != string(tu.PNG(t, 64, 48)) {
		t.Errorf("file contents differ")
	}
	var roomJSON map[string]any
	if err := json.Unmarshal([]byte(files["room.json"]), &roomJSON); err != nil {
		t.Fatal(err)
	}
	if roomJSON["name"] != "Studio" || roomJSON["slug"] != rm.Slug || roomJSON["owner"] != "alex" || roomJSON["team"] != *rm.Team ||
		roomJSON["created_at"] == nil || roomJSON["archived_at"] == nil || roomJSON["retired_at"] != nil {
		t.Errorf("room.json %v", roomJSON)
	}
	// messages.jsonl: every message, oldest first, replies and the deleted
	// one included.
	var msgs []store.Message
	sc := bufio.NewScanner(strings.NewReader(files["messages.jsonl"]))
	for sc.Scan() {
		var m store.Message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		msgs = append(msgs, m)
	}
	var seqs []int64
	byID := map[string]store.Message{}
	for _, m := range msgs {
		seqs = append(seqs, m.Seq)
		byID[m.ID] = m
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] <= seqs[i-1] {
			t.Fatalf("not oldest first: %v", seqs)
		}
	}
	if g := byID[gone.ID]; !g.Deleted || g.Body != "" {
		t.Errorf("deleted message %+v", g)
	}
	if ed := byID[edited.ID]; ed.EditedAt == nil || ed.Body != "second draft" {
		t.Errorf("edited message %+v", ed)
	}
	if rt := byID[root.ID]; len(rt.Attachments) != 1 || rt.Attachments[0].ID != file.ID || rt.ReplyCount != 2 {
		t.Errorf("root %+v", rt)
	}
	replies := 0
	for _, m := range msgs {
		if m.ThreadID != nil && *m.ThreadID == root.ID {
			replies++
		}
		if m.Via != nil && m.Via.KeyID != "" {
			t.Errorf("key id in %+v", m)
		}
		if m.Task != nil && m.Task.ID != task.Task.ID {
			t.Errorf("task %+v", m.Task)
		}
	}
	if replies != 2 {
		t.Errorf("%d replies in messages.jsonl", replies)
	}
	// The transcript nests the thread under its first message and links
	// the files.
	tr := files["transcript.md"]
	iRoot, iReply, iNext := strings.Index(tr, "Here is the plan"), strings.Index(tr, "> Looks good"), strings.Index(tr, "This message was deleted")
	if iRoot < 0 || iReply < iRoot || iNext < iReply || !strings.Contains(tr, "[notes (v2).md](files/"+file.ID+"-notes%20%28v2%29.md)") ||
		!strings.Contains(tr, "> Files: [photo.png](files/"+img.ID+"-photo.png)") || !strings.Contains(tr, "second draft") || !strings.Contains(tr, "edited") ||
		strings.Contains(tr, "secret plan") || !strings.Contains(tr, "via helper") {
		t.Errorf("transcript:\n%s", tr)
	}
	// Tasks in the task file format.
	var tasks []store.Task
	if err := json.Unmarshal([]byte(files["tasks.json"]), &tasks); err != nil || len(tasks) != 1 || tasks[0].Title != "Ship the plan" {
		t.Errorf("tasks.json %s %v", files["tasks.json"], err)
	}
	found := false
	for name, body := range files {
		if strings.HasPrefix(name, "tasks/") && strings.HasSuffix(name, ".md") {
			found = strings.Contains(body, "— Ship the plan") && strings.Contains(body, "| **Status** | open |") && strings.Contains(body, "## Description\n\nBefore Friday") &&
				strings.Contains(body, "| **Task** | "+task.Task.ID+" |")
		}
	}
	if !found {
		t.Errorf("no task file in %v", names)
	}
	// Members without emails.
	var members []map[string]any
	if err := json.Unmarshal([]byte(files["members.json"]), &members); err != nil || len(members) != 2 {
		t.Fatalf("members.json %s %v", files["members.json"], err)
	}
	for _, m := range members {
		if _, ok := m["email"]; ok || m["handle"] == nil || m["kind"] != "person" {
			t.Errorf("member %v", m)
		}
	}
	// No secrets anywhere: emails, the key, its id, the bucket.
	full2, _ := e.Store.RoomFor(ctx, rm.ID, alex.ID)
	for name, body := range files {
		for _, bad := range []string{"@example.test", secret, keyID, full2.Bucket, "agora_"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
	}
	if !strings.Contains(files["README.txt"], "by @alex") || !strings.Contains(files["README.txt"], "messages.jsonl") {
		t.Errorf("README.txt:\n%s", files["README.txt"])
	}

	// Expiry: kept until 48 hours after it was ready, then deleted with its
	// bucket; the link stops working.
	bl.Expire(ctx, start.Add(47*time.Hour))
	if l := list(t, a, rm.Slug); l[0].Status != "ready" {
		t.Fatalf("expired early: %+v", l[0])
	}
	bl.Expire(ctx, start.Add(48*time.Hour+time.Minute))
	if l := list(t, a, rm.Slug); l[0].Status != "expired" {
		t.Fatalf("not expired: %+v", l[0])
	}
	if _, _, err := e.Provider.Get(ctx, x.Bucket, store.ArchiveKey(x.ID)); !errors.Is(err, pstore.ErrNotFound) {
		t.Fatalf("zip still stored: %v", err)
	}
	bkt, _ := e.Assets.ExportsBucket(rm.ID)
	if err := e.Provider.Put(ctx, bkt, "x", strings.NewReader("x"), pstore.ObjectInfo{}); !errors.Is(err, pstore.ErrNoBucket) {
		t.Fatalf("exports bucket not deleted: %v", err)
	}
	if r := a.Do("GET", dl, nil).Expect(t, http.StatusGone); r.ErrCode() != "expired" {
		t.Fatalf("expired download %s", r.Body)
	}
	// A new one can be asked for.
	if y := request(t, a, rm.Slug, http.StatusAccepted); y.ID == x.ID {
		t.Fatal("expired archive returned again")
	}
}

// TestRoomArchiveLimits: an archive past the size limit fails with a clear
// error, the requester is told, and can try again; a requester who isn't
// the owner can download only while still in the room; an expired link
// stops working even before the cleanup pass.
func TestRoomArchiveLimits(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Big", blake)
	a, b := e.As(alex), e.As(blake)
	noise := make([]byte, 64<<10)
	_, _ = rand.Read(noise)
	a.Upload(rm.Slug, "big.bin", "application/octet-stream", noise)

	x := request(t, a, rm.Slug, http.StatusAccepted)
	bl := builder(e)
	bl.MaxBytes = 4 << 10
	bl.BuildPending(ctx, time.Now)
	l := list(t, a, rm.Slug)
	if l[0].Status != "failed" || !strings.Contains(l[0].Error, "larger than this server's limit") {
		t.Fatalf("too large: %+v", l[0])
	}
	if r := a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/archives/"+x.ID, nil).Expect(t, http.StatusConflict); r.ErrCode() != "archive_failed" {
		t.Fatalf("download failed archive %s", r.Body)
	}
	var item *store.InboxItem
	for _, it := range a.Inbox() {
		if it.Reason == "archive" {
			it := it
			item = &it
		}
	}
	if item == nil || item.Archive == nil || item.Archive.Status != "failed" || item.Message != nil {
		t.Fatalf("failure inbox item %+v", item)
	}
	if _, _, err := e.Provider.Get(ctx, x.Bucket, store.ArchiveKey(x.ID)); err == nil {
		t.Fatal("failed archive left a zip")
	}
	// Try again with room to spare.
	y := request(t, a, rm.Slug, http.StatusAccepted)
	bl.MaxBytes = 0
	bl.BuildPending(ctx, time.Now)
	if got, _ := e.Store.ArchiveByID(ctx, y.ID); got.Status != "ready" {
		t.Fatalf("retry %+v", got)
	}

	// A requester who is not the owner (the lead that retired a work room):
	// only while still a member.
	bkt, _ := e.Assets.ExportsBucket(rm.ID)
	z, created, err := e.Store.RequestArchive(ctx, rm.ID, blake.ID, bkt)
	if err != nil || !created {
		t.Fatal(created, err)
	}
	bl.BuildPending(ctx, time.Now)
	dl := "/api/v1/rooms/" + rm.Slug + "/archives/" + z.ID
	b.Do("GET", dl, nil).Expect(t, http.StatusOK)
	a.Do("GET", dl, nil).Expect(t, http.StatusOK) // the owner too
	if l := list(t, b, rm.Slug); len(l) != 1 || l[0].ID != z.ID {
		t.Fatalf("requester's list %+v", l)
	}
	a.Do("DELETE", "/api/v1/rooms/"+rm.Slug+"/members/"+blake.ID, nil).Expect(t, http.StatusNoContent)
	b.Do("GET", dl, nil).Expect(t, http.StatusNotFound)

	// The link stops at expires_at even before the cleanup pass runs.
	if _, err := e.Pool.Exec(ctx, `UPDATE room_archives SET expires_at = now() - interval '1 minute' WHERE id = $1`, y.ID); err != nil {
		t.Fatal(err)
	}
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/archives/"+y.ID, nil).Expect(t, http.StatusGone)

	// A build left part way (the server stopped) is taken again after an
	// hour, not before.
	w := request(t, a, rm.Slug, http.StatusAccepted)
	now := time.Now()
	if c, err := e.Store.ClaimArchive(ctx, now); err != nil || c.ID != w.ID {
		t.Fatal(c, err)
	}
	if _, err := e.Store.ClaimArchive(ctx, now.Add(30*time.Minute)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("claimed twice: %v", err)
	}
	if c, err := e.Store.ClaimArchive(ctx, now.Add(store.ArchiveStale+time.Minute)); err != nil || c.ID != w.ID {
		t.Fatal(c, err)
	}
}

// TestRetireWithArchive: retiring with {"archive": true} asks for an
// archive; the retired room gets no notice, only the inbox item, and the
// archive downloads from the retired room (0033).
func TestRetireWithArchive(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	ctx := context.Background()
	alex, blake := e.Member("alex"), e.Member("blake")
	rm := e.Room(alex, "Done", blake)
	plain := e.Room(alex, "Plain")
	a := e.As(alex)
	a.Post(rm.Slug, "all done")

	// Without the option: no archive.
	var res struct {
		Room    store.Room     `json:"room"`
		Archive *store.Archive `json:"archive"`
	}
	a.Do("POST", "/api/v1/rooms/"+plain.Slug+"/retire", nil).Expect(t, http.StatusOK).JSON(t, &res)
	if res.Archive != nil || len(list(t, a, plain.Slug)) != 0 {
		t.Fatalf("archive without asking: %+v", res.Archive)
	}
	// A member can't retire, so asks for nothing.
	e.As(blake).Do("POST", "/api/v1/rooms/"+rm.Slug+"/retire", map[string]any{"archive": true}).Expect(t, http.StatusForbidden)
	if len(list(t, a, rm.Slug)) != 0 {
		t.Fatal("refused retire made an archive")
	}
	a.Do("POST", "/api/v1/rooms/"+rm.Slug+"/retire", map[string]any{"archive": true}).Expect(t, http.StatusOK).JSON(t, &res)
	if res.Room.RetiredAt == nil || res.Archive == nil || res.Archive.Status != "preparing" {
		t.Fatalf("retire with archive %+v %+v", res.Room, res.Archive)
	}
	var before struct {
		Messages []store.Message `json:"messages"`
	}
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &before)

	builder(e).BuildPending(ctx, time.Now)
	var after struct {
		Messages []store.Message `json:"messages"`
	}
	a.Do("GET", "/api/v1/rooms/"+rm.Slug+"/messages", nil).Expect(t, http.StatusOK).JSON(t, &after)
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("a notice was posted in the retired room: %+v", after.Messages[len(after.Messages)-1])
	}
	n := 0
	for _, it := range a.Inbox() {
		if it.Reason == "archive" && it.Archive != nil && it.Archive.Status == "ready" && it.Message == nil {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d archive inbox items", n)
	}
	r := a.Do("GET", res.Archive.Path, nil).Expect(t, http.StatusOK)
	files, _ := unzip(t, r.Body)
	var roomJSON map[string]any
	_ = json.Unmarshal([]byte(files["room.json"]), &roomJSON)
	if roomJSON["retired_at"] == nil || roomJSON["retired_by"] != "alex" || !strings.Contains(files["transcript.md"], "all done") {
		t.Fatalf("retired room archive: %v", roomJSON)
	}
	// The owner can still ask for another archive of the retired room.
	request(t, a, rm.Slug, http.StatusAccepted)
}
