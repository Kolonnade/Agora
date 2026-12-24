// Package archive builds zip archives of rooms (0033) and deletes them when
// they expire.
//
// An archive holds everything a room's members can see: room.json,
// messages.jsonl (every message as API JSON), transcript.md, tasks.json and
// tasks/<id>.md, members.json (no email addresses), files/<asset id>-<name>
// (the original of every file) and README.txt. It holds no API keys, run
// tokens or key ids.
//
// The zip is written to a temporary file as it is made, so neither it nor a
// file in it is ever held in memory, and then stored in the room's exports
// bucket (assets.ExportsBucket, not the room's own bucket: a room deletion that
// completes must not remove an archive before it expires).
package archive

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	pstore "github.com/Kolonnade/Poikile/store"

	"github.com/Kolonnade/Agora/internal/assets"
	"github.com/Kolonnade/Agora/internal/kolo/taskfiles"
	"github.com/Kolonnade/Agora/internal/store"
)

// Defaults for the server settings.
const (
	DefaultRetention = 48 * time.Hour // ROOM_ARCHIVE_HOURS
	DefaultMaxBytes  = 4 << 30        // ROOM_ARCHIVE_MAX_BYTES
)

// Builder builds and expires archives.
type Builder struct {
	Store  *store.Store
	Assets *assets.Service
	Log    *slog.Logger
	// BaseURL is the public origin, for the download link in notices.
	BaseURL string
	// Retention is how long a ready archive is kept (DefaultRetention).
	Retention time.Duration
	// MaxBytes bounds an archive's size (DefaultMaxBytes).
	MaxBytes int64
	// TempDir is where archives are spooled (os.TempDir when empty).
	TempDir string
}

func (b *Builder) log() *slog.Logger {
	if b.Log == nil {
		return slog.Default()
	}
	return b.Log
}

func (b *Builder) retention() time.Duration {
	if b.Retention <= 0 {
		return DefaultRetention
	}
	return b.Retention
}

func (b *Builder) maxBytes() int64 {
	if b.MaxBytes <= 0 {
		return DefaultMaxBytes
	}
	return b.MaxBytes
}

// BuildPending builds every archive waiting to be built, one at a time.
// now gives the time each one is ready at (and so when it expires).
func (b *Builder) BuildPending(ctx context.Context, now func() time.Time) {
	for ctx.Err() == nil {
		a, err := b.Store.ClaimArchive(ctx, now())
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		if err != nil {
			b.log().Error("claim archive", "err", err)
			return
		}
		b.Build(ctx, a, now)
	}
}

// Build makes one claimed archive, then marks it ready or failed and tells
// the requester.
func (b *Builder) Build(ctx context.Context, a store.Archive, now func() time.Time) {
	start := time.Now()
	size, sum, err := b.build(ctx, a, now())
	if err != nil {
		_ = b.Assets.Provider.Delete(ctx, a.Bucket, store.ArchiveKey(a.ID))
		b.dropBucket(ctx, a.Bucket)
		msg := failure(err, b.maxBytes())
		b.log().Error("room archive failed", "room", a.Room, "archive", a.ID, "err", err)
		out, ferr := b.Store.FailArchive(ctx, a.ID, msg)
		if ferr != nil {
			b.log().Error("fail archive", "archive", a.ID, "err", ferr)
			return
		}
		b.notify(ctx, out)
		return
	}
	t := now()
	out, err := b.Store.FinishArchive(ctx, a.ID, size, sum, t, t.Add(b.retention()))
	if err != nil {
		b.log().Error("finish archive", "archive", a.ID, "err", err)
		return
	}
	b.log().Info("room archive ready", "room", a.Room, "archive", a.ID, "bytes", size, "took", time.Since(start).Round(time.Millisecond))
	b.notify(ctx, out)
}

// errTooLarge means the archive passed MaxBytes.
var errTooLarge = errors.New("archive: larger than allowed")

// errRoomGone means the room was deleted before its archive was made.
var errRoomGone = errors.New("archive: room deleted")

