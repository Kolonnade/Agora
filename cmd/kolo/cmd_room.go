package main

import (
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

const helpRoom = `usage: kolo room set <room> [--path PATH | --no-path] [--team TEAM | --no-team] [--json]
       kolo room retire <room> [--no-archive] [--json]
       kolo room unretire <room> [--json]
       kolo room delete <room> --confirm <room slug> [--now] [--json]
       kolo room restore <room> [--json]
       kolo room pending [--json]
       kolo room archive <room> [--wait] [-o file.zip | -o -] [--force] [--json]

set gives a room you own a project folder (0128), for example
~/Developer/brennanMKE/Projects: agents with workspace or full access start
their runs in the room there, so its AGENTS.md (or CLAUDE.md) applies, and
read and write files there. A runner uses it only when the folder exists on
its computer inside the agent's workspace (kolo runner --workspace). When
the folder is a git checkout, the runners report its repository and the
room gets a Git tab (kolo help git). --no-path clears it. --team links the
room to a team (slug) you own and are on: the room shows the team's tasks
and the team's lead leads it. --no-team unlinks it.

retire archives a room: it becomes read-only (no new messages, replies,
edits, uploads, pins, tasks, claims or invites, and no agent runs) and is
kept, still readable and searchable. Nothing is deleted. The room's owner
may retire it, and so may a team's lead for a work room it opened. Unless
--no-archive is given, a zip archive of the room is prepared too (see
archive).

unretire opens a retired room again (owner only).

delete deletes a room you own. It is hidden from every member at once, and
its messages, tasks, files and storage bucket are removed after the
server's grace period (14 days by default); until then, restore cancels
it and brings the room back exactly as it was. --confirm takes the room's
slug again. --now deletes at once, with no way back.

pending lists the rooms you own that are pending deletion, and when each
will be deleted.

archive asks for a zip archive of a room you own: room.json, every message
(messages.jsonl), a readable transcript.md with threads, the room's tasks
(tasks.json, tasks/<id>.md), its members (no email addresses) and every
file (files/). The server builds it in the background and keeps it for 48
hours; you get an inbox item when it is ready. --wait waits for it and
saves it in the current directory (or to -o file, also --output, - for stdout).
`

func cmdRoom(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("room needs set, retire, unretire, delete, restore, pending or archive")
	}
	sub, args := args[0], args[1:]
	if sub == "set" {
		return roomSet(a, args)
	}
	switch sub {
	case "retire", "unretire", "delete", "restore", "pending", "archive":
	default:
		return usagef("room needs retire, unretire, delete, restore, pending or archive, not %q", sub)
	}
	f := newFlags("room " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	var confirm *string
	var now, noArchive, wait, force *bool
	var out *string
	if sub == "retire" {
		noArchive = f.Bool("no-archive", false, "do not prepare a zip archive of the room")
	}
	if sub == "archive" {
		wait = f.Bool("wait", false, "wait until the archive is ready and save it")
		out = f.String("o", "", "save the archive to this file (- for stdout); implies --wait")
		f.StringVar(out, "output", "", "save the archive to this file (- for stdout); implies --wait")
		force = f.Bool("force", false, "overwrite an existing file")
	}
	if sub == "delete" {
		confirm = f.String("confirm", "", "the room's slug again, to confirm")
		now = f.Bool("now", false, "delete at once instead of after the grace period")
	}
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if sub == "pending" {
		if len(pos) != 0 {
			return usagef("room pending takes no arguments")
		}
		return roomPending(a, f, *asJSON)
	}
	if len(pos) != 1 {
		return usagef("room %s needs one room", sub)
	}
	if sub == "delete" {
		if *confirm == "" {
			return usagef("room delete needs --confirm <room slug>")
		}
		return roomDelete(a, f, pos[0], *confirm, *now, *asJSON)
	}
	if sub == "archive" {
		return roomArchiveCmd(a, f, pos[0], *wait, *out, *force, *asJSON)
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var res struct {
		Room struct {
			Slug string `json:"slug"`
		} `json:"room"`
		Archive *roomArchive `json:"archive"`
	}
	var body any
	if sub == "retire" && !*noArchive {
		body = map[string]any{"archive": true}
	}
	raw, err := c.JSON(a.ctx, "POST", "/api/v1/rooms/"+client.Esc(pos[0])+"/"+sub, body, &res)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	switch sub {
	case "retire":
		a.printf("retired #%s: archived and read-only\n", res.Room.Slug)
		if res.Archive != nil {
			a.printf("preparing a zip archive of #%s (archive %s); you get an inbox item when it is ready, or run kolo room archive %s --wait\n",
				res.Room.Slug, res.Archive.ID, res.Room.Slug)
		}
	case "restore":
		a.printf("restored #%s: its deletion is cancelled\n", res.Room.Slug)
	default:
		a.printf("un-retired #%s\n", res.Room.Slug)
	}
	return nil
}

func roomDelete(a *app, f *flags, room, confirm string, now, asJSON bool) error {
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	n := ""
	if now {
		n = "1"
	}
	var out struct {
		Room     string     `json:"room"`
		Status   string     `json:"status"`
		DeleteAt *time.Time `json:"delete_at"`
	}
	raw, err := c.JSON(a.ctx, "DELETE", "/api/v1/rooms/"+client.Esc(room)+client.Query("confirm", strings.TrimPrefix(confirm, "#"), "now", n), nil, &out)
	if err != nil {
		return err
	}
	if asJSON {
		return a.printJSON(raw)
	}
	if out.DeleteAt == nil {
		a.printf("deleting #%s now\n", out.Room)
		return nil
	}
	a.printf("#%s will be deleted on %s; until then, kolo room restore %s cancels it\n",
		out.Room, out.DeleteAt.Local().Format("2006-01-02 15:04"), out.Room)
	return nil
}

func roomPending(a *app, f *flags, asJSON bool) error {
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Rooms []struct {
			Slug     string    `json:"slug"`
			Name     string    `json:"name"`
			DeleteAt time.Time `json:"delete_at"`
		} `json:"rooms"`
	}
	raw, err := c.JSON(a.ctx, "GET", "/api/v1/me/rooms/pending-deletion", nil, &out)
	if err != nil {
		return err
	}
	if asJSON {
		return a.printJSON(raw)
	}
	if len(out.Rooms) == 0 {
		a.printf("no rooms pending deletion\n")
		return nil
	}
	for _, r := range out.Rooms {
		a.printf("#%s  %s  deleted on %s\n", r.Slug, r.Name, r.DeleteAt.Local().Format("2006-01-02 15:04"))
	}
	return nil
}
