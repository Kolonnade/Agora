package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

const helpBroker = `usage: kolo broker allow [DIR]
       kolo broker revoke [DIR]
       kolo broker list [--json]
       kolo broker log [--dir RUNNER_DIR] [-n 20] [--json]

The broker (kolo runner --broker) runs a few commands you allow outside
the sandbox for your own agents, without giving them the credentials: the
--broker-command commands saved with kolo config set
--runner-broker-command, and the scripts a repository lists in
.agora/config.json once you approve them here. See docs/broker.md.

allow approves the scripts of the repository at DIR (default: the current
directory, or the nearest one above it with .agora/config.json). It
records the SHA-256 of .agora/config.json and of every script it lists in
~/.config/kolo/broker-approvals.json, which agents can't read or write.
If any of those files changes later, its scripts stop working until you
run allow again. Read the scripts first: they run as you, outside the
sandbox, so a script that sources, builds or reads files an agent can
edit hands that agent a way out. allow warns about the obvious cases.

revoke forgets a repository's approval. list shows the approvals and
whether each still matches (--json: each repository's state ok, changed or
unreadable, its scripts and whether it has the pipeline's verify script).
log prints the last broker calls from the runner's audit log
(~/.local/share/agora-runner/.broker/audit.jsonl; --json: as an array).

allow and revoke change what agents may run outside the sandbox: an agent
operating kolo for you should show you the scripts and ask first. To try
the pipeline's verify script as a build would, see kolo pipeline check.
`

func cmdBroker(a *app, args []string) error {
	if len(args) == 0 {
		return usagef("kolo broker allow|revoke|list|log (see kolo help broker)")
	}
	switch args[0] {
	case "allow", "revoke":
		f := newFlags("broker " + args[0])
		pos, err := f.parse(args[1:])
		if err != nil {
			return err
		}
		dir := "."
		if len(pos) > 1 {
			return usagef("unexpected argument %q", pos[1])
		} else if len(pos) == 1 {
			dir = pos[0]
		}
		if args[0] == "allow" {
			return brokerAllow(a, dir)
		}
		return brokerRevoke(a, dir)
	case "list", "ls":
		f := newFlags("broker list")
		asJSON := f.Bool("json", false, "print JSON")
		if pos, err := f.parse(args[1:]); err != nil {
			return err
		} else if len(pos) > 0 {
			return usagef("unexpected argument %q", pos[0])
		}
		return brokerList(a, *asJSON)
	case "log":
		f := newFlags("broker log")
		n := f.Int("n", 20, "how many calls")
		d := f.String("dir", "", "the runner directory (default ~/.local/share/agora-runner)")
		asJSON := f.Bool("json", false, "print the calls as a JSON array")
		if pos, err := f.parse(args[1:]); err != nil {
			return err
		} else if len(pos) > 0 {
			return usagef("unexpected argument %q", pos[0])
		}
		return brokerLog(a, orDefaultDir(*d), *n, *asJSON)
	}
	return usagef("unknown broker command %q", args[0])
}

// brokerApprovalsPath is the approvals file in kolo's configuration
// directory.
func brokerApprovalsPath(a *app) (string, error) {
	st, err := a.openStore()
	if err != nil {
		return "", err
	}
	return filepath.Join(st.Dir, "broker-approvals.json"), nil
}

func orDefaultDir(d string) string {
	if strings.HasPrefix(d, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			d = filepath.Join(h, d[2:])
		}
	}
	if d == "" {
		d, _ = runner.DefaultDir()
	}
	return d
}

func orNone(xs []string) string {
	if len(xs) == 0 {
		return "none"
	}
	return strings.Join(xs, ", ")
}

func brokerAllow(a *app, dir string) error {
	root, err := runner.RepoRoot(dir)
	if err != nil {
		return err
	}
	snap, err := runner.ReadRepo(root)
	if err != nil {
		return err
	}
	path, err := brokerApprovalsPath(a)
	if err != nil {
		return err
	}
	ap, err := runner.LoadApprovals(path)
	if err != nil {
		return err
	}
	a.printf("%s\n  %s  sha256 %s%s\n", root, runner.RepoConfigPath, snap.ConfigHash[:16], gitNote(a.ctx, root, runner.RepoConfigPath))
	for _, name := range slices.Sorted(maps.Keys(snap.Config.Scripts)) {
		sc := snap.Config.Scripts[name]
		p := filepath.Clean(sc.Run)
		a.printf("  %-20s %s  sha256 %s%s\n", name, p, snap.Scripts[p][:16], gitNote(a.ctx, root, p))
	}
	for _, w := range snap.Warnings() {
		a.printf("warning: %s\n", w)
	}
	ap.Approve(snap)
	if err := runner.SaveApprovals(path, ap); err != nil {
		return err
	}
	a.printf("approved: agents of kolo runner --broker can run these scripts until one of them changes\n")
	return nil
}