func failure(err error, max int64) string {
	switch {
	case errors.Is(err, errTooLarge):
		return fmt.Sprintf("The archive would be larger than this server's limit of %s (ROOM_ARCHIVE_MAX_BYTES). Ask the server's operator to raise it, then try again.", humanBytes(max))
	case errors.Is(err, errRoomGone):
		return "The room was deleted before its archive could be made."
	}
	return "The archive could not be made because of a server error. Try again; if it keeps failing, tell the server's operator."
}

// notify posts the ready notice in the room (not in a retired room, or one
// pending deletion) and puts an inbox item in the requester's inbox.
func (b *Builder) notify(ctx context.Context, a store.Archive) {
	msgID := ""
	if a.Status == "ready" && a.RoomID != "" && a.RequestedByID != "" {
		if rm, err := b.Store.RoomForArchive(ctx, a.RoomID); err == nil && rm.RetiredAt == nil && rm.Status == "active" {
			body := fmt.Sprintf("**Archive ready.** A zip archive of this room (%s) is ready to download until %s: [download](%s). Only @%s and the room's owner can download it.",
				humanBytes(a.Size), a.ExpiresAt.UTC().Format("2006-01-02 15:04 UTC"), strings.TrimSuffix(b.BaseURL, "/")+a.Path, a.RequestedBy)
			m, err := b.Store.PostMessage(ctx, store.Post{RoomID: a.RoomID, AuthorID: a.RequestedByID, Body: body, Notice: true}, store.DefaultLimits)
			if err == nil {
				msgID = m.ID
			} else {
				b.log().Warn("archive notice", "room", a.Room, "err", err)
			}
		}
	}
	if err := b.Store.NotifyArchive(ctx, a, msgID); err != nil {
		b.log().Error("archive inbox item", "archive", a.ID, "err", err)
	}
}

// Expire deletes the zips of archives whose time is up at now, and their
// exports bucket once it is empty. It runs in the deletion worker's pass.
func (b *Builder) Expire(ctx context.Context, now time.Time) {
	list, err := b.Store.ArchivesToExpire(ctx, now)
	if err != nil {
		b.log().Error("archives to expire", "err", err)
		return
	}
	for _, a := range list {
		key := store.ArchiveKey(a.ID)
		if b.Assets.OnDelete != nil {
			b.Assets.OnDelete(a.Bucket, key)
		}
		if err := b.Assets.Provider.Delete(ctx, a.Bucket, key); err != nil && !errors.Is(err, pstore.ErrNotFound) {
			b.log().Error("delete archive", "archive", a.ID, "err", err)
			continue
		}
		b.dropBucket(ctx, a.Bucket)
		if err := b.Store.ExpireArchive(ctx, a.ID); err != nil {
			b.log().Error("expire archive", "archive", a.ID, "err", err)
			continue
		}
		b.log().Info("room archive expired", "room", a.Room, "archive", a.ID)
	}
}

// dropBucket removes an exports bucket if no other archive is in it.
func (b *Builder) dropBucket(ctx context.Context, bkt string) {
	if err := b.Assets.DeleteBucket(ctx, bkt); err != nil && !errors.Is(err, pstore.ErrBucketNotEmpty) {
		b.log().Warn("delete exports bucket", "bucket", bkt, "err", err)
	}
}

