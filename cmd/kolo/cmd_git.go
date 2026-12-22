package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/confine"
)

// A room's git repository and its members' git status (0034).

// parseRepoPath reads REMOTE=DIR: the remote normalized, the directory
// absolute and a checkout of that remote.
func parseRepoPath(kv, home, flag string) (string, string, error) {
	r, d, ok := strings.Cut(kv, "=")
	if !ok || strings.TrimSpace(r) == "" || strings.TrimSpace(d) == "" {
		return "", "", usagef("%s wants REMOTE=DIR (got %q)", flag, kv)
	}
	remote, err := gitstatus.NormalizeRemote(r)
	if err != nil {
		return "", "", usagef("%s: %v", flag, err)
	}
	dir, err := filepath.Abs(confine.ExpandHome(strings.TrimSpace(d), home))
	if err != nil {
		return "", "", err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", "", usagef("%s: %s is not a directory", flag, dir)
	}
	if !gitstatus.HasRemote(dir, remote) {
		return "", "", usagef("%s: %s is not a checkout of %s (no remote of it points there)", flag, dir, remote)
	}
	return remote, dir, nil
}

// setGit applies config set's --repo-path, --repo-path-for and
// --no-repo-path to g (nil: new).
func setGit(g *config.Git, paths, pathsFor, forget []string, home string) (*config.Git, error) {
	out := &config.Git{}
	if g != nil {
		*out = *g
	}
	for _, kv := range paths {
		remote, dir, err := parseRepoPath(kv, home, "--repo-path")
		if err != nil {
			return nil, err
		}
		if out.RepoPaths == nil {
			out.RepoPaths = map[string]string{}
		}
		out.RepoPaths[remote] = dir
	}
	for _, kv := range pathsFor {
		h, rest, ok := strings.Cut(kv, ":")
		h = strings.TrimPrefix(strings.TrimSpace(h), "@")
		if !ok || h == "" {
			return nil, usagef("--repo-path-for wants HANDLE:REMOTE=DIR (got %q)", kv)
		}
		remote, dir, err := parseRepoPath(rest, home, "--repo-path-for")
		if err != nil {
			return nil, err
		}
		if out.RepoPathsFor == nil {
			out.RepoPathsFor = map[string]map[string]string{}
		}
		if out.RepoPathsFor[h] == nil {
			out.RepoPathsFor[h] = map[string]string{}
		}
		out.RepoPathsFor[h][remote] = dir
	}
	for _, r := range forget {
		remote, err := gitstatus.NormalizeRemote(r)
		if err != nil {
			return nil, usagef("--no-repo-path: %v", err)
		}
		delete(out.RepoPaths, remote)
		for h, m := range out.RepoPathsFor {
			delete(m, remote)
			if len(m) == 0 {
				delete(out.RepoPathsFor, h)
			}
		}
	}
	if len(out.RepoPaths) == 0 {
		out.RepoPaths = nil
	}
	if len(out.RepoPathsFor) == 0 {
		out.RepoPathsFor = nil
	}
	return out, nil
}

func showGit(a *app, g *config.Git) {
	share := "off"
	if g.ShareStatus {
		share = "on"
	}
	a.printf("    git: share your status %s", share)
	if g.LogCount > 0 {
		a.printf(", %d commits", g.LogCount)
	}
	a.printf("\n")
	for _, r := range slices.Sorted(maps.Keys(g.RepoPaths)) {
		a.printf("    git: %s = %s\n", r, g.RepoPaths[r])
	}
	for _, h := range slices.Sorted(maps.Keys(g.RepoPathsFor)) {
		for _, r := range slices.Sorted(maps.Keys(g.RepoPathsFor[h])) {
			a.printf("    git: @%s %s = %s\n", h, r, g.RepoPathsFor[h][r])
		}
	}
}

