package main

import (
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

const helpRoom = `usage: kolo room retire <room> [--json]
       kolo room unretire <room> [--json]
       kolo room delete <room> --confirm <room slug> [--now] [--json]
       kolo room restore <room> [--json]
       kolo room pending [--json]

retire archives a room: it becomes read-only (no new messages, replies,
edits, uploads, pins, tasks, claims or invites, and no agent runs) and is
kept, still readable and searchable. Nothing is deleted. The room's owner
may retire it, and so may a team's PM for a work room it opened.

unretire opens a retired room again (owner only).

delete deletes a room you own. It is hidden from every member at once, and
its messages, tasks, files and storage bucket are removed after the
server's grace period (14 days by default); until then, restore cancels
it and brings the room back exactly as it was. --confirm takes the room's
slug again. --now deletes at once, with no way back.

pending lists the rooms you own that are pending deletion, and when each
will be deleted.
`

func cmdRoom(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("room needs retire, unretire, delete, restore or pending")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "retire", "unretire", "delete", "restore", "pending":
	default:
		return usagef("room needs retire, unretire, delete, restore or pending, not %q", sub)
	}
	f := newFlags("room " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	var confirm *string
	var now *bool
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
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Room struct {
			Slug string `json:"slug"`
		} `json:"room"`
	}
	raw, err := c.JSON(a.ctx, "POST", "/api/v1/rooms/"+client.Esc(pos[0])+"/"+sub, nil, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	switch sub {
	case "retire":
		a.printf("retired #%s: archived and read-only\n", out.Room.Slug)
	case "restore":
		a.printf("restored #%s: its deletion is cancelled\n", out.Room.Slug)
	default:
		a.printf("un-retired #%s\n", out.Room.Slug)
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
