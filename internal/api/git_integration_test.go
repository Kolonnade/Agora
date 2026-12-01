package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/store"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

type roomGit struct {
	Repo      *store.RoomRepo     `json:"repo"`
	Snapshots []store.GitSnapshot `json:"snapshots"`
	Branches  []api.GitBranch     `json:"branches"`
	Unpushed  int                 `json:"unpushed"`
	Requested *int                `json:"requested"`
}

// TestRoomProjectPath: a room's project folder (0128) is set by its owner;
// it has no repository until a runner reports the folder is a checkout of
// one, and setting another folder clears it.
func TestRoomProjectPath(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Code", blake)
	b := e.As(brennan)
	var got struct {
		Room store.Room `json:"room"`
	}
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"project_path": " ~/Developer/brennanMKE/Projects/ "}).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Room.ProjectPath != "~/Developer/brennanMKE/Projects" || got.Room.Repo != nil {
		t.Fatalf("room %+v", got.Room)
	}
	for _, bad := range []string{"Developer/x", "~/../etc", "/a/../b", "~", "/", "~/x\ny"} {
		b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"project_path": bad}).Expect(t, http.StatusBadRequest)
	}
	// The repository link is gone from the API.
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"repo": "github.com/x/y"}).Expect(t, http.StatusBadRequest)
	// Only the owner may change it; everyone in the room sees it.
	e.As(blake).Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"project_path": "/tmp"}).Expect(t, http.StatusForbidden)
	var list struct {
		Rooms []store.Room `json:"rooms"`
	}
	e.As(blake).Do("GET", "/api/v1/rooms", nil).Expect(t, http.StatusOK).JSON(t, &list)
	if len(list.Rooms) != 1 || list.Rooms[0].ProjectPath != "~/Developer/brennanMKE/Projects" {
		t.Fatalf("rooms %+v", list.Rooms)
	}

	// A runner reports the folder is a checkout: the room takes its
	// repository, with the default branch it found.
	createAgent(t, b, map[string]any{"handle": "darlene", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "@darlene"}).Expect(t, http.StatusOK)
	_, rs := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	sum := summary("git@github.com:brennanMKE/Projects.git", "main", 0)
	sum.DefaultBranch = "trunk"
	e.Bearer(rs).Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "darlene", "checkout": "abcdef0123456789", "summary": sum}).
		Expect(t, http.StatusOK)
	b.Do("GET", "/api/v1/rooms/"+rm.Slug, nil).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Room.Repo == nil || got.Room.Repo.Remote != "github.com/brennanMKE/Projects" || got.Room.Repo.Branch != "trunk" {
		t.Fatalf("repo %+v", got.Room.Repo)
	}
	// Another folder: the repository goes until a runner reports again.
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"project_path": "~/Developer/other"}).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Room.Repo != nil {
		t.Fatalf("repo kept: %+v", got.Room.Repo)
	}
	// Cleared.
	b.Do("PATCH", "/api/v1/rooms/"+rm.Slug, map[string]any{"project_path": ""}).Expect(t, http.StatusOK).JSON(t, &got)
	if got.Room.ProjectPath != "" || got.Room.Repo != nil {
		t.Fatalf("not cleared: %+v", got.Room)
	}
	// A room without a folder never takes a repository from a report.
	e.Bearer(rs).Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "darlene", "checkout": "abcdef0123456789", "summary": sum}).
		Expect(t, http.StatusConflict)
}

func summary(remote, branch string, ahead int) gitstatus.Summary {
	return gitstatus.Summary{Remote: remote, Branch: branch, Head: "1234567890abcdef1234567890abcdef12345678", Upstream: "origin/" + branch,
		Ahead: ahead, AheadOfDefault: ahead, Modified: 1, Files: []gitstatus.File{{Path: "a.go", State: "modified"}},
		Commits: []gitstatus.Commit{{Hash: "1234567", Subject: "Fix it", Author: "Tester", Time: time.Now()}}}
}

