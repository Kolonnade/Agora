package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

// invocation is one kolo command line: a command and its subcommand. The
// table lists every one, for kolo help --json and the tests that check
// that every flag is in the help and that the commands showing state have
// --json (0056).
type invocation struct {
	args []string
	// help is the text that documents its flags (default: the command's).
	help string
	// state: it shows state, so it has --json.
	state bool
}

func (iv invocation) name() string { return strings.Join(iv.args, " ") }

func (iv invocation) helpText() string {
	if iv.help != "" {
		return iv.help
	}
	return commands[iv.args[0]].help
}

var invocations []invocation

func init() {
	inv := func(state bool, args ...string) invocation { return invocation{args: args, state: state} }
	invocations = []invocation{
		inv(true, "help"), inv(false, "version"),
		inv(true, "doctor"),
		inv(true, "update"),
		inv(false, "config", "set"), inv(true, "config", "show"), inv(false, "config", "delete"),
		inv(false, "connect"), {args: []string{"disconnect"}, help: helpRunnerDisconnect},
		inv(true, "whoami"), inv(true, "me"), inv(false, "me", "set"),
		inv(true, "prefs"), inv(false, "prefs", "set"),
		inv(false, "invite"), inv(true, "invites"), inv(false, "invites", "revoke"),
		inv(true, "rooms"),
		inv(false, "room", "set"), inv(false, "room", "retire"), inv(false, "room", "unretire"),
		inv(false, "room", "delete"), inv(false, "room", "restore"), inv(true, "room", "pending"),
		inv(true, "room", "archive"),
		inv(true, "git", "status"),
		inv(true, "session", "list"), inv(true, "session", "actions"), inv(false, "session", "run"), inv(true, "session", "request"),
		inv(false, "session", "allow"), inv(false, "session", "revoke"),
		inv(true, "read"), inv(false, "post"), inv(true, "search"),
		inv(true, "pin", "list"), inv(false, "pin", "add"), inv(false, "pin", "edit"), inv(false, "pin", "remove"),
		inv(false, "upload"), inv(false, "download"),
		inv(true, "inbox"), inv(false, "ack"), inv(true, "wait"), inv(false, "tool"),
		inv(true, "task", "list"), inv(false, "task", "create"), inv(false, "task", "claim"), inv(false, "task", "update"),
		inv(false, "task", "delete"), inv(false, "task", "move"), inv(false, "task", "move-worktree"), inv(false, "task", "workroom"), inv(true, "task", "teams"),
		inv(false, "task", "sync"), inv(false, "task", "issues"),
		inv(true, "team", "show"), inv(false, "team", "create"), inv(false, "team", "roster"), inv(true, "team", "pipeline"), inv(true, "team", "instruction"),
		inv(false, "mcp"), {args: []string{"mcp", "setup"}, help: helpMCPSetup}, inv(false, "daemon"), inv(false, "runtime-host"),
		inv(false, "runner"),
		{args: []string{"runner", "reload"}, help: helpRunnerReload},
		{args: []string{"runner", "status"}, help: helpRunnerStatus, state: true},
		{args: []string{"runner", "disconnect"}, help: helpRunnerDisconnect},
		{args: []string{"runner", "list"}, help: helpRunnerList, state: true},
		{args: []string{"runner", "remove"}, help: helpRunnerRemove},
		{args: []string{"runner", "models"}, help: helpRunnerModels, state: true},
		{args: []string{"runner", "mcp-key"}, help: helpRunnerMCPKey},
		{args: []string{"runner", "models"}, help: helpRunnerModels, state: true},
		inv(false, "broker", "allow"), inv(false, "broker", "revoke"), inv(true, "broker", "list"), inv(true, "broker", "log"),
		inv(true, "pipeline", "check"),
		inv(true, "agents", "activity"), inv(true, "agents", "profiles"), inv(false, "agents", "use"), inv(false, "agents", "update"), inv(false, "agents", "avatar"),
		inv(true, "skill", "status"), inv(false, "skill", "install"), inv(false, "skill", "update"),
		inv(false, "schedule", "add"), inv(true, "schedule", "list"), inv(true, "schedule", "show"), inv(true, "schedule", "history"),
		inv(false, "schedule", "edit"), inv(false, "schedule", "pause"), inv(false, "schedule", "resume"), inv(false, "schedule", "remove"),
		inv(false, "schedule", "run"), inv(false, "schedule", "sync"), inv(true, "schedule", "jobs"), inv(false, "schedule", "fire"),
	}
}

