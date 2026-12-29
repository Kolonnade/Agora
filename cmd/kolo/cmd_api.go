package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/taskfiles"
)

const helpWhoami = `usage: kolo whoami [--json]

Shows the member the key acts as, the key's label and mention
(@handle/label), its scopes and room allowlist.
`

func describeMe(a *app, me *client.Me) {
	name := me.Member.Name
	if name != "" {
		name = " (" + name + ")"
	}
	a.printf("member:  @%s%s\n", me.Member.Handle, name)
	if me.Key != nil {
		a.printf("key:     %s\nmention: %s\nscopes:  %s\n", me.Key.Label, me.Key.Mention, strings.Join(me.Key.Scopes, " "))
		if len(me.Key.RoomIDs) > 0 {
			a.printf("rooms:   limited to %s\n", strings.Join(me.Key.RoomIDs, ", "))
		}
	}
	if o := me.Onboarding; o != nil && o.Stage != "done" && o.Next != "" {
		a.printf("next:    %s\n", o.Next)
	}
}

func cmdWhoami(a *app, args []string) error {
	f := newFlags("whoami")
	asJSON := f.Bool("json", false, "print the JSON answer")
	if _, err := f.parse(args); err != nil {
		return err
	}
	c, r, err := a.client(f)
	if err != nil {
		return err
	}
	me, raw, err := c.Whoami(a.ctx)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	a.printf("server:  %s (profile %s)\n", r.URL, r.Name)
	describeMe(a, me)
	return nil
}

const helpRooms = `usage: kolo rooms [--json]

Lists the rooms you belong to with unread counts. A retired room (archived,
read-only) is marked.
`

func cmdRooms(a *app, args []string) error {
	f := newFlags("rooms")
	asJSON := f.Bool("json", false, "print the JSON answer")
	if _, err := f.parse(args); err != nil {
		return err
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Rooms []struct {
			Slug     string `json:"slug"`
			Name     string `json:"name"`
			Topic    string `json:"topic"`
			Unread   int64  `json:"unread"`
			Mentions int64  `json:"mentions"`
			Role     string `json:"role"`
			// A retired room: archived and read-only.
			RetiredAt *time.Time `json:"retired_at"`
		} `json:"rooms"`
	}
	raw, err := c.JSON(a.ctx, "GET", "/api/v1/rooms", nil, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	if len(out.Rooms) == 0 {
		a.printf("no rooms\n")
	}
	for _, r := range out.Rooms {
		extra := ""
		if r.Unread > 0 {
			extra = fmt.Sprintf("  %d unread", r.Unread)
		}
		if r.Mentions > 0 {
			extra += fmt.Sprintf(", %d mentions", r.Mentions)
		}
		topic := ""
		if r.Topic != "" {
			topic = "  — " + r.Topic
		}
		if r.RetiredAt != nil {
			extra += "  (retired)"
		}
		a.printf("#%-20s %s%s%s\n", r.Slug, r.Name, topic, extra)
	}
	return nil
}

const helpRead = `usage: kolo read <room> [--thread id] [--since seq] [--before seq] [--limit n] [--json]

Reads a room's latest messages, or those after --since / before --before
(by seq), or one thread's replies with --thread.
`

func cmdRead(a *app, args []string) error {
	f := newFlags("read")
	thread := f.String("thread", "", "a thread's first message id")
	since := f.Int64("since", 0, "only messages after this seq")
	before := f.Int64("before", 0, "the page before this seq")
	limit := f.Int("limit", 0, "at most this many (default 50, max 200)")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("read needs one room")
	}
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	defer a.relayGit(c, res, pos[0], false)
	q := client.Query("thread", *thread, "since", nz(*since), "before", nz(*before), "limit", nz(int64(*limit)))
	var out struct {
		Room     string           `json:"room"`
		Messages []client.Message `json:"messages"`
	}
	raw, err := c.JSON(a.ctx, "GET", "/api/v1/rooms/"+client.Esc(pos[0])+"/messages"+q, nil, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	if len(out.Messages) == 0 {
		a.printf("no messages\n")
	}
	for _, m := range out.Messages {
		printMessage(a, m)
	}
	return nil
}

func nz(v int64) string {
	if v == 0 {
		return ""
	}
	return strconv.FormatInt(v, 10)
}

func printMessage(a *app, m client.Message) {
	who := "@" + m.Author.Handle
	if m.Via != nil && m.Via.Label != "" {
		who += " via " + m.Via.Label
	}
	meta := []string{}
	if m.ThreadID != nil && *m.ThreadID != "" {
		meta = append(meta, "in thread "+*m.ThreadID)
	}
	if m.ReplyCount > 0 {
		meta = append(meta, fmt.Sprintf("%d replies", m.ReplyCount))
	}
	if m.NeedsHuman {
		meta = append(meta, "needs a human")
	}
	extra := ""
	if len(meta) > 0 {
		extra = "  (" + strings.Join(meta, ", ") + ")"
	}
	a.printf("[%d] %s  %s  %s%s\n", m.Seq, m.CreatedAt.Local().Format("2006-01-02 15:04"), who, m.ID, extra)
	body := m.Body
	if m.Deleted {
		body = "(deleted)"
	}
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		a.printf("    %s\n", line)
	}
	for _, at := range m.Attachments {
		a.printf("    [file %s  %s  %s  %d bytes]\n", at.ID, at.Filename, at.ContentType, at.Size)
	}
}