func TestRoomGitReports(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake, carol := e.Member("brennan"), e.Member("blake"), e.Member("carol")
	rm := e.Room(brennan, "Code", blake)
	b := e.As(brennan)
	elliot := createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "@elliot"}).Expect(t, http.StatusOK)
	_, runnerSecret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(runnerSecret)
	const remote = "github.com/brennanMKE/Agora"

	// No repo yet: reports are refused.
	runner.Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "elliot", "checkout": "abcdef0123456789",
		"summary": summary(remote, "main", 0)}).Expect(t, http.StatusConflict)
	e.LinkRepo(rm.Slug, remote)

	// The runner reports Elliot's checkout.
	r := runner.Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "elliot", "checkout": "abcdef0123456789",
		"summary": summary("https://github.com/brennanMKE/Agora.git", "agent/elliot/x", 3)}).Expect(t, http.StatusOK).Map(t)
	if r["changed"] != true {
		t.Fatalf("first report: %v", r)
	}
	// The same summary again is stored as unchanged.
	r = runner.Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "elliot", "checkout": "abcdef0123456789",
		"summary": summary(remote, "agent/elliot/x", 3)}).Expect(t, http.StatusOK).Map(t)
	if r["changed"] != false {
		t.Fatalf("repeat report: %v", r)
	}
	// Refusals: another remote, a path for a checkout, an agent not in the
	// room or not the owner's, another person's runner.
	runner.Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "elliot", "checkout": "abcdef0123456789",
		"summary": summary("github.com/other/repo", "main", 0)}).Expect(t, http.StatusConflict)
	runner.Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "elliot", "checkout": "/Users/brennan/Developer/Agora",
		"summary": summary(remote, "main", 0)}).Expect(t, http.StatusBadRequest)
	other := e.Room(carol, "Elsewhere")
	runner.Do("POST", "/api/v1/runner/git", map[string]any{"room": other.Slug, "agent": "elliot", "checkout": "abcdef0123456789",
		"summary": summary(remote, "main", 0)}).Expect(t, http.StatusNotFound)
	_, blakeRunner := e.Key(blake, api.KeyRequest{Label: "b", Preset: "runner"})
	e.Bearer(blakeRunner).Do("POST", "/api/v1/runner/git", map[string]any{"room": rm.Slug, "agent": "elliot", "checkout": "abcdef0123456789",
		"summary": summary(remote, "main", 0)}).Expect(t, http.StatusNotFound)

	// A person reports their own checkout (kolo with share_git_status).
	_, blakeKey := e.AgentKey(blake, "laptop")
	e.Bearer(blakeKey).Do("POST", "/api/v1/rooms/"+rm.Slug+"/git", map[string]any{"checkout": "0011223344556677", "summary": summary(remote, "main", 0)}).
		Expect(t, http.StatusOK)
	// Someone not in the room cannot report or read.
	_, carolKey := e.AgentKey(carol, "laptop")
	e.Bearer(carolKey).Do("POST", "/api/v1/rooms/"+rm.Slug+"/git", map[string]any{"checkout": "0011223344556677", "summary": summary(remote, "main", 0)}).
		Expect(t, http.StatusNotFound)
	e.As(carol).Do("GET", "/api/v1/rooms/"+rm.Slug+"/git", nil).Expect(t, http.StatusNotFound)
	e.As(carol).Do("POST", "/api/v1/rooms/"+rm.Slug+"/git/refresh", nil).Expect(t, http.StatusNotFound)

	var g roomGit
	e.As(blake).Do("GET", "/api/v1/rooms/"+rm.Slug+"/git", nil).Expect(t, http.StatusOK).JSON(t, &g)
	if g.Repo == nil || g.Repo.Remote != remote || len(g.Snapshots) != 2 {
		t.Fatalf("git %+v", g)
	}
	var es *store.GitSnapshot
	for i := range g.Snapshots {
		if g.Snapshots[i].Member.ID == elliot.ID {
			es = &g.Snapshots[i]
		}
	}
	if es == nil || es.Source != "runner" || es.Summary.Branch != "agent/elliot/x" || es.Summary.Ahead != 3 || es.Checkout != "abcdef0123456789" {
		t.Fatalf("elliot's snapshot %+v", es)
	}
	// Elliot's runner has not sent a heartbeat: the snapshot is stale.
	if es.RunnerOnline == nil || *es.RunnerOnline || !es.Stale {
		t.Fatalf("expected a stale snapshot from an offline runner: %+v", es)
	}
	if g.Unpushed != 1 || len(g.Branches) != 2 {
		t.Fatalf("branches %+v unpushed %d", g.Branches, g.Unpushed)
	}
	// Nothing local is stored.
	for _, s := range g.Snapshots {
		if strings.Contains(s.Summary.Remote, "@") {
			t.Fatalf("credentials stored: %+v", s.Summary)
		}
	}

	// Changing the repo drops the old remote's snapshots.
	e.LinkRepo(rm.Slug, "github.com/brennanMKE/Other")
	e.As(blake).Do("GET", "/api/v1/rooms/"+rm.Slug+"/git", nil).Expect(t, http.StatusOK).JSON(t, &g)
	if len(g.Snapshots) != 0 {
		t.Fatalf("old snapshots kept: %+v", g.Snapshots)
	}
}

