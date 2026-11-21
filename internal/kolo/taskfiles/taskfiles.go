// Package taskfiles mirrors Agora tasks as Markdown files: one file per
// task, in a folder per team (<root>/<team>/<short-id>.md), so agents and
// people can read and grep tasks next to their code.
//
// The mirror is one-way: Agora is the source of truth. A file is rewritten
// whenever its task changes (or a full sync finds it differs), so local
// edits are overwritten, and files of tasks that are gone are removed.
// Files the mirror did not write (no task id row) are never touched.
//
// The format follows the issue files of the Issues workflow (issues/NNNN.md:
// "# <id> — <title>", a bold-field metadata table, "## Description"), so
// that a later two-way sync with a repository's issues folder can read and
// write the same shape. Parse reads a file back.
package taskfiles

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Task is a task as the API returns it (GET /api/v1/tasks).
type Task struct {
	ID        string     `json:"id"`
	TeamID    string     `json:"team_id"`
	Team      string     `json:"team"`
	RoomID    string     `json:"room_id"`
	Room      string     `json:"room"`
	MessageID string     `json:"message_id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	Status    string     `json:"status"`
	Assignee  *string    `json:"assignee"`
	ClaimedBy *string    `json:"claimed_by"`
	CreatedBy string     `json:"created_by"`
	DueAt     *time.Time `json:"due_at"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClaimedAt *time.Time `json:"claimed_at"`
	// The latest status note from whoever works the task (0023).
	StatusNote   string     `json:"status_note"`
	StatusNoteAt *time.Time `json:"status_note_at"`
	StatusNoteBy *string    `json:"status_note_by"`
}

// Marker ends every mirrored file. It tells readers the file is a copy.
const Marker = "<!-- Mirrored from Agora by kolo. Agora is the source of truth: edits to this file are overwritten. Change the task in Agora (kolo task update, or the task tools). -->"

const timeFormat = "2006-01-02 15:04 UTC"

var idRE = regexp.MustCompile(`^[0-9a-fA-F]{8}(-?[0-9a-fA-F]{4}){3}-?[0-9a-fA-F]{12}$`)

// ShortID is the first 8 characters of a task id, as kolo and the web show it.
func ShortID(id string) string {
	if len(id) > 8 {
		return strings.ToLower(id[:8])
	}
	return strings.ToLower(id)
}

// FileName is the task's file name inside its team's folder.
func FileName(t Task) string { return ShortID(t.ID) + ".md" }

// TeamDir is the folder name for a team: its slug when that is a safe path
// segment, else "team-" and the start of its id.
func TeamDir(t Task) string {
	s := strings.ToLower(strings.TrimSpace(t.Team))
	if s != "" && safeSeg.MatchString(s) {
		return s
	}
	return "team-" + ShortID(t.TeamID)
}

var safeSeg = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)

// Render is the file's content for a task.
func Render(t Task) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# %s — %s\n\n", ShortID(t.ID), oneLine(t.Title))
	b.WriteString("| | |\n|---|---|\n")
	row := func(k, v string) {
		if v == "" {
			v = "—"
		}
		fmt.Fprintf(&b, "| **%s** | %s |\n", k, cell(v))
	}
	row("Status", t.Status)
	row("Assignee", handle(t.Assignee))
	row("Claimed by", handle(t.ClaimedBy))
	if t.ClaimedAt != nil {
		row("Claimed", stamp(t.ClaimedAt))
	}
	if note := oneLine(t.StatusNote); note != "" {
		if by := handle(t.StatusNoteBy); by != "" {
			note += " (" + by + ", " + stamp(t.StatusNoteAt) + ")"
		} else if t.StatusNoteAt != nil {
			note += " (" + stamp(t.StatusNoteAt) + ")"
		}
		row("Status note", note)
	}
	row("Team", t.Team)
	room := ""
	if t.Room != "" {
		room = "#" + t.Room
	}
	row("Room", room)
	row("Created", stamp(&t.CreatedAt))
	row("Updated", stamp(&t.UpdatedAt))
	row("Due", stamp(t.DueAt))
	row("Created by", handle(&t.CreatedBy))
	row("Task", t.ID)
	row("Thread", t.MessageID)
	b.WriteString("\n## Description\n\n")
	if body := strings.TrimSpace(t.Body); body != "" {
		b.WriteString(body)
	} else {
		b.WriteString("_No description._")
	}
	b.WriteString("\n\n")
	b.WriteString(Marker)
	b.WriteString("\n")
	return b.Bytes()
}