const helpPost = `usage: kolo post <room> [--thread id] [--attach file ...] [--json] <body ... | ->

Posts a Markdown message. The body is the remaining arguments joined with
spaces, or "-" to read it from stdin. Mention a person as @handle and an
agent as @handle/label. --attach (repeatable) uploads each file first and
attaches it; its type is detected from the name and contents.
`

func (a *app) readBody(pos []string) (string, error) {
	if len(pos) == 1 && pos[0] == "-" {
		b, err := io.ReadAll(io.LimitReader(a.stdin, 1<<20))
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\n"), nil
	}
	return strings.Join(pos, " "), nil
}

func cmdPost(a *app, args []string) error {
	f := newFlags("post")
	thread := f.String("thread", "", "reply in this thread (its first message's id)")
	var attach list
	f.Var(&attach, "attach", "upload and attach this file (repeatable)")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return usagef("post needs a room and a body")
	}
	room := pos[0]
	body, err := a.readBody(pos[1:])
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" && len(attach) == 0 {
		return usagef("the message body is empty")
	}
	for _, p := range attach {
		if _, err := os.Stat(p); err != nil {
			return err
		}
	}
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	defer a.relayGit(c, res, room, false)
	ids := []string{}
	for _, p := range attach {
		as, _, err := c.Upload(a.ctx, room, p, "", "")
		if err != nil {
			return fmt.Errorf("uploading %s: %w", p, err)
		}
		ids = append(ids, as.ID)
		a.errf("uploaded %s as %s (%s)\n", p, as.ID, as.ContentType)
	}
	in := map[string]any{"body": body, "attachments": ids}
	if *thread != "" {
		in["thread_id"] = *thread
	}
	var out struct {
		Message client.Message `json:"message"`
	}
	raw, err := c.JSON(a.ctx, "POST", "/api/v1/rooms/"+client.Esc(room)+"/messages", in, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	a.printf("posted %s in #%s (seq %d)\n", out.Message.ID, orDefault(out.Message.Room, room), out.Message.Seq)
	return nil
}

const helpUpload = `usage: kolo upload <room> <file> [--type mime] [--name filename] [--json]

Uploads a file (two steps: declare name, type and size, then send the
bytes) and prints its asset id, to attach to a message. Without --type the
MIME type comes from the extension, else from the first bytes.
`