// build writes the zip to a temporary file and stores it.
func (b *Builder) build(ctx context.Context, a store.Archive, at time.Time) (int64, string, error) {
	if a.RoomID == "" {
		return 0, "", errRoomGone
	}
	rm, err := b.Store.RoomForArchive(ctx, a.RoomID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, "", errRoomGone
	}
	if err != nil {
		return 0, "", err
	}
	f, err := os.CreateTemp(b.TempDir, "agora-archive-*.zip")
	if err != nil {
		return 0, "", err
	}
	defer os.Remove(f.Name())
	defer f.Close()

	h := sha256.New()
	cw := &limitWriter{w: io.MultiWriter(f, h), max: b.maxBytes()}
	bw := bufio.NewWriterSize(cw, 64<<10)
	w := &writer{b: b, zw: zip.NewWriter(bw), at: at, a: a, rm: rm}
	if err := w.write(ctx); err != nil {
		return 0, "", err
	}
	if err := w.zw.Close(); err != nil {
		return 0, "", err
	}
	if err := bw.Flush(); err != nil {
		return 0, "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, "", err
	}
	if err := b.Assets.EnsureBucket(ctx, a.Bucket); err != nil {
		return 0, "", fmt.Errorf("exports bucket: %w", err)
	}
	if err := b.Assets.Provider.Put(ctx, a.Bucket, store.ArchiveKey(a.ID), f, pstore.ObjectInfo{ContentType: "application/zip", Size: cw.n}); err != nil {
		return 0, "", fmt.Errorf("store archive: %w", err)
	}
	return cw.n, hex.EncodeToString(h.Sum(nil)), nil
}

// limitWriter counts bytes and fails past max.
type limitWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n+int64(len(p)) > l.max {
		return 0, errTooLarge
	}
	n, err := l.w.Write(p)
	l.n += int64(n)
	return n, err
}

// writer writes one archive's entries.
type writer struct {
	b  *Builder
	zw *zip.Writer
	at time.Time
	a  store.Archive
	rm store.ArchiveRoom

	messages, threads int
	files             []store.Asset
	missing           []string
	tasks             int
}

func (w *writer) create(name string) (io.Writer, error) {
	return w.zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: w.at})
}

