package main

import (
	"github.com/Kolonnade/Agora/internal/kolo/client"
)

const helpRoom = `usage: kolo room retire <room> [--json]
       kolo room unretire <room> [--json]

retire archives a room: it becomes read-only (no new messages, replies,
edits, uploads, pins, tasks, claims or invites, and no agent runs) and is
kept, still readable and searchable. Nothing is deleted. The room's owner
may retire it, and so may a team's PM for a work room it opened.

unretire opens a retired room again (owner only).
`

func cmdRoom(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("room needs retire or unretire")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "retire", "unretire":
	default:
		return usagef("room needs retire or unretire, not %q", sub)
	}
	f := newFlags("room " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("room %s needs one room", sub)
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
	if sub == "retire" {
		a.printf("retired #%s: archived and read-only\n", out.Room.Slug)
		return nil
	}
	a.printf("un-retired #%s\n", out.Room.Slug)
	return nil
}