func cmdUpload(a *app, args []string) error {
	f := newFlags("upload")
	typ := f.String("type", "", "MIME type (default: detected)")
	name := f.String("name", "", "display name (default: the file's base name)")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("upload needs a room and a file")
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	as, raw, err := c.Upload(a.ctx, pos[0], pos[1], *name, *typ)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	var warn struct {
		Warning string `json:"warning"`
	}
	_ = json.Unmarshal(raw, &warn)
	if warn.Warning != "" {
		a.errf("kolo: warning: %s\n", warn.Warning)
	}
	a.printf("%s\n", as.ID)
	a.errf("uploaded %s (%s, %d bytes)\n", as.Filename, as.ContentType, as.Size)
	return nil
}

const helpDownload = `usage: kolo download <asset-id> [-o file | -o - | --output file] [--variant thumb|display] [--force]

Downloads a file. It is saved under the name Agora gives it in the current
directory unless -o names a file (or - for stdout). An existing file is not
overwritten without --force.
`

func cmdDownload(a *app, args []string) error {
	f := newFlags("download")
	out := f.String("o", "", "output file, or - for stdout")
	f.StringVar(out, "output", "", "output file, or - for stdout")
	variant := f.String("variant", "", "image variant: thumb or display")
	force := f.Bool("force", false, "overwrite an existing file")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("download needs one asset id")
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	body, name, _, err := c.Download(a.ctx, pos[0], *variant)
	if err != nil {
		return err
	}
	defer body.Close()
	if *out == "-" {
		_, err := a.copyOut(body)
		return err
	}
	dest := *out
	if dest == "" {
		dest = name
		if dest == "" {
			dest = client.SafeFilename(pos[0])
		}
	}
	flag := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if *force {
		flag = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	w, err := os.OpenFile(dest, flag, 0o644)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%s exists; use --force to overwrite or -o to choose another name", dest)
	}
	if err != nil {
		return err
	}
	n, err := io.Copy(w, body)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dest)
		return err
	}
	abs, _ := filepath.Abs(dest)
	a.errf("saved %s (%d bytes)\n", abs, n)
	return nil
}

const helpInbox = `usage: kolo inbox [--since id] [--wait seconds] [--limit n] [--json]

Lists unacknowledged mentions, task assignments and thread replies
addressed to this key. --wait holds up to that many seconds (max 60) when
the inbox is empty. Acknowledge items with kolo ack.
`

func cmdInbox(a *app, args []string) error {
	f := newFlags("inbox")
	since := f.Int64("since", 0, "only items after this inbox id")
	wait := f.Int("wait", 0, "seconds to wait for an item if there are none (max 60)")
	limit := f.Int("limit", 0, "at most this many items (default 50, max 200)")
	asJSON := f.Bool("json", false, "print the JSON answer")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	items, err := c.Inbox(a.ctx, *since, *limit, *wait)
	if err != nil {
		return err
	}
	if *asJSON {
		b, _ := json.Marshal(map[string]any{"items": items})
		return a.printJSON(b)
	}
	if len(items) == 0 {
		a.printf("inbox is empty\n")
	}
	for _, raw := range items {
		var it client.InboxItem
		if err := json.Unmarshal(raw, &it); err != nil {
			continue
		}
		a.printf("%s\n", inboxLine(it))
	}
	return nil
}

func inboxLine(it client.InboxItem) string {
	s := fmt.Sprintf("%-6d %-10s #%s", it.ID, it.Reason, it.Room)
	if it.TaskID != nil && *it.TaskID != "" {
		s += "  task " + *it.TaskID
	}
	if m := it.Message; m != nil {
		who := "@" + m.Author.Handle
		if m.Via != nil && m.Via.Label != "" {
			who += " via " + m.Via.Label
		}
		line := strings.TrimSpace(strings.SplitN(m.Body, "\n", 2)[0])
		if r := []rune(line); len(r) > 100 {
			line = string(r[:100]) + "…"
		}
		thread := m.ID
		if m.ThreadID != nil && *m.ThreadID != "" {
			thread = *m.ThreadID
		}
		s += fmt.Sprintf("  %s  %s (thread %s)\n       %s", it.CreatedAt.Local().Format("01-02 15:04"), who, thread, line)
	}
	return s
}

const helpAck = `usage: kolo ack <inbox-id> ...

Acknowledges inbox items once handled.
`

