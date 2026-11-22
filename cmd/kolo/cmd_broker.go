package main

import (
	"bufio"
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
)

const helpBroker = `usage: kolo broker allow [DIR]
       kolo broker revoke [DIR]
       kolo broker list
       kolo broker log [--dir RUNNER_DIR] [-n 20]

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
whether each still matches. log prints the last broker calls from the
runner's audit log (~/.local/share/agora-runner/.broker/audit.jsonl).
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
	case "list":
		return brokerList(a)
	case "log":
		f := newFlags("broker log")
		n := f.Int("n", 20, "how many calls")
		d := f.String("dir", "", "the runner directory (default ~/.local/share/agora-runner)")
		if _, err := f.parse(args[1:]); err != nil {
			return err
		}
		return brokerLog(a, orDefaultDir(*d), *n)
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
	out, err := exec.CommandContext(ctx, "git", "-C", root, "log", "-1", "--format=%h %an, %ar", "--", rel).Output()
	note := ""
	if err == nil && len(strings.TrimSpace(string(out))) > 0 {
		note = "  (last commit " + strings.TrimSpace(string(out)) + ")"
	}
	st, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain", "--", rel).Output()
	if err == nil && len(strings.TrimSpace(string(st))) > 0 {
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

func brokerList(a *app) error {
	path, err := brokerApprovalsPath(a)
	if err != nil {
		return err
	}
	ap, err := runner.LoadApprovals(path)
	if err != nil {
		return err
	}
	if len(ap.Repos) == 0 {
		a.printf("no approved repositories (%s)\n", path)
		return nil
	}
	for _, root := range slices.Sorted(maps.Keys(ap.Repos)) {
		state := "ok"
		if snap, err := runner.ReadRepo(root); err != nil {
			state = err.Error()
		} else if err := ap.Repos[root].Check(snap); err != nil {
			state = "changed: run kolo broker allow there again"
		}
		a.printf("%s  approved %s  %s\n", root, ap.Repos[root].ApprovedAt.Local().Format("2006-01-02 15:04"), state)
	}
	return nil
}

func brokerLog(a *app, dir string, n int) error {
	f, err := os.Open(runner.AuditPath(dir))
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
	for _, l := range lines {
		a.printf("%s\n", l)
	}
	return sc.Err()
}