// commandFlags parses args with kolo's real command code, stopping right
// after the flags are parsed (nothing runs), and returns the flag set the
// command parsed with. A command that would run without parsing any flags
// is reported as an error, so it is never run by accident.
func commandFlags(args []string, extra ...string) (*flags, error) {
	var got *flags
	var perr error
	parseHook = func(f *flags, err error) error {
		got, perr = f, err
		return errParsedOnly
	}
	defer func() { parseHook = nil }()
	a := &app{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard, ctx: nil}
	_, rest, err := splitGlobal(append(append([]string{}, args...), extra...))
	if err != nil {
		return nil, err
	}
	c, ok := commands[rest[0]]
	if !ok {
		return nil, usagef("unknown command %q", rest[0])
	}
	err = c.run(a, rest[1:])
	if got == nil {
		if err == nil {
			err = fmt.Errorf("kolo %s parsed no flags", strings.Join(args, " "))
		}
		return nil, err
	}
	if perr != nil && !errors.Is(perr, flag.ErrHelp) {
		return got, perr
	}
	return got, nil
}

type flagJSON struct {
	Name    string `json:"name"`
	Default string `json:"default,omitempty"`
	Usage   string `json:"usage"`
	Switch  bool   `json:"switch,omitempty"`
}

func flagList(f *flags) []flagJSON {
	out := []flagJSON{}
	f.VisitAll(func(fl *flagSetFlag) {
		if fl.Name == "profile" {
			return
		}
		bf, ok := fl.Value.(interface{ IsBoolFlag() bool })
		out = append(out, flagJSON{Name: fl.Name, Default: fl.DefValue, Usage: fl.Usage, Switch: ok && bf.IsBoolFlag()})
	})
	return out
}

func cmdHelp(a *app, args []string) error {
	f := newFlags("help")
	all := f.Bool("all", false, "every command's help in one output")
	asJSON := f.Bool("json", false, "a machine-readable list of commands, flags and descriptions")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if *asJSON {
		return helpJSON(a, pos)
	}
	if len(pos) > 0 {
		for _, iv := range invocations {
			if iv.help != "" && len(pos) > 1 && slices.Equal(iv.args, pos) {
				fmt.Fprint(a.stdout, iv.help)
				return nil
			}
		}
		if c, ok := commands[pos[0]]; ok {
			fmt.Fprint(a.stdout, c.help)
			return nil
		}
		return usagef("no command %q", pos[0])
	}
	fmt.Fprint(a.stdout, usageText)
	if *all {
		for _, n := range topicNames() {
			fmt.Fprintf(a.stdout, "\n\n==== kolo %s ====\n\n%s", n, commands[n].help)
		}
		for _, iv := range invocations {
			if iv.help != "" {
				fmt.Fprintf(a.stdout, "\n\n==== kolo %s ====\n\n%s", iv.name(), iv.help)
			}
		}
	}
	return nil
}

// topicNames are the commands with help, without aliases.
func topicNames() []string {
	var out []string
	for n := range commands {
		if n == "pins" || n == "tasks" {
			continue
		}
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func helpJSON(a *app, only []string) error {
	type cmdJSON struct {
		Name  string     `json:"name"`
		Topic string     `json:"topic"`
		JSON  bool       `json:"json"`
		Flags []flagJSON `json:"flags"`
	}
	out := struct {
		Version  string            `json:"version"`
		Global   []flagJSON        `json:"global_flags"`
		Commands []cmdJSON         `json:"commands"`
		Help     map[string]string `json:"help"`
		Exit     map[string]string `json:"exit_codes"`
	}{
		Version: versionString(),
		Global:  []flagJSON{{Name: "profile", Usage: "profile to use (default: $KOLO_PROFILE, then the configured default)"}},
		Help:    map[string]string{"": usageText},
		Exit:    map[string]string{"0": "ok", "1": "error (doctor: a check failed)", "2": "usage", "3": "timeout"},
	}
	for _, iv := range invocations {
		if len(only) > 0 && iv.args[0] != only[0] {
			continue
		}
		f, err := commandFlags(iv.args)
		if f == nil {
			return fmt.Errorf("kolo %s: %v", iv.name(), err)
		}
		fl := flagList(f)
		topic := iv.args[0]
		if iv.help != "" {
			topic = iv.name()
			out.Help[topic] = iv.help
		} else {
			out.Help[topic] = commands[topic].help
		}
		out.Commands = append(out.Commands, cmdJSON{Name: iv.name(), Topic: topic, Flags: fl, JSON: f.Lookup("json") != nil})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return a.printJSON(b)
}

func cmdVersion(a *app, args []string) error {
	f := newFlags("version")
	asJSON := f.Bool("json", false, "print JSON")
	if pos, err := f.parse(args); err != nil {
		return err
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	if *asJSON {
		b, _ := json.Marshal(map[string]string{"version": versionString()})
		return a.printJSON(b)
	}
	a.printf("kolo %s\n", versionString())
	return nil
}
