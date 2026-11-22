package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// cmdTeamInstruction is `kolo team instruction`: show, set or clear a
// team's standing instruction (0048).
func cmdTeamInstruction(a *app, f *flags, asJSON *bool, args []string) error {
	set := f.String("set", "", "set the instruction to this text (up to 1000 characters), replacing the one in force")
	expires := f.String("expires", "", "with --set: clear it automatically at this time")
	pauseAt := f.String("pause-at", "", "with --set: from this time wake no agent for new work of the team and refuse new claims (now pauses at once)")
	clear := f.Bool("clear", false, "clear the instruction and lift its pause")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("team instruction needs the team")
	}
	if *clear && (*set != "" || *expires != "" || *pauseAt != "") {
		return usagef("team instruction: --clear goes alone")
	}
	if *set == "" && (*expires != "" || *pauseAt != "") {
		return usagef("team instruction: --expires and --pause-at go with --set")
	}
	now := time.Now()
	var body map[string]any
	if *set != "" {
		body = map[string]any{"text": *set}
		for name, v := range map[string]string{"expires_at": *expires, "pause_new_work_at": *pauseAt} {
			if v == "" {
				continue
			}
			t, err := parseWhen(v, now)
			if err != nil {
				return usagef("--%s: %v", map[string]string{"expires_at": "expires", "pause_new_work_at": "pause-at"}[name], err)
			}
			body[name] = t.UTC().Format(time.RFC3339)
		}
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	path := "/api/v1/teams/" + client.Esc(pos[0]) + "/instruction"
	switch {
	case *clear:
		if _, err := c.JSON(a.ctx, "DELETE", path, nil, nil); err != nil {
			return err
		}
		a.printf("team %s: instruction cleared\n", pos[0])
		return nil
	case body != nil:
		raw, err := c.JSON(a.ctx, "PUT", path, body, nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		var out struct {
			Instruction *instructionOut `json:"instruction"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
		a.printf("team %s: instruction set\n", pos[0])
		printInstruction(a, out.Instruction)
		return nil
	}
	raw, err := c.JSON(a.ctx, "GET", path, nil, nil)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	var out struct {
		Instruction *instructionOut `json:"instruction"`
		TimeZone    string          `json:"time_zone"`
		Now         string          `json:"now"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if out.Instruction == nil {
		a.printf("team %s has no instruction\n", pos[0])
		return nil
	}
	printInstruction(a, out.Instruction)
	if out.Now != "" {
		a.printf("  team time: %s (%s)\n", out.Now, out.TimeZone)
	}
	return nil
}

type instructionOut struct {
	Text           string     `json:"text"`
	SetBy          *string    `json:"set_by"`
	SetAt          time.Time  `json:"set_at"`
	ExpiresAt      *time.Time `json:"expires_at"`
	PauseNewWorkAt *time.Time `json:"pause_new_work_at"`
	Paused         bool       `json:"paused"`
}

func printInstruction(a *app, in *instructionOut) {
	if in == nil {
		return
	}
	by := "someone"
	if in.SetBy != nil {
		by = "@" + *in.SetBy
	}
	a.printf("  %s\n", strings.ReplaceAll(in.Text, "\n", "\n  "))
	a.printf("  set by %s at %s\n", by, in.SetAt.Local().Format("Mon 2 Jan 15:04 MST"))
	if in.PauseNewWorkAt != nil {
		if in.Paused {
			a.printf("  new work paused since %s\n", in.PauseNewWorkAt.Local().Format("Mon 2 Jan 15:04 MST"))
		} else {
			a.printf("  new work pauses at %s\n", in.PauseNewWorkAt.Local().Format("Mon 2 Jan 15:04 MST"))
		}
	}
	if in.ExpiresAt != nil {
		a.printf("  expires %s\n", in.ExpiresAt.Local().Format("Mon 2 Jan 15:04 MST"))
	}
}

// parseWhen reads a time for --expires and --pause-at: now, a duration
// from now (2h, 90m), a time today in the local time zone (19:00, or
// tomorrow when it has passed), a local date and time (2026-11-21 19:00),
// or RFC 3339.
func parseWhen(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "now" {
		return now, nil
	}
	if d, err := time.ParseDuration(strings.TrimPrefix(s, "+")); err == nil && d >= 0 {
		return now.Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, f := range []string{"2006-01-02 15:04", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(f, s, now.Location()); err == nil {
			return t, nil
		}
	}
	if t, err := time.ParseInLocation("15:04", s, now.Location()); err == nil {
		y, m, d := now.Date()
		at := time.Date(y, m, d, t.Hour(), t.Minute(), 0, 0, now.Location())
		if at.Before(now) {
			at = at.AddDate(0, 0, 1)
		}
		return at, nil
	}
	return time.Time{}, fmt.Errorf("%q is not a time: use now, a duration (2h), 19:00, \"2026-11-21 19:00\" or RFC 3339", s)
}
