package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

const helpInvite = `usage: kolo invite <name ...> [--room ROOM] [--days N] [--file FILE] [--json]
       kolo invites [--json]
       kolo invites revoke <id> [--json]

invite makes an invite link for each name, up to 100 at a time. Each lets
one person create an account. --room also adds them to a room you own;
--days is how long the links work (default 7); --file reads more names from
a file, one on each line. Agora sends nothing: send each person their own.

invites lists your invites, newest first, and whether each was used. revoke
stops one that is still open; the start of its id is enough. Links are
shown only when they are made.

They need a key of your own with the people:invite scope: in Agora, open
Settings, API keys, and choose Invites. Save it as the profile "invites",
which these commands use unless --profile or KOLO_PROFILE names another:

  kolo config set --profile invites --url https://agora.example --key -
`

const (
	inviteProfile = "invites"
	maxInvites    = 100 // names in one command
)

type inviteRow struct {
	ID        string     `json:"id"`
	Note      string     `json:"note"`
	Room      string     `json:"room"`
	MaxUses   int        `json:"max_uses"`
	Uses      int        `json:"uses"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

func (i inviteRow) state(now time.Time) string {
	switch {
	case i.RevokedAt != nil:
		return "revoked"
	case i.Uses >= i.MaxUses:
		return "used"
	case !i.ExpiresAt.After(now):
		return "expired"
	case i.MaxUses > 1:
		return fmt.Sprintf("open, %d of %d used", i.Uses, i.MaxUses)
	}
	return "open"
}

// inviteClient is the client for these commands: the profile asked for, else
// the one named invites when there is one.
func inviteClient(a *app, f *flags) (*client.Client, error) {
	if *f.profile == "" && a.profile == "" && os.Getenv("KOLO_PROFILE") == "" && os.Getenv("AGORA_KEY") == "" {
		st, err := a.openStore()
		if err != nil {
			return nil, err
		}
		cf, err := st.Load()
		if err != nil {
			return nil, err
		}
		if cf.Profiles[inviteProfile] != nil {
			*f.profile = inviteProfile
		}
	}
	c, _, err := a.client(f)
	return c, err
}

// inviteErr says how to get the scope: this is most people's first use of it.
func inviteErr(err error) error {
	var e *client.Error
	if errors.As(err, &e) && e.Code == "missing_scope" {
		return errors.New("this key can't invite people. In Agora, open Settings, API keys, make a key with the Invites choice, then save it: kolo config set --profile invites --url <your Agora> --key -")
	}
	return err
}

// inviteNames trims the names, drops blank ones and refuses doubles, which are
// more likely a mistake in the list than two people.
func inviteNames(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, n := range in {
		if n = strings.TrimSpace(n); n == "" {
			continue
		}
		if len(n) > 200 || n != printable(n) {
			return nil, usagef("%.40q is not a name: use at most 200 characters, on one line", n)
		}
		k := strings.ToLower(n)
		if seen[k] {
			return nil, usagef("%q is listed twice; nothing was made", n)
		}
		seen[k] = true
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, usagef("invite needs at least one name")
	}
	if len(out) > maxInvites {
		return nil, usagef("%d names: make at most %d invites at once", len(out), maxInvites)
	}
	return out, nil
}

// printable replaces control characters, which could break a table or drive
// the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || (r >= 0x7f && r < 0xa0) {
			return ' '
		}
		return r
	}, s)
}

func cmdInvite(a *app, args []string) error {
	f := newFlags("invite")
	room := f.String("room", "", "a room you own that they also join")
	days := f.Int("days", 7, "how many days the links work")
	file := f.String("file", "", "read more names from this file, one on each line")
	asJSON := f.Bool("json", false, "print JSON")
	names, err := f.parse(args)
	if err != nil {
		return err
	}
	if *file != "" {
		b, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		names = append(names, strings.Split(string(b), "\n")...)
	}
	if names, err = inviteNames(names); err != nil {
		return err
	}
	if *days < 1 {
		return usagef("--days must be at least 1")
	}
	c, err := inviteClient(a, f)
	if err != nil {
		return err
	}
	type made struct {
		ID        string    `json:"id"`
		Name      string    `json:"name"`
		URL       string    `json:"url"`
		Room      string    `json:"room,omitempty"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	list := []made{}
	var failed error
	for _, n := range names {
		var res struct {
			Invite inviteRow `json:"invite"`
			URL    string    `json:"url"`
		}
		body := map[string]any{"note": n, "days": *days, "max_uses": 1}
		if *room != "" {
			body["room"] = strings.TrimPrefix(*room, "#")
		}
		if _, failed = c.JSON(a.ctx, "POST", "/api/v1/signup-invites", body, &res); failed != nil {
			break
		}
		list = append(list, made{res.Invite.ID, n, res.URL, res.Invite.Room, res.Invite.ExpiresAt})
	}
	if failed != nil && len(list) == 0 {
		return inviteErr(failed)
	}
	if *asJSON {
		b, err := json.Marshal(map[string]any{"invites": list})
		if err != nil {
			return err
		}
		if err := a.printJSON(b); err != nil {
			return err
		}
	} else {
		a.printf("Each link lets one person create an account, until %s. Send each person their own.\n\n", list[0].ExpiresAt.Local().Format("2 January 2006, 15:04"))
		tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
		for _, m := range list {
			fmt.Fprintf(tw, "%s\t%s\n", m.Name, m.URL)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if failed != nil {
		return fmt.Errorf("made %d of %d invites, then: %w", len(list), len(names), inviteErr(failed))
	}
	return nil
}

func cmdInvites(a *app, args []string) error {
	f := newFlags("invites")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	revoke := len(pos) == 2 && pos[0] == "revoke"
	if len(pos) != 0 && !revoke {
		return usagef("invites takes nothing, or revoke <id>")
	}
	if revoke && len(pos[1]) < 4 {
		return usagef("give at least the first 4 characters of the invite's id")
	}
	c, err := inviteClient(a, f)
	if err != nil {
		return err
	}
	var res struct {
		Invites []inviteRow `json:"invites"`
	}
	raw, err := c.JSON(a.ctx, "GET", "/api/v1/signup-invites", nil, &res)
	if err != nil {
		return inviteErr(err)
	}
	now := time.Now()
	if revoke {
		var found []inviteRow
		for _, i := range res.Invites {
			if strings.HasPrefix(i.ID, strings.ToLower(pos[1])) {
				found = append(found, i)
			}
		}
		if len(found) != 1 {
			return fmt.Errorf("%d of your invites have an id that starts with %q; to see them: kolo invites", len(found), pos[1])
		}
		if s := found[0].state(now); !strings.HasPrefix(s, "open") {
			return fmt.Errorf("that invite is already %s", s)
		}
		if _, err := c.JSON(a.ctx, "DELETE", "/api/v1/signup-invites/"+client.Esc(found[0].ID), nil, nil); err != nil {
			return inviteErr(err)
		}
		if *asJSON {
			b, _ := json.Marshal(map[string]string{"revoked": found[0].ID})
			return a.printJSON(b)
		}
		a.printf("Revoked the invite for %s. Its link no longer works.\n", printable(found[0].Note))
		return nil
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	if len(res.Invites) == 0 {
		a.printf("You have made no invites.\n")
		return nil
	}
	tw := tabwriter.NewWriter(a.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tFOR\tROOM\tSTATE\tUNTIL")
	for _, i := range res.Invites {
		id := i.ID
		if len(id) > 8 {
			id = id[:8]
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", id, printable(i.Note), i.Room, i.state(now), i.ExpiresAt.Local().Format("2006-01-02 15:04"))
	}
	return tw.Flush()
}
