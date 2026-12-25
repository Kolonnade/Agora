package main

import (
	"strings"
)

const helpPrefs = `usage:
  kolo prefs [get] [--json]             your preferences, every setting and its values
  kolo prefs set key=value ... [--json] change preferences, e.g. send_key=enter

Preferences are display and input settings, such as the key that sends a
message (send_key mod|enter|shift|alt, send_key_touch button|enter), the
color theme (theme phosphor|amber|cobalt|orchid|graphite, appearance
system|light|dark), the Agents page's view (agents_view list|grid) and voice
messages: the language you speak (voice_language auto|ko|en|...), what a pause
does (voice_end send|check|tap), how long a pause may be (voice_wait
250|1000|2000|3000) and whether answers are read aloud (voice_replies off|on);
"kolo prefs" lists them all, from the server. A key needs the prefs:write scope.
A hosted agent's run token with prefs:write reads and changes its owner's
preferences, and changes them only in a run its owner started with a
message of their own; each change is posted in that thread for the owner.
`

type prefSetting struct {
	Key         string `json:"key"`
	Description string `json:"description"`
	Default     string `json:"default"`
	Values      []struct {
		Value       string `json:"value"`
		Description string `json:"description"`
	} `json:"values"`
}

type prefsAnswer struct {
	Member struct {
		Handle string `json:"handle"`
	} `json:"member"`
	Prefs    map[string]string `json:"prefs"`
	Settings []prefSetting     `json:"settings"`
	Changed  []struct {
		Key  string `json:"key"`
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"changed"`
}

func cmdPrefs(a *app, args []string) error {
	sub := "get"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	f := newFlags("prefs " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	var out prefsAnswer
	switch sub {
	case "get", "show", "list", "ls":
		if len(pos) != 0 {
			return usagef("prefs get takes no arguments (to change one: kolo prefs set key=value)")
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		raw, err := c.JSON(a.ctx, "GET", "/api/v1/me/prefs", nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		a.printf("preferences of @%s\n", out.Member.Handle)
		for _, s := range out.Settings {
			a.printf("%s = %s\n  %s\n", s.Key, out.Prefs[s.Key], s.Description)
			for _, v := range s.Values {
				mark := " "
				if v.Value == out.Prefs[s.Key] {
					mark = "*"
				}
				a.printf("  %s %-7s %s\n", mark, v.Value, v.Description)
			}
		}
		return nil
	case "set":
		if len(pos) == 0 {
			return usagef("prefs set needs key=value, e.g. send_key=enter")
		}
		in := map[string]string{}
		for _, kv := range pos {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" || v == "" {
				return usagef("prefs set takes key=value, e.g. send_key=enter (got %q)", kv)
			}
			in[k] = v
		}
		c, _, err := a.client(f)
		if err != nil {
			return err
		}
		raw, err := c.JSON(a.ctx, "PATCH", "/api/v1/me/prefs", in, &out)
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
			a.printf("%s: %s → %s\n", ch.Key, ch.From, ch.To)
		}
		return nil
	}
	return usagef("unknown prefs subcommand %q (get or set)", sub)
}
