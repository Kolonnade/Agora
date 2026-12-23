package channel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

func approveActions(t *testing.T, state, repo string) {
	t.Helper()
	root, err := ActionsRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	pa, err := ReadProjectActions(root)
	if err != nil {
		t.Fatal(err)
	}
	path := ActionApprovalsPath(state)
	ap, err := LoadActionApprovals(path)
	if err != nil {
		t.Fatal(err)
	}
	ap.Checkouts[root] = ActionApproval{SHA256: pa.SHA256, ApprovedAt: time.Now()}
	if err := SaveActionApprovals(path, ap); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("approvals file: %v %v", fi, err)
	}
}

func touchAction(name, file string) map[string]any {
	return map[string]any{"name": name, "description": "x", "command": []string{"/usr/bin/touch", file}}
}

type actionsFixture struct {
	l           *live
	repo, state string
	logs        *[]string
}

func newActionsFixture(t *testing.T) *actionsFixture {
	repo, state := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	logs := &[]string{}
	var mu sync.Mutex
	s := &Server{StateDir: state, WorkDir: repo, ProfileActions: filepath.Join(state, "actions", "me.json"),
		Logf: func(f string, a ...any) { mu.Lock(); defer mu.Unlock(); *logs = append(*logs, fmt.Sprintf(f, a...)) }}
	l := newLive(s, false)
	l.root, l.meID, l.meHandle = repo, "owner-id", "brennan"
	return &actionsFixture{l: l, repo: repo, state: state, logs: logs}
}

func (f *actionsFixture) offered() []string {
	var out []string
	for _, a := range f.l.publicActions() {
		out = append(out, a.Name)
	}
	slices.Sort(out)
	return out
}

func ownerCall(action string) remoteRequest {
	r := remoteRequest{ID: "q", Action: action, Kind: "command"}
	r.Caller.ID, r.Caller.Handle = "owner-id", "brennan"
	return r
}

