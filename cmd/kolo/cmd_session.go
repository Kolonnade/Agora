package main

import (
	"net/url"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/sessionaction"
)

const helpSession = `usage: kolo session list [--room ROOM] [--online] [--json]
       kolo session actions <session> [--json]
       kolo session run <session> <action> [name=value ...] [--room ROOM] [--wait 60s] [--json]
       kolo session request <id> [--json]

Interactive sessions are people's own Claude Code, Codex or OpenCode
sessions running kolo mcp. A session is shown in the rooms linked to the
git repository it works in, and offers named actions its owner defined in
.agora/actions.json. <session> is its @handle/label or its id.

list shows the sessions you can see: yours, and those in rooms you are
in. actions shows what a session offers: each action's parameters, who
may call it, and whether its owner approves each call (confirm).

run calls an action. Agora checks that you may call it and validates the
arguments; the session checks again before anything runs. The request is
posted in the room as a thread, and its result is replied there. --room
is needed when the session shows in more than one of your rooms. --wait
waits for the result (a confirm action first waits for its owner, who
approves it in the web). In a room, the same call is a message:

  @offwhite/mini run-tests pkg=./internal/api

request shows one request's status, reason and output.
`

type sessionView struct {
	ID             string    `json:"id"`
	Mention        string    `json:"mention"`
	Harness        string    `json:"harness"`
	HarnessVersion string    `json:"harness_version"`
	Remote         string    `json:"remote"`
	Online         bool      `json:"online"`
	Busy           bool      `json:"busy"`
	LastSeen       time.Time `json:"last_seen"`
	Actions        []sessionaction.Public
}

type requestView struct {
	ID       string            `json:"id"`
	Session  string            `json:"session"`
	Room     string            `json:"room"`
	Action   string            `json:"action"`
	Args     map[string]string `json:"args"`
	Status   string            `json:"status"`
	Reason   string            `json:"reason"`
	Output   string            `json:"output"`
	ExitCode *int              `json:"exit_code"`
	ThreadID string            `json:"thread_id"`
}

func (r requestView) done() bool {
	switch r.Status {
	case "ok", "failed", "refused", "timed_out":
		return true
	}
	return false
}

func sessionPath(ref string) string {
	return "/api/v1/sessions/" + url.PathEscape(strings.TrimSpace(ref))
}

func cmdSession(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("session needs list, actions, run or request")
	}
	sub, args := args[0], args[1:]
	f := newFlags("session " + sub)
	asJSON := f.Bool("json", false, "print the JSON answer")
	var room *string
	var online *bool
	var wait *time.Duration
	switch sub {
	case "list":
		room = f.String("room", "", "only the sessions shown in this room")
		online = f.Bool("online", false, "only sessions online now")
	case "run":
		room = f.String("room", "", "the room the request belongs to")
		wait = f.Duration("wait", 0, "wait this long for the result")
	case "actions", "request":
	default:
		return usagef("session needs list, actions, run or request, not %q", sub)
	}
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		if len(pos) != 0 {
			return usagef("session list takes no arguments")
		}
		q := url.Values{}
		if *room != "" {
			q.Set("room", strings.TrimPrefix(*room, "#"))
		}
		if *online {
			q.Set("online", "1")
		}
		path := "/api/v1/sessions"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		var out struct {
			Sessions []sessionView `json:"sessions"`
		}
		raw, err := c.JSON(a.ctx, "GET", path, nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		if len(out.Sessions) == 0 {
			a.printf("No sessions.\n")
		}
		for _, s := range out.Sessions {
			state := "offline"
			if s.Online {
				state = "idle"
				if s.Busy {
					state = "busy"
				}
			}
			remote := s.Remote
			if remote == "" {
				remote = "(no repository)"
			}
			a.printf("%-24s %-8s %-12s %s  %d action(s), seen %s ago\n", s.Mention, state, s.Harness, remote, len(s.Actions),
				time.Since(s.LastSeen).Round(time.Second))
		}
		return nil
	case "actions":
		if len(pos) != 1 {
			return usagef("session actions needs a session")
		}
		var out struct {
			Session sessionView `json:"session"`
		}
		raw, err := c.JSON(a.ctx, "GET", sessionPath(pos[0]), nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		if len(out.Session.Actions) == 0 {
			a.printf("%s offers no actions.\n", out.Session.Mention)
		}
		for _, x := range out.Session.Actions {
			confirm := ""
			if x.Confirm {
				confirm = ", needs its owner's approval"
			}
			a.printf("%s  (%s%s; %s)\n  %s\n", x.Name, x.Kind, confirm, x.Callers.Describe(), x.Description)
			for _, p := range x.Params {
				req := ""
				if p.Required {
					req = " required"
				}
				extra := ""
				switch {
				case len(p.Enum) > 0:
					extra = " one of " + strings.Join(p.Enum, ", ")
				case p.Pattern != "":
					extra = " matching " + p.Pattern
				}
				if p.Default != "" {
					extra += " (default " + p.Default + ")"
				}
				a.printf("    %s: %s%s%s\n", p.Name, p.Type, req, extra)
			}
		}
		return nil
	case "request":
		if len(pos) != 1 {
			return usagef("session request needs a request id")
		}
		var out struct {
			Request requestView `json:"request"`
		}
		raw, err := c.JSON(a.ctx, "GET", "/api/v1/session-requests/"+client.Esc(pos[0]), nil, &out)
		if err != nil {
			return err
		}
		if *asJSON {
			return a.printJSON(raw)
		}
		printRequest(a, out.Request)
		return nil
	}
	// run
	if len(pos) < 2 {
		return usagef("session run needs a session and an action")
	}
	callArgs := map[string]string{}
	for _, kv := range pos[2:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return usagef("arguments are name=value, not %q", kv)
		}
		callArgs[k] = v
	}
	body := map[string]any{"args": callArgs}
	if *room != "" {
		body["room"] = strings.TrimPrefix(*room, "#")
	}
	var out struct {
		Request requestView `json:"request"`
	}
	raw, err := c.JSON(a.ctx, "POST", sessionPath(pos[0])+"/actions/"+client.Esc(pos[1]), body, &out)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(*wait)
	for !out.Request.done() && time.Now().Before(deadline) {
		if !sleepCtx(a.ctx, time.Second) {
			break
		}
		if raw, err = c.JSON(a.ctx, "GET", "/api/v1/session-requests/"+client.Esc(out.Request.ID), nil, &out); err != nil {
			return err
		}
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	printRequest(a, out.Request)
	return nil
}

func printRequest(a *app, r requestView) {
	a.printf("request %s: %s on %s in #%s: %s", r.ID, r.Action, r.Session, r.Room, strings.ReplaceAll(r.Status, "_", " "))
	if r.ExitCode != nil {
		a.printf(" (exit %d)", *r.ExitCode)
	}
	if r.Reason != "" {
		a.printf(": %s", r.Reason)
	}
	a.printf("\n")
	if r.Status == "awaiting_approval" {
		a.printf("Its session's owner approves it in the web, on the session's chip in #%s.\n", r.Room)
	}
	if strings.TrimSpace(r.Output) != "" {
		a.printf("%s\n", strings.TrimRight(r.Output, "\n"))
	}
}