// gitNote names the last commit that touched a file, and says when it has
// changes that are not committed, to help the owner see who wrote it.
func gitNote(ctx context.Context, root, rel string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", root, "-c", "log.showSignature=false", "--no-pager", "log", "-1", "--format=%h %an, %ar", "--", rel).Output()
	note := ""
	if err == nil && len(strings.TrimSpace(string(out))) > 0 {
		note = "  (last commit " + strings.TrimSpace(string(out)) + ")"
	}
	if dirty, err := gitstatus.Dirty(ctx, root, rel); err == nil && dirty {
		note += "  NOT COMMITTED"
	}
	return note
}

func brokerRevoke(a *app, dir string) error {
	path, err := brokerApprovalsPath(a)
	if err != nil {
		return err
	}
	ap, err := runner.LoadApprovals(path)
	if err != nil {
		return err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if _, ok := ap.Repos[root]; !ok {
		if r, err := runner.RepoRoot(dir); err == nil {
			root = r
		}
	}
	if _, ok := ap.Repos[root]; !ok {
		return usagef("%s is not approved", root)
	}
	delete(ap.Repos, root)
	if err := runner.SaveApprovals(path, ap); err != nil {
		return err
	}
	a.printf("revoked %s\n", root)
	return nil
}

// approvalState is one approved repository as broker list shows it.
type approvalState struct {
	Repo       string    `json:"repo"`
	ApprovedAt time.Time `json:"approved_at"`
	// State is ok, changed or unreadable; Detail says what changed or why.
	State   string   `json:"state"`
	Detail  string   `json:"detail,omitempty"`
	Scripts []string `json:"scripts"`
	// Verify: the repository names a "verify" script (the pipeline's).
	Verify bool `json:"verify"`
}

// approvalStates reads the approvals file and checks each repository
// against its files now. It changes nothing.
func approvalStates(path string) ([]approvalState, error) {
	ap, err := runner.LoadApprovals(path)
	if err != nil {
		return nil, err
	}
	out := []approvalState{}
	for _, root := range slices.Sorted(maps.Keys(ap.Repos)) {
		s := approvalState{Repo: root, ApprovedAt: ap.Repos[root].ApprovedAt, State: "ok", Scripts: []string{}}
		if snap, err := runner.ReadRepo(root); err != nil {
			s.State, s.Detail = "unreadable", err.Error()
		} else {
			s.Scripts = slices.Sorted(maps.Keys(snap.Config.Scripts))
			_, s.Verify = snap.Config.Scripts["verify"]
			if err := ap.Repos[root].Check(snap); err != nil {
				s.State, s.Detail = "changed", err.Error()
			}
		}
		out = append(out, s)
	}
	return out, nil
}

func brokerList(a *app, asJSON bool) error {
	path, err := brokerApprovalsPath(a)
	if err != nil {
		return err
	}
	states, err := approvalStates(path)
	if err != nil {
		return err
	}
	if asJSON {
		b, _ := json.Marshal(map[string]any{"approvals_file": path, "repos": states})
		return a.printJSON(b)
	}
	if len(states) == 0 {
		a.printf("no approved repositories (%s)\n", path)
		return nil
	}
	for _, s := range states {
		state := s.State
		switch s.State {
		case "changed":
			state = "changed: run kolo broker allow there again"
		case "unreadable":
			state = s.Detail
		}
		a.printf("%s  approved %s  %s\n", s.Repo, s.ApprovedAt.Local().Format("2006-01-02 15:04"), state)
	}
	return nil
}

func brokerLog(a *app, dir string, n int, asJSON bool) error {
	f, err := os.Open(runner.AuditPath(dir))
	if errors.Is(err, os.ErrNotExist) && asJSON {
		return a.printJSON(json.RawMessage(`{"calls":[]}`))
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if asJSON {
		calls := []json.RawMessage{}
		for _, l := range lines {
			if json.Valid([]byte(l)) {
				calls = append(calls, json.RawMessage(l))
			}
		}
		b, _ := json.Marshal(map[string]any{"calls": calls})
		return a.printJSON(b)
	}
	for _, l := range lines {
		a.printf("%s\n", l)
	}
	return nil
}