// ownCheckout is the person's checkout of remote: the configured one, else
// the repository the current directory is in, when it has that remote.
func ownCheckout(g *config.Git, remote string) string {
	if d := g.RepoPath("", remote); d != "" {
		return d
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	for d := wd; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			if gitstatus.HasRemote(d, remote) {
				return d
			}
			return ""
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// relayGit reports the person's own checkout of room's repository when
// they turned on share_git_status: at most once every 30 s per checkout,
// and only when it changed (force skips both). It never fails the
// command: problems are a warning on stderr.
func (a *app) relayGit(c *client.Client, res *config.Resolved, room string, force bool) {
	if c == nil || res == nil || res.Profile == nil || res.Profile.Git == nil || !res.Profile.Git.ShareStatus || room == "" {
		return
	}
	g := res.Profile.Git
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	defer cancel()
	var rm struct {
		Room struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
			Repo *struct {
				Remote string `json:"remote"`
				Branch string `json:"branch"`
			} `json:"repo"`
		} `json:"room"`
	}
	if _, err := c.JSON(ctx, "GET", "/api/v1/rooms/"+client.Esc(room), nil, &rm); err != nil || rm.Room.Repo == nil {
		return
	}
	dir := ownCheckout(g, rm.Room.Repo.Remote)
	if dir == "" {
		return
	}
	st, err := a.openStore()
	if err != nil {
		return
	}
	salt, err := gitstatus.LoadSalt(st.Dir)
	if err != nil {
		return
	}
	home, _ := os.UserHomeDir()
	s := gitstatus.Collect(ctx, dir, gitstatus.Options{Remote: rm.Room.Repo.Remote, DefaultBranch: rm.Room.Repo.Branch, Commits: g.LogCount,
		Deny: runner.GitDeny(dir, home, nil)})
	runner.RedactSummary(&s)
	s.Clamp()
	checkout := gitstatus.CheckoutID(salt, dir)
	th := gitstatus.LoadThrottle(filepath.Join(st.Dir, "git-throttle.json"))
	key := res.Name + "/" + rm.Room.ID + "/" + checkout
	if ok, _ := th.Decide(key, s.Hash(), time.Now(), force); !ok {
		return
	}
	if _, err := c.JSON(ctx, "POST", "/api/v1/rooms/"+client.Esc(rm.Room.Slug)+"/git",
		map[string]any{"checkout": checkout, "source": "cli", "summary": s}, nil); err != nil {
		fmt.Fprintf(a.stderr, "kolo: git status not shared with #%s: %v\n", rm.Room.Slug, err)
		return
	}
	th.Mark(key, s.Hash(), time.Now())
	_ = th.Save()
}

const helpGit = `usage: kolo git status [<room>] [--room ROOM] [--refresh] [--wait 5s] [--json]

status shows the git status of a room's repository (when its project
folder is a git checkout, its runners report the repository; kolo room
set --path): for each member's
checkout (agents' through their runners, people's who share theirs) the
branch, HEAD, upstream and ahead/behind counts, uncommitted changes,
stashes and recent commits, and which branches are not pushed. Never
paths, diffs or file contents. Nothing is posted to the room.

--refresh first asks the runners of the room's agents for fresh reports
(they answer without starting a model) and waits up to --wait for them.

With kolo config set --share-git-status, kolo also reports your own
checkout first: the one set with --repo-path REMOTE=DIR, or the repository
you are in. post and read report it too, at most every 30 seconds and only
when it changed.
`

type gitView struct {
	Repo *struct {
		Remote string `json:"remote"`
		Branch string `json:"branch"`
		Name   string `json:"name"`
		URL    string `json:"url"`
	} `json:"repo"`
	Snapshots []struct {
		Member struct {
			Handle string `json:"handle"`
			Kind   string `json:"kind"`
		} `json:"member"`
		Checkout   string            `json:"checkout"`
		Source     string            `json:"source"`
		Summary    gitstatus.Summary `json:"summary"`
		ReportedAt time.Time         `json:"reported_at"`
		Stale      bool              `json:"stale"`
	} `json:"snapshots"`
	Branches []struct {
		Branch   string   `json:"branch"`
		Members  []string `json:"members"`
		Ahead    int      `json:"ahead"`
		Unpushed bool     `json:"unpushed"`
	} `json:"branches"`
	Requested *int `json:"requested"`
}

func cmdGit(a *app, args []string) error {
	if len(args) == 0 || args[0] != "status" {
		return usagef("git needs status")
	}
	f := newFlags("git status")
	roomFlag := f.String("room", "", "the room")
	refresh := f.Bool("refresh", false, "ask the agents' runners for fresh reports first")
	wait := f.Duration("wait", 5*time.Second, "with --refresh, how long to wait for reports")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args[1:])
	if err != nil {
		return err
	}
	room := *roomFlag
	if room == "" && len(pos) == 1 {
		room = pos[0]
	} else if len(pos) > 0 {
		return usagef("git status takes one room")
	}
	if room == "" {
		return usagef("git status needs a room (--room)")
	}
	c, res, err := a.client(f)
	if err != nil {
		return err
	}
	a.relayGit(c, res, room, true)
	path := "/api/v1/rooms/" + client.Esc(room) + "/git"
	var v gitView
	if *refresh {
		var before gitView
		if _, err := c.JSON(a.ctx, "POST", path+"/refresh", map[string]any{}, &before); err != nil {
			return err
		}
		if before.Requested != nil && *before.Requested > 0 {
			fmt.Fprintf(a.stderr, "asked %d runner(s) for fresh reports\n", *before.Requested)
			deadline := time.Now().Add(*wait)
			latest := newest(before)
			for time.Now().Before(deadline) {
				if !sleepCtx(a.ctx, 500*time.Millisecond) {
					return a.ctx.Err()
				}
				var now gitView
				if _, err := c.JSON(a.ctx, "GET", path, nil, &now); err == nil && newest(now).After(latest) {
					// Give the other runners a moment, then show what came.
					sleepCtx(a.ctx, time.Second)
					break
				}
			}
		}
	}
	raw, err := c.JSON(a.ctx, "GET", path, nil, &v)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	printGit(a, room, v)
	return nil
}

