package issuesync

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/api"
	"github.com/Kolonnade/Agora/internal/kolo/client"
	tu "github.com/Kolonnade/Agora/internal/testutil"
)

// gitT runs git in dir for a test, with an identity and no user config.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// The sync running on its own (0051): a watcher syncs when issues/ changed,
// skips a pass when nothing did, and syncs anyway once Full has passed. On
// a ref it reads what was committed (not the working copy), and with Fetch
// what was pushed to origin by another clone.
func TestWatcherSyncsOnItsOwn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("needs git")
	}
	e := tu.NewEnv(t, tu.Options{})
	brennan := e.Member("brennan")
	core := e.Room(brennan, "Core")
	team := e.Team(brennan, core)
	_, key := e.Key(brennan, api.KeyRequest{Label: "sync", Preset: "agent"})
	c := client.New(e.URL, key)
	ctx := context.Background()
	titles := func() []string {
		t.Helper()
		var out struct {
			Tasks []Task `json:"tasks"`
		}
		if _, err := c.JSON(ctx, "GET", "/api/v1/tasks"+client.Query("team", team.Slug), nil, &out); err != nil {
			t.Fatal(err)
		}
		var ts []string
		for _, k := range out.Tasks {
			ts = append(ts, k.Title)
		}
		slices.Sort(ts)
		return ts
	}

	// origin, and the team's checkout of it.
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	gitT(t, root, "init", "--bare", "-b", "main", origin)
	seed := filepath.Join(root, "seed")
	gitT(t, root, "clone", "-q", origin, seed)
	os.MkdirAll(filepath.Join(seed, "issues"), 0o755)
	write := func(dir, n, title string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "issues", n+".md"), []byte(issueFile(n, title, "open", "Details.")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(dir, msg string) {
		t.Helper()
		gitT(t, dir, "add", "-A")
		gitT(t, dir, "commit", "-q", "-m", msg)
	}
	write(seed, "0001", "First bug")
	commit(seed, "first")
	gitT(t, seed, "push", "-q", "origin", "main")
	repo := filepath.Join(root, "checkout")
	gitT(t, root, "clone", "-q", origin, repo)

	now := time.Now()
	w := &Watcher{Syncer: &Syncer{Client: c, Team: team.Slug, Repo: repo, Ref: "main"}, Now: func() time.Time { return now }}
	pass := func(wantSynced bool) Report {
		t.Helper()
		synced, rep, err := w.Pass(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if synced != wantSynced {
			t.Fatalf("synced %v, want %v", synced, wantSynced)
		}
		return rep
	}
	if rep := pass(true); rep.Created != 1 {
		t.Fatalf("first pass %+v", rep)
	}
	pass(false) // nothing changed

	// On a ref, only committed issues count: a file in the working copy
	// alone is not synced; once committed, it is.
	write(repo, "0002", "Second bug")
	pass(false)
	commit(repo, "second")
	if rep := pass(true); rep.Created != 1 || !slices.Equal(titles(), []string{"First bug", "Second bug"}) {
		t.Fatalf("after the commit: %+v %v", rep, titles())
	}

	// Nothing changed, but Full has passed: synced anyway.
	pass(false)
	now = now.Add(DefaultFull + time.Second)
	if rep := pass(true); rep.Unchanged != 2 {
		t.Fatalf("full pass %+v", rep)
	}

	// Pushed from elsewhere: origin/main with Fetch picks it up.
	write(seed, "0003", "Third bug")
	commit(seed, "third")
	gitT(t, seed, "push", "-q", "origin", "main")
	w2 := &Watcher{Syncer: &Syncer{Client: c, Team: team.Slug, Repo: repo, Ref: "origin/main"}, Fetch: true}
	if _, rep, err := w2.Pass(ctx); err != nil || rep.Created != 1 || !slices.Contains(titles(), "Third bug") {
		t.Fatalf("fetched pass: %+v %v %v", rep, err, titles())
	}

	// The working copy (no ref), as kolo task issues reads it.
	w3 := &Watcher{Syncer: &Syncer{Client: c, Team: team.Slug, Repo: repo, State: filepath.Join(root, "wc.json")}}
	if _, _, err := w3.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	write(repo, "0004", "Fourth bug")
	if synced, rep, err := w3.Pass(ctx); err != nil || !synced || rep.Created == 0 || !slices.Contains(titles(), "Fourth bug") {
		t.Fatalf("working copy: %v %+v %v %v", synced, rep, err, titles())
	}
	if synced, _, _ := w3.Pass(ctx); synced {
		t.Fatal("working copy: synced again with nothing changed")
	}

	// A bad ref is refused before git sees it.
	for _, ref := range []string{"--output=x", "main..evil", "main:issues", ""} {
		if err := CheckRef(ref); err == nil {
			t.Errorf("ref %q accepted", ref)
		}
	}
	if err := CheckRef("origin/main"); err != nil {
		t.Error(err)
	}

	// Run: the first pass is at once; it returns when stopped.
	write(seed, "0005", "Fifth bug")
	commit(seed, "fifth")
	gitT(t, seed, "push", "-q", "origin", "main")
	w4 := &Watcher{Syncer: &Syncer{Client: c, Team: team.Slug, Repo: repo, Ref: "origin/main"}, Fetch: true, Every: 20 * time.Millisecond, Logf: t.Logf}
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w4.Run(rctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for !slices.Contains(titles(), "Fifth bug") {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("Run did not sync: %v", titles())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
