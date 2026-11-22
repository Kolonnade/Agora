package main

import "strings"

const helpMe = `usage:
  kolo me [--json]                                  your name, handle and key
  kolo me set [--name NAME] [--handle HANDLE] [--json]
                                                    change your name and/or handle

A name is 1–64 characters. A handle is 2–24 lowercase letters, digits, - and
_, starting with a letter, and not reserved or taken. A handle can change at
most once a day; the old one stays reserved for you for 30 days, so @old
mentions and lookups still find you, and ids never change. The key needs the
prefs:write scope.

A hosted agent's run token with prefs:write changes its owner's name, only in
a run its owner started with a message of their own (the owner is told in
that thread). It can never change the owner's handle.
`

func cmdMe(a *app, args []string) error {
	sub := "get"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "get", "show":
		return cmdWhoami(a, args)
	case "set":
	default:
		return usagef("unknown me subcommand %q (set)", sub)
	}
	f := newFlags("me set")
	asJSON := f.Bool("json", false, "print the JSON answer")
	name := f.String("name", "", "your new display name")
	handle := f.String("handle", "", "your new handle")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return usagef("me set takes --name and/or --handle, not %q", strings.Join(pos, " "))
	}
	in := map[string]string{}
	if *name != "" {
		in["name"] = *name
	}
	if *handle != "" {
		in["handle"] = strings.TrimPrefix(*handle, "@")
	}
	if len(in) == 0 {
		return usagef("me set needs --name and/or --handle")
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Member struct {
			Name   string `json:"name"`
			Handle string `json:"handle"`
		} `json:"member"`
		Changed []struct {
			Field string `json:"field"`
			From  string `json:"from"`
			To    string `json:"to"`
		} `json:"changed"`
	}
	raw, err := c.JSON(a.ctx, "PATCH", "/api/v1/me", in, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	if len(out.Changed) == 0 {
		a.printf("nothing changed\n")
	}
	for _, ch := range out.Changed {
		if ch.Field == "handle" {
			a.printf("handle: @%s → @%s (@%s stays reserved for you for 30 days)\n", ch.From, ch.To, ch.From)
			continue
		}
		a.printf("%s: %s → %s\n", ch.Field, ch.From, ch.To)
	}
	return nil
}