func cmdAck(a *app, args []string) error {
	f := newFlags("ack")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		return usagef("ack needs at least one inbox id")
	}
	ids := make([]int64, len(pos))
	for i, p := range pos {
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil || id <= 0 {
			return usagef("inbox ids are numbers (got %q)", p)
		}
		ids[i] = id
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := c.Ack(a.ctx, id); err != nil {
			return fmt.Errorf("ack %d: %w", id, err)
		}
		a.printf("acknowledged %d\n", id)
	}
	return nil
}

const helpTask = `usage:
  kolo task list [--team t] [--room r] [--status s] [--assignee handle[/label]] [--query words] [--json]
  kolo task create <room> <title ...> [--body text | --body -] [--assignee @handle/label] [--json]
  kolo task create --team t [--room r] <title ...> [...]
  kolo task claim <task-id>
  kolo task update <task-id> [--status s] [--title t] [--body text | --body -] [--note text | --note -] [--status-note text] [--assignee @handle[/label]] [--build id] [--json]
  kolo task delete <task-id> [--json]
  kolo task move <task-id> --team t [--room r] [--json]
  kolo task move <task-id> --room r [--json]
  kolo task move --from a --team b [--status s] [--room r] [--json]
  kolo task move-worktree <task-id> --to RUNNER [--remote NAME | --from-main] [--json]
  kolo task workroom --team t <name ...> [--member h,h] [--task id,id] [--topic text] [--json]
  kolo task teams [--json]
  kolo task sync [DIR] [--team t] [--watch]
  kolo task issues --team t [REPO] [--dry-run] [--state FILE] [--ref REF] [--fetch] [--watch [--every 1m]]

Tasks belong to teams; you see the tasks of the teams you are on. A room
linked to a team shares its tasks: --room lists that team's tasks, and a
task created in a room belongs to the room's team. With --team, the room is
optional (the task is announced in one of the team's rooms you are in).
list --query keeps the tasks whose title has every word (case and
punctuation ignored); a number such as #0024, 0024 or 24 finds the task of
that issue, and the start of a task id finds that task. It does not search
bodies or threads.

issues keeps a team's tasks in step with a repository's issues/ folder
(issues/NNNN.md), one task per issue: a new open issue gets a task, edits
to an issue's title and description reach its task, and an issue set
wontfix, closed or open again in its file moves its task. The task's
status flows back into the file only through the pipeline's merge, which
marks the issue resolved. --ref REF (main, origin/main) reads issues/ from
that git ref instead of the working copy; --fetch runs git fetch origin
first. --watch keeps syncing every minute (--every) until stopped; to have
it run on its own, give it to kolo daemon: kolo config set --issues
TEAM=REPO [--issues-ref origin/main --issues-fetch] (kolo help daemon).

Statuses: open, claimed, blocked, needs_review, done, cancelled, and for
teams with the pipeline (kolo help team) needs_build, in_review,
changes_requested and approved. Claiming
fails (409) if someone already has the task. A note is posted in the
task's thread. --build is the id of the build you reviewed, with
--status approved in a pipeline. --status-note sets the task's status
note: one short line on where the work stands (done, next, blocked on
what), shown on the task in every room of its team and in task files ("" clears it). Cancel a task
with --status cancelled; delete removes it (its creator or the team's owner
only), leaving the announcement message.

move moves a task to another team (you must be on both, and be the task's
creator or the owner of its team). If its room is not linked to the new
team it is announced again in --room, or the first of the team's rooms you
are in, and the old thread says where it went. An assignee or claim by
someone not on the new team is cleared (a claimed task goes back to open).
With --from, every task of team a (or those with --status) moves: with
deleting the empty team, that merges two teams. With --room and no --team,
the task moves to another room of its own team (a work room): the team's
owner or lead, or the task's creator, may; it is announced again there and
keeps its claim.

move-worktree moves a pipeline task to another of your runners (kolo help
team). With several computers, each task lives on one: the runner that
first ran its coder holds its worktree, and its builds, merges and coder
runs go only there. --to names the runner (name, hostname or key id). The
new runner fetches branch agora/<task> from --remote (default origin) of the
coder's checkout when it next works the task: kolo runner --pipeline-push
pushes it there after each build. With --from-main, or when the branch
can't be fetched, the task starts again from main there, and its thread
says so. The task id may be its first 8 characters.

workroom opens a work room for a batch of a team's tasks (the team's lead or
owner, with the rooms:create scope): a room linked to the team, owned by
the team's owner, with the lead and the --member handles (only the team's
members, and only agents you could wake). The --task ids are announced
again in it, so their threads and the work stay out of the team's main room.

sync writes a Markdown copy of your tasks into DIR (default ./tasks), one
file per task: DIR/<team>/<id>.md, with the title, a table of status,
assignee, claim, team, room and dates, and the description. Files of tasks
that are gone are removed; other files are left alone. --watch keeps the
copy up to date from the event stream until interrupted (kolo daemon does
the same with kolo config set --tasks DIR). The copy is one-way: Agora is
the source of truth, and edits to the files are overwritten.
`

