package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/channel"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/sessionaction"
)

const helpSession = `usage: kolo session list [--room ROOM] [--online] [--json]
       kolo session actions <session> [--json]
       kolo session run <session> <action> [name=value ...] [--room ROOM] [--wait 60s] [--json]
       kolo session request <id> [--json]
       kolo session allow [DIR]
       kolo session revoke [DIR]

Interactive sessions are people's own Claude Code, Codex or OpenCode
sessions running kolo mcp. A session is shown in the rooms linked to the
git repository it works in, and offers named actions its owner defined or
approved. <session> is its @handle/label or its id.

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

allow approves the actions file of the checkout at DIR (default: the one
you are in): kolo mcp sessions working there then offer the actions in its
.agora/actions.json. Read what allow shows first: a command action runs as
you, outside any sandbox. The approval is for the file exactly as it is,
in that folder. After any change its actions are off until you run allow
again; each worktree needs its own approval. Approvals are kept in
~/.config/kolo/action-approvals.json. Actions in your profile's own file
(~/.config/kolo/actions/<profile>.json) need none, and win over the
project's of the same name. revoke forgets an approval. An agent operating
kolo for you should show you the file and ask before it runs allow.
`

// sessionApproval is kolo session allow and revoke (0230).
func sessionApproval(a *app, sub string, args []string) error {
	pos, err := newFlags("session " + sub).parse(args)
	if err != nil {
		return err
	}
	dir := "."
	if len(pos) > 1 {
		return usagef("unexpected argument %q", pos[1])
	} else if len(pos) == 1 {
		dir = pos[0]
	}
	st, err := a.openStore()
	if err != nil {
		return err
	}
	path := channel.ActionApprovalsPath(st.Dir)
	ap, err := channel.LoadActionApprovals(path)
	if err != nil {
		return err
	}
	root, err := channel.ActionsRoot(dir)
	if sub == "revoke" {
		if err != nil { // the folder is gone; its approval may not be
			if root, err = filepath.Abs(dir); err != nil {
				return err
			}
		}
		if _, ok := ap.Checkouts[root]; !ok {
			return usagef("%s is not approved", root)
		}
		delete(ap.Checkouts, root)
		if err := channel.SaveActionApprovals(path, ap); err != nil {
			return err
		}
		a.printf("revoked %s: sessions there no longer offer the actions in its %s\n", root, channel.ActionsFile)
		return nil
	}
	if err != nil {
		return err
	}
	pa, err := channel.ReadProjectActions(root)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no %s in %s", channel.ActionsFile, root)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(root, channel.ActionsFile), err)
	}
	a.printf("%s\n  %s  sha256 %s%s\n", root, channel.ActionsFile, pa.SHA256[:16], gitNote(a.ctx, root, channel.ActionsFile))
	for _, x := range pa.Actions {
		confirm := ""
		if x.Confirm {
			confirm = ", you approve each call"
		}
		a.printf("  %s  (%s%s; %s)\n", x.Name, x.Kind(), confirm, x.Callers.Describe())
		if x.Kind() == sessionaction.KindPrompt {
			a.printf("    prompt: %q\n", x.Prompt)
			continue
		}
		a.printf("    runs: %q\n", x.Command)
		for _, el := range x.Command {
			if inCheckout(root, el) {
				a.printf("    warning: %q is a file in this checkout. The approval doesn't cover what is in it: whoever can change it decides what this action does\n", el)
			}
		}
	}
	ap.Checkouts[root] = channel.ActionApproval{SHA256: pa.SHA256, ApprovedAt: time.Now().UTC().Truncate(time.Second)}
	if err := channel.SaveActionApprovals(path, ap); err != nil {
		return err
	}
	a.printf("approved: kolo mcp sessions in this checkout offer these actions until the file changes\n")
	return nil
}

// inCheckout reports whether a command's element names a file in the
// checkout, where the command runs.
func inCheckout(root, el string) bool {
	p := el
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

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
		return usagef("session needs list, actions, run, request, allow or revoke")
	}
	sub, args := args[0], args[1:]
	if sub == "allow" || sub == "revoke" {
		return sessionApproval(a, sub, args)
	}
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
		return usagef("session needs list, actions, run, request, allow or revoke, not %q", sub)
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