func TestRoomGitRefreshClaim(t *testing.T) {
	e := tu.NewEnv(t, tu.Options{})
	brennan, blake := e.Member("brennan"), e.Member("blake")
	rm := e.Room(brennan, "Code", blake)
	b := e.As(brennan)
	createAgent(t, b, map[string]any{"handle": "elliot", "name": "Elliot", "runtime": "claude"})
	b.Do("POST", "/api/v1/rooms/"+rm.Slug+"/members", map[string]string{"member": "@elliot"}).Expect(t, http.StatusOK)
	_, runnerSecret := e.Key(brennan, api.KeyRequest{Label: "mac", Preset: "runner"})
	runner := e.Bearer(runnerSecret)

	e.As(blake).Do("POST", "/api/v1/rooms/"+rm.Slug+"/git/refresh", nil).Expect(t, http.StatusConflict)
	e.LinkRepo(rm.Slug, "github.com/brennanMKE/Agora", "develop")

	var g roomGit
	e.As(blake).Do("POST", "/api/v1/rooms/"+rm.Slug+"/git/refresh", nil).Expect(t, http.StatusOK).JSON(t, &g)
	if g.Requested == nil || *g.Requested != 1 {
		t.Fatalf("requested %+v", g.Requested)
	}
	// Asking again at once does not queue a second request.
	e.As(blake).Do("POST", "/api/v1/rooms/"+rm.Slug+"/git/refresh", nil).Expect(t, http.StatusOK).JSON(t, &g)
	if *g.Requested != 0 {
		t.Fatalf("second refresh requested %d", *g.Requested)
	}

	// A runner that does not list git_status never gets it.
	if r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0}); r.Status != http.StatusNoContent {
		t.Fatalf("old runner got %d %s", r.Status, r.Body)
	}
	// One that does gets a git_status claim, with no token and no model run.
	var c struct {
		Run struct {
			ID     string          `json:"id"`
			Kind   string          `json:"kind"`
			Room   map[string]any  `json:"room"`
			Repo   *store.RoomRepo `json:"repo"`
			Agents []struct {
				Handle string `json:"handle"`
			} `json:"agents"`
			Token string `json:"token"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0, "kinds": []string{"git_status"}}).Expect(t, http.StatusOK).JSON(t, &c)
	if c.Run.Kind != "git_status" || c.Run.Room["slug"] != rm.Slug || c.Run.Repo == nil || c.Run.Repo.Branch != "develop" ||
		len(c.Run.Agents) != 1 || c.Run.Agents[0].Handle != "elliot" || c.Run.Token != "" {
		t.Fatalf("git claim %+v", c.Run)
	}
	// Claimed once.
	if r := runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0, "kinds": []string{"git_status"}}); r.Status != http.StatusNoContent {
		t.Fatalf("claimed twice: %d %s", r.Status, r.Body)
	}

	// An agent run's claim carries the room's repo.
	b.Post(rm.Slug, "@elliot status?")
	var ar struct {
		Run struct {
			Kind string          `json:"kind"`
			Repo *store.RoomRepo `json:"repo"`
		} `json:"run"`
	}
	runner.Do("POST", "/api/v1/runner/claim", map[string]any{"wait": 0, "kinds": []string{"git_status"}}).Expect(t, http.StatusOK).JSON(t, &ar)
	if ar.Run.Kind != "agent" || ar.Run.Repo == nil || ar.Run.Repo.Remote != "github.com/brennanMKE/Agora" {
		t.Fatalf("agent claim %+v", ar.Run)
	}
}