// A project's actions are offered only while the file is the one the owner
// approved (0230).
func TestProjectActionsNeedApproval(t *testing.T) {
	f := newActionsFixture(t)
	writeActions(t, f.repo, []map[string]any{touchAction("one", "x")})
	f.l.loadActions(true)
	if got := f.offered(); len(got) != 0 {
		t.Fatalf("an unapproved file offers %v", got)
	}
	root, _ := ActionsRoot(f.repo)
	want := AllowCommand(root)
	if len(f.l.loadErrs) != 1 || !strings.Contains(f.l.loadErrs[0], want) {
		t.Errorf("session_info says %q, want %q", f.l.loadErrs, want)
	}
	if len(*f.logs) != 1 || !strings.Contains((*f.logs)[0], want) {
		t.Errorf("stderr says %q", *f.logs)
	}
	if f.l.loadActions(false); len(*f.logs) != 1 {
		t.Errorf("the same problem is logged again: %q", *f.logs)
	}

	approveActions(t, f.state, f.repo)
	if !f.l.loadActions(false) || !slices.Equal(f.offered(), []string{"one"}) || len(f.l.loadErrs) != 0 {
		t.Fatalf("approved: %v %v", f.offered(), f.l.loadErrs)
	}
	if _, _, reason := f.l.check(ownerCall("one")); reason != "" {
		t.Fatalf("approved action refused: %s", reason)
	}

	// Changed with its size and time kept: it still drops out.
	p := filepath.Join(f.repo, ActionsFile)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	writeActions(t, f.repo, []map[string]any{touchAction("one", "y")})
	if err := os.Chtimes(p, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !f.l.loadActions(false) || len(f.offered()) != 0 || !strings.Contains(f.l.loadErrs[0], "changed since you approved it") {
		t.Fatalf("a changed file: %v %v", f.offered(), f.l.loadErrs)
	}

	// Another checkout with the same file needs its own approval.
	g := newActionsFixture(t)
	writeActions(t, g.repo, []map[string]any{touchAction("one", "x")})
	g.l.s.StateDir = f.state
	if g.l.loadActions(true); len(g.offered()) != 0 {
		t.Errorf("another checkout offers %v", g.offered())
	}
}

// The profile's own file needs no approval, and a project can't replace
// one of its actions.
func TestProfileActionsWin(t *testing.T) {
	f := newActionsFixture(t)
	b, _ := json.Marshal(map[string]any{"actions": []any{touchAction("one", "profile")}})
	if err := os.MkdirAll(filepath.Dir(f.l.s.ProfileActions), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.l.s.ProfileActions, b, 0o600); err != nil {
		t.Fatal(err)
	}
	writeActions(t, f.repo, []map[string]any{touchAction("one", "project"), touchAction("two", "project")})
	f.l.loadActions(true)
	if !slices.Equal(f.offered(), []string{"one"}) {
		t.Fatalf("before approval: %v", f.offered())
	}
	approveActions(t, f.state, f.repo)
	f.l.loadActions(true)
	a, _, _ := f.l.action("one")
	if !slices.Equal(f.offered(), []string{"one", "two"}) || a.Command[1] != "profile" {
		t.Fatalf("after approval: %v, one runs %q", f.offered(), a.Command)
	}
}

// A file or approval that changes between loading and a call refuses the
// call: neither the old command nor the new one runs.
func TestActionRecheckedBeforeRun(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, f *actionsFixture){
		"file changed": func(t *testing.T, f *actionsFixture) {
			writeActions(t, f.repo, []map[string]any{touchAction("one", "new")})
		},
		"file gone": func(t *testing.T, f *actionsFixture) {
			if err := os.Remove(filepath.Join(f.repo, ActionsFile)); err != nil {
				t.Fatal(err)
			}
		},
		"revoked": func(t *testing.T, f *actionsFixture) {
			if err := SaveActionApprovals(ActionApprovalsPath(f.state), &ActionApprovals{}); err != nil {
				t.Fatal(err)
			}
		},
		"unchanged": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newActionsFixture(t)
			writeActions(t, f.repo, []map[string]any{touchAction("one", "old")})
			approveActions(t, f.state, f.repo)
			f.l.loadActions(true)

			var result struct{ Status, Reason string }
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/claim") {
					_ = json.NewEncoder(w).Encode(map[string]any{"request": map[string]any{"id": "q", "action": "one", "kind": "command",
						"caller": map[string]string{"id": "owner-id", "handle": "brennan"}}})
					return
				}
				_ = json.NewDecoder(r.Body).Decode(&result)
				_, _ = w.Write([]byte("{}"))
			}))
			defer srv.Close()
			f.l.s.Client = client.New(srv.URL, "k")
			if change != nil {
				change(t, f)
			}
			f.l.handle(t.Context(), ownerCall("one"))
			_, oldErr := os.Stat(filepath.Join(f.repo, "old"))
			_, newErr := os.Stat(filepath.Join(f.repo, "new"))
			if change == nil {
				if result.Status != "ok" || oldErr != nil {
					t.Fatalf("unchanged: %+v %v", result, oldErr)
				}
				return
			}
			if result.Status != "refused" || !strings.Contains(result.Reason, "kolo session allow") || strings.Contains(result.Reason, f.repo) {
				t.Errorf("result %+v", result)
			}
			if oldErr == nil || newErr == nil {
				t.Error("a command ran")
			}
		})
	}
}

func TestReadProjectActionsRefusesLinks(t *testing.T) {
	f := newActionsFixture(t)
	other := t.TempDir()
	writeActions(t, other, []map[string]any{touchAction("one", "x")})
	if err := os.Symlink(filepath.Join(other, ".agora"), filepath.Join(f.repo, ".agora")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadProjectActions(f.repo); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("a linked folder: %v", err)
	}
}

func TestAllowCommandQuotes(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/a/src/app": "kolo session allow /Users/a/src/app",
		"/a b/$(x)":        "kolo session allow '/a b/$(x)'",
		"/it's":            `kolo session allow '/it'\''s'`,
	} {
		if got := AllowCommand(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
}