func cmdTask(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("task needs a subcommand: list, create, claim, update, delete, move, move-worktree, workroom, teams, sync or issues")
	}
	sub, args := args[0], args[1:]
	f := newFlags("task " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	switch sub {
	case "teams":
		if _, err := f.parse(args); err != nil {
			return err
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		var out struct {
			Teams []struct {
				Slug      string `json:"slug"`
				Name      string `json:"name"`
				OpenTasks int    `json:"open_tasks"`
				Rooms     []struct {
					Slug string `json:"slug"`
				} `json:"rooms"`
			} `json:"teams"`
		}
		raw, err := c.JSON(a.ctx, "GET", "/api/v1/teams", nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		if len(out.Teams) == 0 {
			a.printf("no teams\n")
		}
		for _, t := range out.Teams {
			var rooms []string
			for _, r := range t.Rooms {
				rooms = append(rooms, "#"+r.Slug)
			}
			a.printf("%-20s %3d open  %s  %s\n", t.Slug, t.OpenTasks, t.Name, strings.Join(rooms, " "))
		}
		return nil
	case "list", "ls":
		team := f.String("team", "", "only this team")
		room := f.String("room", "", "only the tasks of this room's team")
		status := f.String("status", "", "only this status")
		assignee := f.String("assignee", "", "only this assignee")
		query := f.String("query", "", "only tasks whose title (or issue number, or id) matches these words")
		if _, err := f.parse(args); err != nil {
			return err
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		var out struct {
			Tasks []task `json:"tasks"`
		}
		raw, err := c.JSON(a.ctx, "GET", "/api/v1/tasks"+client.Query("team", *team, "room", *room, "status", *status, "assignee", strings.TrimPrefix(*assignee, "@"), "q", *query), nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		if len(out.Tasks) == 0 {
			a.printf("no tasks\n")
		}
		for _, t := range out.Tasks {
			a.printf("%s\n", t.line())
		}
		return nil
	case "create", "new":
		body := f.String("body", "", "Markdown details, or - for stdin")
		assignee := f.String("assignee", "", "@handle or @handle/label")
		team := f.String("team", "", "the team the task belongs to")
		room := f.String("room", "", "with --team: the room to announce it in")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		in := map[string]any{}
		switch {
		case *team != "":
			in["team"] = *team
			if *room != "" {
				in["room"] = *room
			}
		case len(pos) > 0:
			in["room"], pos = pos[0], pos[1:]
		}
		if len(pos) < 1 || len(in) == 0 {
			return usagef("task create needs a room (or --team) and a title")
		}
		b := *body
		if b == "-" {
			if b, err = a.readBody([]string{"-"}); err != nil {
				return err
			}
		}
		in["title"] = strings.Join(pos, " ")
		if b != "" {
			in["body"] = b
		}
		if *assignee != "" {
			in["assignee"] = *assignee
		}
		return a.taskCall(f, *asJSON, "POST", "/api/v1/tasks", in, "created")
	case "claim":
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usagef("task claim needs one task id")
		}
		return a.taskCall(f, *asJSON, "POST", "/api/v1/tasks/"+client.Esc(pos[0])+"/claim", nil, "claimed")
	case "update":
		status := f.String("status", "", "new status")
		title := f.String("title", "", "new title")
		body := f.String("body", "", "new Markdown details, or - for stdin")
		note := f.String("note", "", "note posted in the task's thread, or - for stdin")
		statusNote := f.String("status-note", "", "the task's status note: where the work stands (\"\" clears it)")
		assignee := f.String("assignee", "", "@handle or @handle/label to assign it to (\"\" clears it); a hosted agent is woken in the task's thread")
		build := f.String("build", "", "with --status approved: the id of the build you reviewed")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usagef("task update needs one task id")
		}
		n := *note
		if n == "-" && *body == "-" {
			return usagef("only one of --body and --note can read stdin")
		}
		if n == "-" {
			if n, err = a.readBody([]string{"-"}); err != nil {
				return err
			}
		}
		set := map[string]bool{}
		f.Visit(func(fl *flagSetFlag) { set[fl.Name] = true })
		in := map[string]any{}
		if set["body"] {
			b := *body
			if b == "-" {
				if b, err = a.readBody([]string{"-"}); err != nil {
					return err
				}
			}
			in["body"] = b
		}
		if *title != "" {
			in["title"] = *title
		}
		if set["status-note"] {
			in["status_note"] = *statusNote
		}
		if set["assignee"] {
			in["assignee"] = *assignee
		}
		if *status == "" && n == "" && len(in) == 0 {
			return usagef("task update needs --status, --title, --body, --note, --status-note or --assignee")
		}
		if *status != "" {
			in["status"] = *status
		}
		if *build != "" {
			in["build"] = *build
		}
		if n != "" {
			in["note"] = n
		}
		return a.taskCall(f, *asJSON, "PATCH", "/api/v1/tasks/"+client.Esc(pos[0]), in, "updated")
	case "delete", "rm":
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usagef("task delete needs one task id")
		}
		return a.taskCall(f, *asJSON, "DELETE", "/api/v1/tasks/"+client.Esc(pos[0]), nil, "deleted")
	case "move-worktree":
		to := f.String("to", "", "the runner to move it to: its name, hostname or key id")
		remote := f.String("remote", "", "the git remote of the coder's checkout to fetch the task's branch from (default origin)")
		fromMain := f.Bool("from-main", false, "start the task again from the main branch there, without fetching")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 || *to == "" {
			return usagef("task move-worktree needs one task id and --to RUNNER")
		}
		if *remote != "" && *fromMain {
			return usagef("--remote and --from-main don't go together")
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		id, err := a.fullTaskID(c, pos[0])
		if err != nil {
			return err
		}
		var out struct {
			Task struct {
				task
				PipelineRunner *struct {
					Name string `json:"name"`
				} `json:"pipeline_runner"`
			} `json:"task"`
		}
		raw, err := c.JSON(a.ctx, "POST", "/api/v1/tasks/"+client.Esc(id)+"/move-worktree",
			map[string]any{"runner": *to, "remote": *remote, "from_main": *fromMain}, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		where := *to
		if out.Task.PipelineRunner != nil && out.Task.PipelineRunner.Name != "" {
			where = out.Task.PipelineRunner.Name
		}
		a.printf("moved to %s: %s\n", where, out.Task.line())
		switch {
		case *fromMain:
			a.printf("It starts again from main there.\n")
		default:
			a.printf("%s fetches branch agora/%s from %s when it next works the task; if it can't, the task starts again from main (the task's thread says which).\n",
				where, shortID(id), orDefault(*remote, "origin"))
		}
		return nil
	case "move", "mv":
		team := f.String("team", "", "the team to move to")
		room := f.String("room", "", "a room of that team to announce in again, if needed")
		from := f.String("from", "", "move every task of this team")
		status := f.String("status", "", "with --from: only tasks with this status")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if *team == "" {
			if *room == "" || *from != "" {
				return usagef("task move needs --team (or --room, to move a task to another room of its team)")
			}
			if len(pos) != 1 || *status != "" {
				return usagef("task move needs one task id")
			}
			return a.taskCall(f, *asJSON, "PATCH", "/api/v1/tasks/"+client.Esc(pos[0]), map[string]any{"room": *room}, "moved")
		}
		in := map[string]any{"team": *team}
		if *room != "" {
			in["room"] = *room
		}
		if *from == "" {
			if len(pos) != 1 || *status != "" {
				return usagef("task move needs one task id (or --from a team, with --status)")
			}
			return a.taskCall(f, *asJSON, "PATCH", "/api/v1/tasks/"+client.Esc(pos[0]), in, "moved")
		}
		if len(pos) != 0 {
			return usagef("task move --from takes no task id")
		}
		in["from"] = *from
		if *status != "" {
			in["status"] = *status
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		var out struct {
			Moved   []task `json:"moved"`
			Skipped []struct {
				Task    task   `json:"task"`
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"skipped"`
		}
		raw, err := c.JSON(a.ctx, "POST", "/api/v1/tasks/move", in, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		for _, t := range out.Moved {
			a.printf("moved: %s\n", t.line())
		}
		for _, s := range out.Skipped {
			a.printf("skipped: %s\n    %s\n", s.Task.line(), s.Message)
		}
		a.printf("%d moved, %d skipped\n", len(out.Moved), len(out.Skipped))
		return nil
	case "workroom", "work-room":
		team := f.String("team", "", "the team the room is for")
		members := f.String("member", "", "handles of the team's members to add, comma-separated")
		tasks := f.String("task", "", "ids of the team's tasks the room is for, comma-separated")
		topic := f.String("topic", "", "one-line topic")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if *team == "" || len(pos) == 0 {
			return usagef("task workroom needs --team and a room name")
		}
		in := map[string]any{"name": strings.Join(pos, " "), "members": splitList(*members), "tasks": splitList(*tasks)}
		if *topic != "" {
			in["topic"] = *topic
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		var out struct {
			Room struct {
				Slug string `json:"slug"`
				Name string `json:"name"`
			} `json:"room"`
			Members []struct {
				Handle string `json:"handle"`
			} `json:"members"`
			Tasks   []task `json:"tasks"`
			Skipped []struct {
				Task    task   `json:"task"`
				Message string `json:"message"`
			} `json:"skipped"`
		}
		raw, err := c.JSON(a.ctx, "POST", "/api/v1/teams/"+client.Esc(*team)+"/rooms", in, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		var hs []string
		for _, m := range out.Members {
			hs = append(hs, "@"+m.Handle)
		}
		a.printf("opened #%s (%s) for team %s: %s\n", out.Room.Slug, out.Room.Name, *team, strings.Join(hs, " "))
		for _, t := range out.Tasks {
			a.printf("moved: %s\n", t.line())
		}
		for _, s := range out.Skipped {
			a.printf("skipped: %s\n    %s\n", s.Task.line(), s.Message)
		}
		return nil
	case "issues":
		return cmdTaskIssues(a, f, args)
	case "sync":
		team := f.String("team", "", "only this team's tasks")
		watch := f.Bool("watch", false, "keep the copy up to date until interrupted")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) > 1 {
			return usagef("task sync takes one folder")
		}
		dir := "tasks"
		if len(pos) == 1 {
			dir = pos[0]
		}
		if dir, err = filepath.Abs(dir); err != nil {
			return err
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		w := &taskfiles.Watcher{Client: c, Mirror: &taskfiles.Mirror{Root: dir}, Team: *team}
		if *watch {
			logger := log.New(&termWriter{w: a.stderr}, "kolo task sync: ", log.LstdFlags)
			w.Logf = func(format string, args ...any) { logger.Printf(format, args...) }
			return w.Run(a.ctx)
		}
		ch, err := w.Sync(a.ctx)
		if err != nil {
			return err
		}
		a.printf("%s: %s\n", dir, ch)
		return nil
	}
	return usagef("unknown task subcommand %q", sub)
}

func splitList(s string) []string {
	out := []string{}
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

type task struct {
	ID         string    `json:"id"`
	StatusNote string    `json:"status_note"`
	Team       string    `json:"team"`
	Room       string    `json:"room"`
	Title      string    `json:"title"`
	Status     string    `json:"status"`
	Assignee   *string   `json:"assignee"`
	ClaimedBy  *string   `json:"claimed_by"`
	MessageID  string    `json:"message_id"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func (t task) line() string {
	s := fmt.Sprintf("%s  %-12s %s #%s  %s", t.ID, t.Status, t.Team, t.Room, t.Title)
	if t.Assignee != nil && *t.Assignee != "" {
		s += "  → @" + strings.TrimPrefix(*t.Assignee, "@")
	}
	if t.ClaimedBy != nil && *t.ClaimedBy != "" {
		s += "  (claimed by @" + strings.TrimPrefix(*t.ClaimedBy, "@") + ")"
	}
	if t.StatusNote != "" {
		s += "\n    note: " + t.StatusNote
	}
	return s
}

func (a *app) taskCall(f *flags, asJSON bool, method, path string, in any, verb string) error {
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Task task `json:"task"`
	}
	raw, err := c.JSON(a.ctx, method, path, in, &out)
	if err != nil {
		if client.IsStatus(err, 409) {
			return fmt.Errorf("someone else already has this task (409)")
		}
		return err
	}
	if asJSON {
		return a.printJSON(raw)
	}
	a.printf("%s: %s\n", verb, out.Task.line())
	return nil
}

// fullTaskID turns the start of a task's id (as notices show it, 8 hex
// digits) into the whole id: the one task of yours whose id starts so.
func (a *app) fullTaskID(c *client.Client, ref string) (string, error) {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if len(ref) == 36 {
		return ref, nil
	}
	var out struct {
		Tasks []task `json:"tasks"`
	}
	if _, err := c.JSON(a.ctx, "GET", "/api/v1/tasks"+client.Query("q", ref), nil, &out); err != nil {
		return "", err
	}
	var ids []string
	for _, t := range out.Tasks {
		if strings.HasPrefix(t.ID, ref) {
			ids = append(ids, t.ID)
		}
	}
	switch len(ids) {
	case 0:
		return "", fmt.Errorf("no task of yours has an id starting with %s", ref)
	case 1:
		return ids[0], nil
	}
	return "", fmt.Errorf("%d tasks have ids starting with %s: give more of the id", len(ids), ref)
}

const helpSearch = `usage: kolo search <query ...> [--room r] [--json]

Search messages, thread replies, tasks, pinned notes and file names in your
rooms and teams. Word beginnings match; quotes, -exclusions and OR work, and
so do from:@handle in:#room team:slug has:file is:message|reply|task|pin|file|artifact
after:YYYY-MM-DD before:YYYY-MM-DD.
`

func cmdSearch(a *app, args []string) error {
	f := newFlags("search")
	room := f.String("room", "", "only this room")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	q := strings.TrimSpace(strings.Join(pos, " "))
	if q == "" {
		return usagef("search needs a query")
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Results []struct {
			client.Message
			Kind    string `json:"kind"`
			Title   string `json:"title"`
			Status  string `json:"status"`
			Snippet string `json:"snippet"`
		} `json:"results"`
	}
	raw, err := c.JSON(a.ctx, "GET", "/api/v1/search"+client.Query("q", q, "room", *room), nil, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	if len(out.Results) == 0 {
		a.printf("no results\n")
	}
	for _, r := range out.Results {
		text := r.Snippet
		if text == "" {
			text = strings.SplitN(r.Body, "\n", 2)[0]
		}
		kind := r.Kind
		if r.Title != "" {
			kind += " " + r.Title
		}
		if r.Status != "" {
			kind += " (" + r.Status + ")"
		}
		text = strings.NewReplacer("<b>", "", "</b>", "", "\n", " ").Replace(text)
		a.printf("#%s [%d] @%s  %s  %s\n    %s\n", r.Room, r.Seq, r.Author.Handle, kind, r.ID, text)
	}
	return nil
}
