package main

import (
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

const helpPin = `usage:
  kolo pin list <room> [--json]
  kolo pin add <room> <text | ->            write a standalone note
  kolo pin add <room> --message <id>         pin a message of the room
  kolo pin edit <pin-id> <text | ->          change a note's text
  kolo pin remove <pin-id>                   unpin a message or remove a note

Pinned notes are a room's lasting facts: decisions, conventions, links.
Hosted agents are given a room's pins with every run. Every room member may
pin, edit and unpin; each change is announced in the room. A room has at
most 50 pins, and a note at most 4000 characters.
`

type pin struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"`
	MessageID *string       `json:"message_id"`
	Body      string        `json:"body"`
	Author    client.Author `json:"author"`
	PinnedBy  client.Author `json:"pinned_by"`
	Files     []string      `json:"files"`
	CreatedAt time.Time     `json:"created_at"`
}

func (p pin) line() string {
	text := strings.Join(strings.Fields(p.Body), " ")
	if r := []rune(text); len(r) > 100 {
		text = string(r[:100]) + "…"
	}
	what := "note by @" + p.Author.Handle
	if p.Kind == "message" {
		what = "message from @" + p.Author.Handle
	}
	return p.ID + "  " + p.CreatedAt.Local().Format("2006-01-02") + "  " + what + ": " + text
}

func cmdPin(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("pin needs a subcommand: list, add, edit or remove")
	}
	sub, args := args[0], args[1:]
	f := newFlags("pin " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	var out struct {
		Pin  pin   `json:"pin"`
		Pins []pin `json:"pins"`
	}
	switch sub {
	case "list", "ls":
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usagef("pin list needs a room")
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		raw, err := c.JSON(a.ctx, "GET", "/api/v1/rooms/"+client.Esc(pos[0])+"/pins", nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		if len(out.Pins) == 0 {
			a.printf("no pins\n")
		}
		for _, p := range out.Pins {
			a.printf("%s\n", p.line())
		}
		return nil
	case "add", "new":
		msg := f.String("message", "", "pin this message (its id) instead of writing a note")
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) < 1 {
			return usagef("pin add needs a room")
		}
		in := map[string]string{}
		if *msg != "" {
			if len(pos) > 1 {
				return usagef("give --message or a note's text, not both")
			}
			in["message_id"] = *msg
		} else {
			body, err := a.readBody(pos[1:])
			if err != nil {
				return err
			}
			if strings.TrimSpace(body) == "" {
				return usagef("the note is empty (or use --message id)")
			}
			in["body"] = body
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		raw, err := c.JSON(a.ctx, "POST", "/api/v1/rooms/"+client.Esc(pos[0])+"/pins", in, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		a.printf("pinned %s\n", out.Pin.ID)
		return nil
	case "edit":
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) < 2 {
			return usagef("pin edit needs a pin id and the new text")
		}
		body, err := a.readBody(pos[1:])
		if err != nil {
			return err
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		raw, err := c.JSON(a.ctx, "PATCH", "/api/v1/pins/"+client.Esc(pos[0]), map[string]string{"body": body}, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		a.printf("updated %s\n", out.Pin.ID)
		return nil
	case "remove", "rm", "unpin", "delete":
		pos, err := f.parse(args)
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return usagef("pin remove needs a pin id")
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		raw, err := c.JSON(a.ctx, "DELETE", "/api/v1/pins/"+client.Esc(pos[0]), nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		a.printf("unpinned %s\n", out.Pin.ID)
		return nil
	}
	return usagef("unknown pin subcommand %q (list, add, edit or remove)", sub)
}
