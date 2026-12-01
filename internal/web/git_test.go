package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/gitstatus"
	"github.com/Kolonnade/Agora/internal/store"
)

// TestGitTab sets a room's project folder through its settings, takes its
// repository from a runner's report (0128), and shows
// several checkouts, one of them stale, on the Git tab (0034).
func TestGitTab(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	slug := e.createRoom(e.alex, "code")
	e.addMember(slug, e.alex, e.mina)
	e.addMember(slug, e.alex, e.jonas)

	// No repo: no Git tab.
	body := expect(t, e.get("/r/"+slug, e.alex), 200)
	if strings.Contains(body, `/r/`+slug+`/git"`) {
		t.Fatal("Git tab shown for a room without a repo")
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "Project folder", "Save folder")
	expect(t, e.get("/r/"+slug+"/settings", e.mina), 200, "can set the project folder.")

	// A bad folder is shown again with the error.
	expect(t, e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"project"}, "project_path": {"Developer/Agora"}}), 422, "project_path", `aria-invalid="true"`)
	// Mina is not the owner.
	if w := e.post("/r/"+slug+"/settings", e.mina, url.Values{"section": {"project"}, "project_path": {"~/Developer/Agora"}}); w.Code < 400 {
		t.Fatalf("non-owner set the folder: %d", w.Code)
	}
	w := e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"project"}, "project_path": {"~/Developer/Agora"}})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "#s-project") {
		t.Fatalf("set folder: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "~/Developer/Agora", "Save folder", "Clear")
	// A runner reports the folder is a checkout of the repository.
	e.linkRepo(slug, "github.com/brennanMKE/Agora")
	expect(t, e.get("/r/"+slug+"/settings", e.alex), 200, "github.com/brennanMKE/Agora", "Git tab")
	// The Git tab, before anyone reported.
	expect(t, e.get("/r/"+slug+"/git", e.mina), 200, `aria-current="page">Git</a>`, "No checkout has reported yet", `href="https://github.com/brennanMKE/Agora"`)

	rm, err := e.st.RoomFor(ctx, slug, e.alex.ID)
	if err != nil {
		t.Fatal(err)
	}
	const remote = "github.com/brennanMKE/Agora"
	report := func(m store.Member, checkout string, s gitstatus.Summary) {
		t.Helper()
		if _, err := e.st.ReportGit(ctx, store.GitReport{RoomID: rm.ID, MemberID: m.ID, Checkout: checkout, Source: "cli", Summary: s}); err != nil {
			t.Fatal(err)
		}
	}
	report(e.alex, "aaaaaaaaaaaaaaaa", gitstatus.Summary{Remote: remote, Branch: "main", Head: "1111111111111111111111111111111111111111",
		Upstream: "origin/main", Ahead: 37, AheadOfDefault: 37, Modified: 2, Untracked: 1,
		Files:   []gitstatus.File{{Path: "internal/web/git.go", State: "modified"}},
		Commits: []gitstatus.Commit{{Hash: "1111111", Subject: "Add the <Git> tab", Author: "Alex", Time: time.Now().Add(-time.Hour)}}})
	report(e.mina, "bbbbbbbbbbbbbbbb", gitstatus.Summary{Remote: remote, Branch: "feature/x", Head: "2222222222222222222222222222222222222222",
		AheadOfDefault: 2, Worktrees: []gitstatus.Worktree{{Branch: "feature/x", Head: "2222222", Main: true}, {Branch: "fix", Head: "abc"}}})
	report(e.jonas, "cccccccccccccccc", gitstatus.Summary{Remote: remote, Branch: "main", Head: "3333333333333333333333333333333333333333", Upstream: "origin/main"})
	// Jonas's snapshot is old.
	if _, err := e.st.Pool.Exec(ctx, `UPDATE room_git_snapshots SET reported_at = now() - interval '3 hours' WHERE member_id = $1`, e.jonas.ID); err != nil {
		t.Fatal(err)
	}

	body = expect(t, e.get("/r/"+slug+"/git", e.mina), 200,
		"37 ahead", "uncommitted changes", "2 modified", "1 untracked", "internal/web/git.go", "Add the &lt;Git&gt; tab",
		"feature/x", "no upstream", "Worktrees:", "fix @ abc", "2 branches not pushed", `class="table git-branches"`,
		"Stale. Not updated for a while.", "updated 3 hours ago", "updated just now")
	if n := strings.Count(body, `class="card git-card`); n != 3 {
		t.Fatalf("%d cards", n)
	}
	if n := strings.Count(body, "git-card is-stale"); n != 1 {
		t.Fatalf("%d stale cards", n)
	}
	// The page obeys the CSP like every other page.
	bad := regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=|\sstyle=|javascript:`)
	if m := bad.FindString(body); m != "" {
		t.Errorf("git tab contains %q", m)
	}
	if !strings.Contains(body, `data-page="git"`) && !strings.Contains(body, `"git"`) {
		t.Error("git tab is not a live page")
	}

	// Refresh works without JavaScript.
	w = e.post("/r/"+slug+"/git/refresh", e.mina, url.Values{})
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "done=refresh") {
		t.Fatalf("refresh: %d %s", w.Code, w.Header().Get("Location"))
	}
	expect(t, e.get(w.Header().Get("Location"), e.mina), 200, "Refresh asked.")

	// Clearing the folder hides the tab.
	w = e.post("/r/"+slug+"/settings", e.alex, url.Values{"section": {"project"}, "project_path": {"~/Developer/Agora"}, "action": {"clear"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("clear: %d", w.Code)
	}
	expect(t, e.get("/r/"+slug+"/git", e.alex), 200, "This room has no git repository.")
}