func newest(v gitView) time.Time {
	var t time.Time
	for _, s := range v.Snapshots {
		if s.ReportedAt.After(t) {
			t = s.ReportedAt
		}
	}
	return t
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func printGit(a *app, room string, v gitView) {
	if v.Repo == nil {
		a.printf("#%s has no git repository: set its project folder to a git checkout (kolo room set %s --path DIR)\n", room, room)
		return
	}
	a.printf("#%s: %s (default branch %s)\n", room, v.Repo.Remote, v.Repo.Branch)
	if len(v.Snapshots) == 0 {
		a.printf("no checkout has reported yet\n")
		return
	}
	for _, s := range v.Snapshots {
		x := s.Summary
		who := "@" + s.Member.Handle
		if s.Member.Kind == "agent" {
			who += " (agent)"
		}
		a.printf("\n%s · %s · updated %s ago", who, s.Source, time.Since(s.ReportedAt).Round(time.Second))
		if s.Stale {
			a.printf(" · STALE")
		}
		a.printf("\n")
		if x.Unavailable != "" {
			a.printf("  %s\n", x.Unavailable)
			continue
		}
		branch := x.Branch
		if x.Detached {
			branch = "(detached)"
		}
		a.printf("  %s", branch)
		if len(x.Head) >= 7 {
			a.printf(" @ %s", x.Head[:7])
		}
		if x.Upstream != "" {
			a.printf(" → %s, %d ahead, %d behind", x.Upstream, x.Ahead, x.Behind)
		} else if !x.Detached {
			a.printf(", no upstream")
		}
		if x.AheadOfDefault > 0 {
			a.printf(", %d ahead of origin/%s", x.AheadOfDefault, x.DefaultBranch)
		}
		a.printf("\n")
		if x.Clean() {
			a.printf("  clean")
		} else {
			a.printf("  uncommitted: %d staged, %d modified, %d untracked, %d conflicted", x.Staged, x.Modified, x.Untracked, x.Conflicted)
		}
		if x.Stashes > 0 {
			a.printf(", %d stashed", x.Stashes)
		}
		a.printf("\n")
		for _, c := range x.Commits[:min(len(x.Commits), 5)] {
			h := c.Hash
			if len(h) > 7 {
				h = h[:7]
			}
			a.printf("  %s %s (%s)\n", h, c.Subject, c.Author)
		}
	}
	var unpushed []string
	for _, b := range v.Branches {
		if b.Unpushed {
			unpushed = append(unpushed, fmt.Sprintf("%s (%s)", b.Branch, strings.Join(b.Members, ", ")))
		}
	}
	if len(unpushed) > 0 {
		a.printf("\nnot pushed: %s\n", strings.Join(unpushed, "; "))
	}
}

// roomSet changes a room's settings: for now its repository.
func roomSet(a *app, args []string) error {
	f := newFlags("room set")
	path := f.String("path", "", "the room's project folder on your computers, e.g. ~/Developer/brennanMKE/Projects: agents start and work there")
	noPath := f.Bool("no-path", false, "clear the room's project folder")
	team := f.String("team", "", "link the room to this team (slug): the room shows the team's tasks and gets its lead")
	noTeam := f.Bool("no-team", false, "unlink the room from its team")
	asJSON := f.Bool("json", false, "print the JSON answer")
	pos, err := f.parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("room set needs one room")
	}
	if *path != "" && *noPath {
		return usagef("room set takes --path or --no-path, not both")
	}
	if *team != "" && *noTeam {
		return usagef("room set takes --team or --no-team, not both")
	}
	setPath, setTeam := *path != "" || *noPath, *team != "" || *noTeam
	if !setPath && !setTeam {
		return usagef("room set needs --path PATH, --no-path, --team TEAM or --no-team")
	}
	body := map[string]any{}
	if setPath {
		p := *path
		if p != "" {
			// A folder under the home folder is sent as ~/..., which each of
			// your computers reads as its own home.
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				if abs, err := filepath.Abs(p); err == nil && (abs == home || strings.HasPrefix(abs, home+string(filepath.Separator))) {
					p = "~" + strings.TrimPrefix(abs, home)
				}
			}
		}
		body["project_path"] = p
	}
	if setTeam {
		body["team"] = *team // "" unlinks
	}
	c, _, err := a.client(f)
	if err != nil {
		return err
	}
	var out struct {
		Room struct {
			Slug        string  `json:"slug"`
			ProjectPath string  `json:"project_path"`
			Team        *string `json:"team"`
		} `json:"room"`
	}
	raw, err := c.JSON(a.ctx, "PATCH", "/api/v1/rooms/"+client.Esc(pos[0]), body, &out)
	if err != nil {
		return err
	}
	if *asJSON {
		return a.printJSON(raw)
	}
	if setTeam {
		if out.Room.Team == nil || *out.Room.Team == "" {
			a.printf("#%s is linked to no team\n", out.Room.Slug)
		} else {
			a.printf("#%s is linked to team %s: it shows the team's tasks, and the team's lead leads it\n", out.Room.Slug, *out.Room.Team)
		}
	}
	if setPath {
		if out.Room.ProjectPath == "" {
			a.printf("#%s has no project folder\n", out.Room.Slug)
		} else {
			a.printf("#%s's project folder is %s: agents with workspace or full access start and work there, when it is inside their workspace\n", out.Room.Slug, out.Room.ProjectPath)
		}
	}
	return nil
}
