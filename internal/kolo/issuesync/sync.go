package issuesync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// MaxBody is the longest task body the sync writes (the server's limit).
const MaxBody = 40000

// Task is a task as the sync reads it.
type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Status    string    `json:"status"`
	Issue     *string   `json:"issue"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Entry is what the last sync saw of one issue and its task: the base for
// telling which side changed since.
type Entry struct {
	TaskID     string `json:"task_id,omitempty"`
	Title      string `json:"title"`
	Body       string `json:"body_sha256"`
	FileStatus string `json:"file_status"`
	TaskTitle  string `json:"task_title"`
	TaskBody   string `json:"task_body_sha256"`
	TaskStatus string `json:"task_status"`
	// Noted is the hash of the conflict notes last posted, so the same
	// notes are not posted again on every sync.
	Noted string `json:"noted,omitempty"`
}

// State is the sync's memory of one team and repository.
type State struct {
	Team   string           `json:"team"`
	Issues map[string]Entry `json:"issues"`
}

// LoadState reads the state file; a missing one is empty.
func LoadState(path, team string) (*State, error) {
	st := &State{Team: team, Issues: map[string]Entry{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if st.Team != team {
		return &State{Team: team, Issues: map[string]Entry{}}, nil
	}
	if st.Issues == nil {
		st.Issues = map[string]Entry{}
	}
	return st, nil
}

// Save writes the state file atomically.
func (s *State) Save(path string) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DefaultStatePath keeps the state inside the repository's .git folder:
// per checkout, never committed.
func DefaultStatePath(repo, team string) string {
	return filepath.Join(repo, ".git", "agora-issue-sync-"+team+".json")
}

// Report is what one sync did.
type Report struct {
	Created, Updated, Unchanged int
	// Notes are conflicts and things left alone, one line each.
	Notes []string
}

// Syncer syncs one team's tasks with one repository's issues/ folder.
type Syncer struct {
	Client *client.Client
	Team   string
	// Repo is the checkout; issues are Repo/issues/NNNN.md.
	Repo string
	// Ref, if set, is the git ref issues/ is read from (main,
	// origin/main) instead of the working copy (0051).
	Ref   string
	State string // state file (default DefaultStatePath)
	// DryRun reports what would change without changing anything.
	DryRun bool
}

func hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:8]) }

func clipBody(s string) string {
	if utf8.RuneCountInString(s) <= MaxBody {
		return s
	}
	r := []rune(s)
	return string(r[:MaxBody-60]) + "\n\n… (cut here; the whole issue is in the repository's issues/ folder)"
}

// statusFor maps an issue file's status to the task status it asks for
// when someone changed it in the file; "" means no change of the task.
func statusFor(file, task string) string {
	switch file {
	case "wontfix":
		return "cancelled"
	case "resolved", "closed":
		return "done"
	case "open", "in-progress":
		if task == "done" || task == "cancelled" {
			return "open"
		}
	}
	return ""
}

// Fingerprint changes whenever an issue file does: what a watcher
// compares to skip a sync when nothing in issues/ changed.
func (y *Syncer) Fingerprint(ctx context.Context) (string, error) {
	src, err := y.source()
	if err != nil {
		return "", err
	}
	return src.fingerprint(ctx)
}

// Sync runs once.
func (y *Syncer) Sync(ctx context.Context) (Report, error) {
	var rep Report
	statePath := y.State
	if statePath == "" {
		statePath = DefaultStatePath(y.Repo, y.Team)
	}
	src, err := y.source()
	if err != nil {
		return rep, err
	}
	st, err := LoadState(statePath, y.Team)
	if err != nil {
		return rep, err
	}
	var out struct {
		Tasks []Task `json:"tasks"`
	}
	if _, err := y.Client.JSON(ctx, "GET", "/api/v1/tasks"+client.Query("team", y.Team), nil, &out); err != nil {
		return rep, err
	}
	byIssue := map[string]Task{}
	for _, t := range out.Tasks {
		if t.Issue != nil {
			byIssue[*t.Issue] = t
		}
	}
	names, err := src.names(ctx)
	if err != nil {
		return rep, err
	}
	for _, name := range names {
		n := NumberOf(name)
		b, err := src.read(ctx, name)
		if err != nil {
			return rep, err
		}
		is, err := Parse(n, b)
		if err != nil {
			rep.Notes = append(rep.Notes, err.Error()+"; skipped")
			continue
		}
		body := clipBody(is.Body)
		base, had := st.Issues[n]
		t, has := byIssue[n]
		if !has {
			switch {
			case !Active(is.Status):
			case had && base.TaskID != "":
				rep.Notes = append(rep.Notes, fmt.Sprintf("issue %s: its task %s is gone (deleted); not making another", n, short(base.TaskID)))
				continue
			default:
				if !y.DryRun {
					var c struct {
						Task Task `json:"task"`
					}
					if _, err := y.Client.JSON(ctx, "POST", "/api/v1/tasks", map[string]any{"team": y.Team, "title": is.Title, "body": body, "issue": n}, &c); err != nil {
						return rep, fmt.Errorf("issue %s: creating its task: %w", n, err)
					}
					t = c.Task
				}
				rep.Created++
				st.Issues[n] = Entry{TaskID: t.ID, Title: is.Title, Body: hash(body), FileStatus: is.Status, TaskTitle: is.Title, TaskBody: hash(body), TaskStatus: orStr(t.Status, "open")}
				continue
			}
			st.Issues[n] = Entry{Title: is.Title, Body: hash(body), FileStatus: is.Status}
			continue
		}
		patch := map[string]any{}
		var notes []string
		// kept: the task's own value of a field is kept against the file;
		// its base is left as it was, so it stays "changed on the task".
		kept := map[string]bool{}
		// Whether the file changed after the task: asked only when both
		// sides changed (on a ref it is a git log per file).
		fileNewer := func() bool { return src.modTime(ctx, name).After(t.UpdatedAt) }
		field := func(key, fileVal, fileBase, taskVal, taskBase string, cmp func(string) string) {
			if cmp(fileVal) == cmp(taskVal) {
				return
			}
			fileChanged := !had || cmp(fileVal) != fileBase
			taskChanged := had && cmp(taskVal) != taskBase
			switch {
			case fileChanged && taskChanged && !fileNewer():
				notes = append(notes, fmt.Sprintf("The %s was changed both on the task and in issues/%s; the task's change is newer and is kept. Edit the issue file to change it there.", key, name))
				kept[key] = true
			case fileChanged && taskChanged:
				notes = append(notes, fmt.Sprintf("The %s was changed both on the task and in issues/%s; the issue file's change is newer and replaces the task's.", key, name))
				patch[key] = fileVal
			case taskChanged:
				// Only the task changed: the file is the source, but
				// the edit isn't lost silently.
				notes = append(notes, fmt.Sprintf("The task's %s differs from issues/%s, which is the source for it; it is kept until the issue file changes.", key, name))
				kept[key] = true
			default:
				patch[key] = fileVal
			}
		}
		id := func(s string) string { return s }
		field("title", is.Title, base.Title, t.Title, base.TaskTitle, id)
		field("body", body, base.Body, t.Body, base.TaskBody, hash)
		taskStatus := t.Status
		if had && is.Status != base.FileStatus {
			if want := statusFor(is.Status, t.Status); want != "" && want != t.Status {
				if t.Status != base.TaskStatus && !fileNewer() {
					notes = append(notes, fmt.Sprintf("issues/%s was set %s, but the task's status (%s) changed later and is kept.", name, is.Status, t.Status))
				} else {
					patch["status"] = want
					taskStatus = want
					notes = append(notes, fmt.Sprintf("issues/%s was set %s, so the task is now %s.", name, is.Status, want))
				}
			}
		}
		// The same notes are not posted again on the next sync.
		noted := base.Noted
		if len(notes) > 0 {
			if h := hash(strings.Join(notes, "\n")); h != base.Noted {
				noted = h
				patch["note"] = "**Issue sync:** " + strings.Join(notes, " ")
			}
			for _, x := range notes {
				rep.Notes = append(rep.Notes, "issue "+n+": "+x)
			}
		}
		if len(patch) == 0 {
			rep.Unchanged++
		} else {
			if !y.DryRun {
				var u struct {
					Task Task `json:"task"`
				}
				if _, err := y.Client.JSON(ctx, "PATCH", "/api/v1/tasks/"+client.Esc(t.ID), patch, &u); err != nil {
					return rep, fmt.Errorf("issue %s: updating task %s: %w", n, short(t.ID), err)
				}
				t = u.Task
				taskStatus = t.Status
			}
			if _, ok := patch["title"]; ok || patch["body"] != nil || patch["status"] != nil {
				rep.Updated++
			} else {
				rep.Unchanged++
			}
		}
		e := Entry{TaskID: t.ID, Title: is.Title, Body: hash(body), FileStatus: is.Status,
			TaskTitle: t.Title, TaskBody: hash(t.Body), TaskStatus: taskStatus, Noted: noted}
		if kept["title"] {
			e.TaskTitle = base.TaskTitle
		}
		if kept["body"] {
			e.TaskBody = base.TaskBody
		}
		st.Issues[n] = e
	}
	if y.DryRun {
		return rep, nil
	}
	return rep, st.Save(statePath)
}

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func orStr(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