func handle(h *string) string {
	if h == nil || strings.TrimSpace(*h) == "" {
		return ""
	}
	return "@" + strings.TrimPrefix(strings.TrimSpace(*h), "@")
}

func stamp(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return t.UTC().Format(timeFormat)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func cell(s string) string { return strings.ReplaceAll(oneLine(s), "|", `\|`) }

// File is a task file read back.
type File struct {
	// ShortID and Title are from the "# <short-id> — <title>" line.
	ShortID string
	Title   string
	// Fields are the metadata rows by their lower-case name ("status",
	// "claimed by", "task", ...), "—" read as "".
	Fields map[string]string
	// Body is the description, without the "_No description._" placeholder.
	Body string
	// Mirrored is set when the file ends with Marker: it was written by
	// the mirror.
	Mirrored bool
}

// TaskID is the full task id from the Task row.
func (f *File) TaskID() string { return f.Fields["task"] }

var rowRE = regexp.MustCompile(`^\|\s*\*\*(.+?)\*\*\s*\|\s*(.*?)\s*\|\s*$`)

// Parse reads a task file.
func Parse(b []byte) (*File, error) {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "# ") {
		return nil, errors.New("taskfiles: no title line")
	}
	f := &File{Fields: map[string]string{}}
	head := strings.TrimPrefix(lines[0], "# ")
	if id, title, ok := strings.Cut(head, " — "); ok {
		f.ShortID, f.Title = strings.TrimSpace(id), strings.TrimSpace(title)
	} else {
		f.Title = strings.TrimSpace(head)
	}
	i := 1
	for ; i < len(lines); i++ {
		l := lines[i]
		if strings.HasPrefix(l, "## ") {
			break
		}
		if m := rowRE.FindStringSubmatch(l); m != nil {
			v := strings.ReplaceAll(m[2], `\|`, "|")
			if v == "—" {
				v = ""
			}
			f.Fields[strings.ToLower(m[1])] = v
		}
	}
	if i < len(lines) {
		body := strings.Join(lines[i+1:], "\n")
		body = strings.TrimSpace(body)
		if rest, ok := strings.CutSuffix(body, Marker); ok {
			f.Mirrored = true
			body = strings.TrimSpace(rest)
		}
		if body == "_No description._" {
			body = ""
		}
		f.Body = body
	}
	return f, nil
}

// Mirror writes task files under Root.
type Mirror struct {
	// Root holds a folder per team.
	Root string
	// Strict refuses a symlinked Root, and replaces symlinks where a team
	// folder or task file should be, so writes never leave Root. The
	// runner sets it: the agents it mirrors for can write in the folder.
	// (Team folders and files are always replaced rather than followed.)
	Strict bool
}

// Changes counts what a sync did.
type Changes struct {
	Written, Removed, Unchanged int
}

func (c Changes) String() string {
	return fmt.Sprintf("%d written, %d removed, %d unchanged", c.Written, c.Removed, c.Unchanged)
}

// Path is where a task's file goes.
func (m *Mirror) Path(t Task) string {
	return filepath.Join(m.Root, TeamDir(t), FileName(t))
}

func (m *Mirror) ensureRoot() error {
	if m.Root == "" {
		return errors.New("taskfiles: no folder")
	}
	if m.Strict {
		if fi, err := os.Lstat(m.Root); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(m.Root); err != nil {
				return err
			}
		}
	}
	if err := os.MkdirAll(m.Root, 0o755); err != nil {
		return err
	}
	fi, err := os.Stat(m.Root)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("taskfiles: %s is not a folder", m.Root)
	}
	return nil
}

// ensureDir makes dir (directly inside Root) a real directory, replacing a
// symlink found there.
func ensureDir(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case err == nil && fi.Mode()&os.ModeSymlink != 0:
		if err := os.Remove(dir); err != nil {
			return err
		}
	case err == nil && fi.IsDir():
		return nil
	case err == nil:
		return fmt.Errorf("taskfiles: %s is not a folder", dir)
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	return os.Mkdir(dir, 0o755)
}