func (w *writer) json(name string, v any) error {
	out, err := w.create(name)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (w *writer) write(ctx context.Context) error {
	steps := []func(context.Context) error{w.messagesJSONL, w.transcript, w.tasksFiles, w.members, w.filesDir, w.roomJSON, w.readme}
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// pageSize is how many messages are read at a time.
const pageSize = 200

// clean drops what an archive must not carry from a message: the id of the
// API key it was posted with (the key's label stays).
func clean(m store.Message) store.Message {
	if m.Via != nil {
		v := *m.Via
		v.KeyID = ""
		m.Via = &v
	}
	if m.Task != nil {
		t := cleanTask(*m.Task)
		m.Task = &t
	}
	return m
}

// cleanTask drops the id of the runner that holds the task's worktree,
// which is the id of its API key (0252). Its name stays.
func cleanTask(t store.Task) store.Task {
	if t.PipelineRunner != nil {
		pr := *t.PipelineRunner
		pr.ID = ""
		t.PipelineRunner = &pr
	}
	return t
}

func (w *writer) messagesJSONL(ctx context.Context) error {
	out, err := w.create("messages.jsonl")
	if err != nil {
		return err
	}
	var after int64
	for {
		page, err := w.b.Store.AllMessages(ctx, w.rm.ID, after, pageSize)
		if err != nil {
			return err
		}
		for _, m := range page {
			line, err := json.Marshal(clean(m))
			if err != nil {
				return err
			}
			if _, err := out.Write(append(line, '\n')); err != nil {
				return err
			}
			w.messages++
			if m.ThreadID == nil && m.ReplyCount > 0 {
				w.threads++
			}
			after = m.Seq
		}
		if len(page) < pageSize {
			return nil
		}
	}
}

func (w *writer) transcript(ctx context.Context) error {
	out, err := w.create("transcript.md")
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(out)
	fmt.Fprintf(bw, "# %s (#%s)\n\n", oneLine(w.rm.Name), w.rm.Slug)
	if t := oneLine(w.rm.Topic); t != "" {
		fmt.Fprintf(bw, "%s\n\n", t)
	}
	fmt.Fprintf(bw, "Archived %s by @%s. Times are UTC. Thread replies are quoted under the message that started the thread.\n", stamp(w.at), w.a.RequestedBy)
	var since int64
	for {
		page, err := w.b.Store.ListMessages(ctx, w.rm.ID, store.ListOptions{Since: since, Limit: pageSize})
		if err != nil {
			return err
		}
		for _, m := range page {
			bw.WriteString("\n---\n\n")
			writeMessage(bw, m, "")
			if m.ReplyCount > 0 {
				if err := w.replies(ctx, bw, m.ID); err != nil {
					return err
				}
			}
			since = m.Seq
		}
		if len(page) < pageSize {
			break
		}
	}
	return bw.Flush()
}

func (w *writer) replies(ctx context.Context, bw *bufio.Writer, threadID string) error {
	var since int64
	for {
		page, err := w.b.Store.ListMessages(ctx, w.rm.ID, store.ListOptions{ThreadID: threadID, Since: since, Limit: pageSize})
		if err != nil {
			return err
		}
		for _, m := range page {
			bw.WriteString("\n")
			writeMessage(bw, m, "> ")
			since = m.Seq
		}
		if len(page) < pageSize {
			return nil
		}
	}
}

// writeMessage writes one message of the transcript, every line prefixed
// with quote (thread replies are quoted).
func writeMessage(bw *bufio.Writer, m store.Message, quote string) {
	who := "@" + m.Author.Handle
	if n := oneLine(m.Author.Name); n != "" && n != m.Author.Handle {
		who += " (" + n + ")"
	}
	if m.Via != nil && m.Via.Label != "" {
		who += " via " + oneLine(m.Via.Label)
	}
	head := "**" + who + "** · " + stamp(m.CreatedAt)
	if m.EditedAt != nil && !m.Deleted {
		head += " · edited"
	}
	var lines []string
	lines = append(lines, head, "")
	switch {
	case m.Deleted:
		lines = append(lines, "_This message was deleted._")
	default:
		lines = append(lines, strings.Split(strings.TrimRight(m.Body, "\n"), "\n")...)
	}
	if m.Task != nil {
		lines = append(lines, "", fmt.Sprintf("Task: %s (%s), tasks/%s", oneLine(m.Task.Title), m.Task.Status, taskFile(*m.Task)))
	}
	if len(m.Attachments) > 0 {
		var links []string
		for _, a := range m.Attachments {
			links = append(links, "["+mdText(a.Filename)+"]("+linkPath(filePath(a))+")")
		}
		lines = append(lines, "", "Files: "+strings.Join(links, ", "))
	}
	for _, l := range lines {
		if l == "" {
			bw.WriteString(strings.TrimRight(quote, " ") + "\n")
			continue
		}
		bw.WriteString(quote + l + "\n")
	}
}

func (w *writer) tasksFiles(ctx context.Context) error {
	list, err := w.b.Store.RoomTasks(ctx, w.rm.ID)
	if err != nil {
		return err
	}
	w.tasks = len(list)
	for i := range list {
		list[i] = cleanTask(list[i])
	}

	if err := w.json("tasks.json", list); err != nil {
		return err
	}
	for _, t := range list {
		out, err := w.create("tasks/" + taskFile(t))
		if err != nil {
			return err
		}
		if _, err := out.Write(taskfiles.Render(asTaskFile(t))); err != nil {
			return err
		}
	}
	return nil
}

// asTaskFile converts a task to the task file format's own type (0013),
// which mirrors the API's JSON.
func asTaskFile(t store.Task) taskfiles.Task {
	var out taskfiles.Task
	b, _ := json.Marshal(t)
	_ = json.Unmarshal(b, &out)
	return out
}

func taskFile(t store.Task) string { return taskfiles.FileName(asTaskFile(t)) }

// member is a room member in members.json: no email address, no ids.
type member struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Role   string `json:"role"`
}

func (w *writer) members(ctx context.Context) error {
	list, err := w.b.Store.RoomMembers(ctx, w.rm.ID)
	if err != nil {
		return err
	}
	out := make([]member, 0, len(list))
	for _, m := range list {
		out = append(out, member{Handle: m.Handle, Name: m.Name, Kind: m.Kind, Role: m.Role})
	}
	return w.json("members.json", out)
}

func (w *writer) filesDir(ctx context.Context) error {
	list, err := w.b.Store.AllAssets(ctx, w.rm.ID)
	if err != nil {
		return err
	}
	for _, a := range list {
		if a.Status != "ready" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		body, _, err := w.b.Assets.Open(ctx, w.rm.Bucket, a, "")
		if err != nil {
			// A file whose bytes are gone is listed in README.txt, not fatal.
			w.missing = append(w.missing, filePath(a))
			w.b.log().Warn("archive: file missing", "room", w.rm.Slug, "asset", a.ID, "err", err)
			continue
		}
		out, err := w.zw.CreateHeader(&zip.FileHeader{Name: filePath(a), Method: zip.Deflate, Modified: a.CreatedAt})
		if err == nil {
			_, err = io.Copy(out, body)
		}
		body.Close()
		if err != nil {
			return err
		}
		w.files = append(w.files, a)
	}
	return nil
}

func (w *writer) roomJSON(context.Context) error {
	return w.json("room.json", map[string]any{
		"name": w.rm.Name, "slug": w.rm.Slug, "topic": w.rm.Topic,
		"owner": w.rm.Owner, "owner_name": w.rm.OwnerName,
		"team": w.rm.Team, "team_name": w.rm.TeamName, "opened_by": w.rm.OpenedBy,
		"created_at": w.rm.CreatedAt, "retired_at": w.rm.RetiredAt, "retired_by": w.rm.RetiredBy,
		"archived_at": w.at, "archived_by": w.a.RequestedBy, "archive_id": w.a.ID,
		"messages": w.messages, "threads": w.threads, "tasks": w.tasks, "files": len(w.files),
	})
}

func (w *writer) readme(context.Context) error {
	out, err := w.create("README.txt")
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(out)
	fmt.Fprintf(bw, "Archive of the Agora room %s (#%s)\n\n", oneLine(w.rm.Name), w.rm.Slug)
	fmt.Fprintf(bw, "Made on %s by @%s, for the room's members.\n", stamp(w.at), w.a.RequestedBy)
	fmt.Fprintf(bw, "%d messages (%d threads), %d tasks, %d files.\n\n", w.messages, w.threads, w.tasks, len(w.files))
	bw.WriteString(`It holds only what the room's members could already see: no API keys,
run tokens or key ids, and no email addresses. Times are UTC.

room.json       The room: name, slug, topic, owner, team, when it was
                created, retired (archived) and when this archive was made.
messages.jsonl  Every message, one JSON object per line, oldest first, as
                the Agora API returns them (GET /api/v1/rooms/{room}/messages):
                id, seq, thread_id (the first message of its thread, or null),
                author, body (Markdown), mentions, attachments (file ids and
                names), edited_at and deleted (a deleted message has an empty
                body), and task for a task's announcement.
transcript.md   The room as a readable log. Thread replies are quoted under
                the message that started the thread; files link into files/.
tasks.json      The room's tasks as the API returns them.
tasks/<id>.md   One Markdown file per task, in the format of kolo's task
                files (kolo task sync).
members.json    The room's members: handle, name, kind (person or agent)
                and role.
files/          The original of every file in the room, named
                <file id>-<file name>.
`)
	if len(w.missing) > 0 {
		bw.WriteString("\nThese files could not be read from storage and are not included:\n")
		for _, m := range w.missing {
			bw.WriteString("  " + m + "\n")
		}
	}
	return bw.Flush()
}

// filePath is where a file goes in the archive: files/<id>-<name>.
func filePath(a store.Asset) string {
	return "files/" + a.ID + "-" + safeName(a.Filename)
}

// safeName keeps a filename to one plain path segment.
func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r < 0x20, r == 0x7f, r == '/', r == '\\', r == ':':
			return '_'
		}
		return r
	}, strings.TrimSpace(s))
	s = strings.TrimLeft(s, ".")
	if s == "" {
		s = "file"
	}
	for len(s) > 200 {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

// linkPath escapes a path for a Markdown link.
func linkPath(p string) string {
	r := strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29", "<", "%3C", ">", "%3E")
	return r.Replace(p)
}

func mdText(s string) string {
	return strings.NewReplacer("[", `\[`, "]", `\]`).Replace(oneLine(s))
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