// Put writes a task's file unless it already has that content. It reports
// whether the file was written.
func (m *Mirror) Put(t Task) (bool, error) {
	if !idRE.MatchString(t.ID) {
		return false, fmt.Errorf("taskfiles: bad task id %q", t.ID)
	}
	if err := m.ensureRoot(); err != nil {
		return false, err
	}
	dir := filepath.Join(m.Root, TeamDir(t))
	if err := ensureDir(dir); err != nil {
		return false, err
	}
	path := filepath.Join(dir, FileName(t))
	want := Render(t)
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, want) {
			return false, nil
		}
	}
	// Write a new file and rename it into place: a reader never sees half a
	// file, and a symlink at path is replaced, not followed.
	tmp, err := os.CreateTemp(dir, ".task-*.tmp")
	if err != nil {
		return false, err
	}
	_, werr := tmp.Write(want)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr, os.Chmod(tmp.Name(), 0o644)); err != nil {
		os.Remove(tmp.Name())
		return false, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return false, err
	}
	return true, nil
}

// entry is a mirrored file found on disk.
type entry struct {
	path, id string
}

// scan lists the mirrored files under Root: <team>/<name>.md files whose
// Task row names a task and that end with Marker.
func (m *Mirror) scan() ([]entry, error) {
	teams, err := os.ReadDir(m.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []entry
	for _, d := range teams {
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			continue // symlinks report !IsDir and are skipped
		}
		dir := filepath.Join(m.Root, d.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".md") {
				continue
			}
			p := filepath.Join(dir, f.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			pf, err := Parse(b)
			if err != nil || !pf.Mirrored || !idRE.MatchString(pf.TaskID()) {
				continue
			}
			out = append(out, entry{path: p, id: strings.ToLower(pf.TaskID())})
		}
	}
	return out, nil
}

// Remove deletes the files of the task with this id. It reports whether
// any was removed.
func (m *Mirror) Remove(id string) (bool, error) {
	es, err := m.scan()
	if err != nil {
		return false, err
	}
	removed := false
	for _, e := range es {
		if e.id == strings.ToLower(id) {
			if err := os.Remove(e.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, err
			}
			removed = true
			removeIfEmpty(filepath.Dir(e.path))
		}
	}
	return removed, nil
}

// RemoveStale deletes the files of t found anywhere but its own path: the
// copy left in the old team's folder when a task moved team. It reports
// whether any was removed.
func (m *Mirror) RemoveStale(t Task) (bool, error) {
	es, err := m.scan()
	if err != nil {
		return false, err
	}
	keep, removed := m.Path(t), false
	for _, e := range es {
		if e.id != strings.ToLower(t.ID) || e.path == keep {
			continue
		}
		if err := os.Remove(e.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed = true
		removeIfEmpty(filepath.Dir(e.path))
	}
	return removed, nil
}

// Sync makes Root hold exactly these tasks: each is written (when its file
// differs) and every other mirrored file is removed, including a task's
// old file after it moved team.
func (m *Mirror) Sync(tasks []Task) (Changes, error) {
	var c Changes
	if err := m.ensureRoot(); err != nil {
		return c, err
	}
	keep := map[string]bool{}
	var errs []error
	for _, t := range tasks {
		keep[m.Path(t)] = true
		wrote, err := m.Put(t)
		switch {
		case err != nil:
			errs = append(errs, err)
		case wrote:
			c.Written++
		default:
			c.Unchanged++
		}
	}
	es, err := m.scan()
	if err != nil {
		return c, errors.Join(append(errs, err)...)
	}
	for _, e := range es {
		if keep[e.path] {
			continue
		}
		if err := os.Remove(e.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		c.Removed++
		removeIfEmpty(filepath.Dir(e.path))
	}
	return c, errors.Join(errs...)
}

// removeIfEmpty removes a team folder the mirror emptied.
func removeIfEmpty(dir string) {
	if es, err := os.ReadDir(dir); err == nil && len(es) == 0 {
		_ = os.Remove(dir)
	}
}
