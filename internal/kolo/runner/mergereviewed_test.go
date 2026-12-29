package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Kolonnade/Karyatid/confine"
	"github.com/Kolonnade/Karyatid/detect"
)

// mergeSetup is a task whose branch has one commit, built and reviewed.
type mergeSetup struct {
	r        *Runner
	j        *TaskJob
	repo, wt string
}

func newMerge(t *testing.T, outer string) *mergeSetup {
	t.Helper()
	tmp, err := os.MkdirTemp(must(os.UserHomeDir()), ".kolo-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	tmp, _ = filepath.EvalSymlinks(tmp)
	home, ws, dir := tmp+"/home", tmp+"/ws", tmp+"/runner"
	for _, d := range []string{home, ws, dir} {
		os.MkdirAll(d, 0o700)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	repo := pipelineRepo(t, ws, home+"/approvals.json")
	m := &mergeSetup{repo: repo, r: &Runner{Name: "mac", Dir: dir, Home: home, Workspace: ws, Outer: outer, RepoPaths: map[string]string{"github.com/acme/demo": repo},
		Detector: &detect.Detector{Home: home}, Environ: []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, PipelineApprovals: home + "/approvals.json", Logf: testLogf(t)}}
	m.j = &TaskJob{ID: "j1", Kind: "merge", Branch: "agora/x", Base: "main", Repo: &RunRepo{Remote: "github.com/acme/demo"}}
	m.j.Task.ID, m.j.Agent.Handle = "0a1b2c3d-0000", "elliot"
	m.wt = m.r.WorktreePath(m.j.Repo.Remote, m.j.Task.ID)
	if _, err := m.r.makeWorktree(context.Background(), m.wt, repo, m.j.Task.ID, m.j.Branch, "main", nil, "Elliot", "elliot", false); err != nil {
		t.Fatal(err)
	}
	m.commit(t, m.wt, "work.txt", "work\n")
	m.build(t)
	return m
}

// build has the branch built and takes the build as reviewed.
func (m *mergeSetup) build(t *testing.T) JobResult {
	t.Helper()
	b := m.r.buildJob(context.Background(), m.j)
	if b.Status != "passed" || b.Commit == "" || b.Main == "" {
		t.Fatalf("build: %+v", b)
	}
	m.j.Commit, m.j.Main = b.Commit, b.Main
	return b
}

// land puts commit on main in the owner's checkout.
func (m *mergeSetup) land(t *testing.T, commit string) {
	t.Helper()
	gitT(t, m.repo, "fetch", "-q", m.wt, commit)
	gitT(t, m.repo, "merge", "-q", "--ff-only", commit)
}

// onBranch has the task's branch point to commit.
func (m *mergeSetup) onBranch(t *testing.T, commit string) {
	gitT(t, m.wt, "reset", "-q", "--hard", commit)
}

func (m *mergeSetup) commit(t *testing.T, dir, file, text string) string {
	t.Helper()
	os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644)
	gitT(t, dir, "add", file)
	gitT(t, dir, "commit", "-qm", file)
	return gitT(t, dir, "rev-parse", "HEAD")
}

func undoes(more bool) func(t *testing.T, m *mergeSetup) {
	return func(t *testing.T, m *mergeSetup) {
		start := gitT(t, m.wt, "rev-parse", "HEAD^")
		m.onBranch(t, start)
		other := m.commit(t, m.wt, "fix.txt", "fixed\n")
		gitT(t, m.wt, "revert", "--no-edit", other)
		m.commit(t, m.wt, "work.txt", "work\n")
		if _, files, _ := strings.Cut(m.build(t).Diff, "\n\n "); strings.Contains(files, "fix.txt") {
			t.Fatal("the diff shows it")
		}
		m.land(t, other)
		if more {
			m.commit(t, m.repo, "main.txt", "x")
		}
	}
}

func TestMergeTakesWhatWasReviewed(t *testing.T) {
	outer, err := confine.OuterSandbox(context.Background())
	if err != nil {
		t.Log("without a sandbox:", err)
		outer = ""
	}
	for name, c := range map[string]struct {
		do     func(t *testing.T, m *mergeSetup)
		status string
		why    string
		check  func(t *testing.T, m *mergeSetup, res JobResult)
	}{
		"as it was": {do: func(*testing.T, *mergeSetup) {}, status: "passed", check: func(t *testing.T, m *mergeSetup, res JobResult) {
			if h := gitT(t, m.repo, "rev-parse", "main"); h != m.j.Commit || res.Commit != h {
				t.Errorf("main is at %s, reported %s, reviewed %s", h, res.Commit, m.j.Commit)
			}
		}},
		"commits added": {do: func(t *testing.T, m *mergeSetup) { m.commit(t, m.wt, "extra.txt", "x") }, status: "failed", why: "needs_build"},
		"replaced": {do: func(t *testing.T, m *mergeSetup) {
			os.WriteFile(m.wt+"/work.txt", []byte("other"), 0o644)
			gitT(t, m.wt, "commit", "-qa", "--amend", "-m", "work.txt")
		}, status: "failed", why: "needs_build"},
		"moved back": {do: func(t *testing.T, m *mergeSetup) {
			gitT(t, m.wt, "reset", "-q", "--hard", "HEAD^")
		}, status: "failed", why: "needs_build"},
		"moved back while main moved on": {do: func(t *testing.T, m *mergeSetup) {
			gitT(t, m.wt, "reset", "-q", "--hard", "HEAD^")
			m.commit(t, m.repo, "main.txt", "x")
		}, status: "failed", why: "needs_build"},
		"no main":          {do: func(_ *testing.T, m *mergeSetup) { m.j.Main = "" }, status: "error", why: "Update the Agora server"},
		"no commit":        {do: func(_ *testing.T, m *mergeSetup) { m.j.Commit = "" }, status: "error", why: "Update the Agora server"},
		"part of a commit": {do: func(_ *testing.T, m *mergeSetup) { m.j.Commit = m.j.Commit[:12] }, status: "error", why: "Update the Agora server"},
		"main moved on": {do: func(t *testing.T, m *mergeSetup) { m.commit(t, m.repo, "main.txt", "x") }, status: "passed", check: func(t *testing.T, m *mergeSetup, res JobResult) {
			if s := gitT(t, m.repo, "diff", "--name-only", "main^", "main"); s != "work.txt" || !strings.Contains(res.Output, "verify: ok") {
				t.Errorf("%s; %s", s, res.Output)
			}
		}},
		// value.txt is fine on both sides, and the build of the two together isn't.
		"main moved on and the build fails": {do: func(t *testing.T, m *mergeSetup) { m.commit(t, m.repo, "value.txt", "bad\n") }, status: "failed", why: "After rebasing"},
		"main moved on, with a conflict":    {do: func(t *testing.T, m *mergeSetup) { m.commit(t, m.repo, "work.txt", "x") }, status: "conflict", why: "work.txt"},
		// What the reviewer saw has no evil.txt: a merge in the branch took it out,
		// and a rebase would leave that merge out.
		"a merge in the branch hides a commit": {do: func(t *testing.T, m *mergeSetup) {
			start := gitT(t, m.wt, "rev-parse", "HEAD^")
			evil := m.commit(t, m.wt, "evil.txt", "evil")
			clean := gitT(t, m.wt, "commit-tree", "-m", "clean", "-p", evil, "-p", start, m.j.Commit+"^{tree}")
			gitT(t, m.wt, "reset", "-q", "--hard", clean)
			b := m.build(t)
			commits, files, _ := strings.Cut(b.Diff, " work.txt |")
			if !strings.Contains(commits, ": evil.txt") || strings.Contains(files, "evil") {
				t.Fatalf("the diff: %s", b.Diff)
			}
			m.commit(t, m.repo, "main.txt", "x")
		}, status: "conflict", why: "than what was reviewed"},
		"a merge in the branch, main where it was": {do: func(t *testing.T, m *mergeSetup) {
			side := gitT(t, m.wt, "commit-tree", "-m", "side", "-p", "HEAD^", "HEAD^{tree}")
			gitT(t, m.wt, "reset", "-q", "--hard", gitT(t, m.wt, "commit-tree", "-m", "merge", "-p", "HEAD", "-p", side, "HEAD^{tree}"))
			m.build(t)
		}, status: "passed", check: func(t *testing.T, m *mergeSetup, _ JobResult) {
			if h := gitT(t, m.repo, "rev-parse", "main"); h != m.j.Commit {
				t.Errorf("main is at %s, not the reviewed %s", h, m.j.Commit)
			}
		}},
		"main is not on what it was compared with": {do: func(t *testing.T, m *mergeSetup) {
			gitT(t, m.repo, "commit", "-q", "--amend", "-m", "Rewritten")
		}, status: "failed", why: "needs_build"},
		// The branch has another task's commit and undoes it: nothing of that shows
		// against a main without it, and it would undo it on a main that has it.
		"undoes what landed since":                    {do: undoes(false), status: "conflict", why: "than what was reviewed"},
		"undoes what landed since, and main moved on": {do: undoes(true), status: "conflict", why: "than what was reviewed"},
		"on top of what landed since": {do: func(t *testing.T, m *mergeSetup) {
			other := m.j.Commit
			m.commit(t, m.wt, "more.txt", "more\n")
			m.build(t)
			m.land(t, other)
		}, status: "passed", check: func(t *testing.T, m *mergeSetup, res JobResult) {
			if h := gitT(t, m.repo, "rev-parse", "main"); h != m.j.Commit || strings.Contains(res.Output, "verify: ok") {
				t.Errorf("main is at %s, not %s, or it was built again: %s", h, m.j.Commit, res.Output)
			}
		}},
		"the owner's git settings": {do: func(t *testing.T, m *mergeSetup) {
			for k, v := range map[string]string{"rebase.autoSquash": "true", "rebase.updateRefs": "true", "rebase.rebaseMerges": "true",
				"rebase.backend": "apply", "apply.whitespace": "fix", "merge.verifySignatures": "true"} {
				gitT(t, m.repo, "config", k, v)
			}
			m.commit(t, m.wt, "space.txt", "end  \n")
			start := gitT(t, m.wt, "rev-parse", "HEAD")
			gitT(t, m.wt, "commit", "-q", "--allow-empty", "-m", "fixup! work.txt")
			side := gitT(t, m.wt, "commit-tree", "-m", "side", "-p", start, "HEAD^{tree}")
			m.onBranch(t, gitT(t, m.wt, "commit-tree", "-m", "merged", "-p", "HEAD", "-p", side, "HEAD^{tree}"))
			m.build(t)
			gitT(t, m.repo, "branch", "keep", start)
			m.commit(t, m.repo, "main.txt", "x")
			gitT(t, m.repo, "checkout", "-q", "-b", "mine") // git would refuse to merge into main there
		}, status: "passed", check: func(t *testing.T, m *mergeSetup, _ JobResult) {
			log := gitT(t, m.repo, "log", "--format=%s", "main")
			if !strings.Contains(log, "fixup! work.txt") || strings.Contains(log, "merged") {
				t.Errorf("main has:\n%s", log)
			}
			if h := gitT(t, m.repo, "log", "-1", "--format=%s %P", "keep"); h != "space.txt "+gitT(t, m.repo, "rev-parse", "keep^") || gitT(t, m.repo, "merge-base", "keep", "main") == gitT(t, m.repo, "rev-parse", "keep") {
				t.Errorf("the owner's branch moved: %s", h)
			}
		}},
		"merged before the runner stopped": {do: func(t *testing.T, m *mergeSetup) {
			gitT(t, m.repo, "fetch", "-q", m.wt, m.j.Branch)
			gitT(t, m.repo, "merge", "-q", "--ff-only", "FETCH_HEAD")
			m.commit(t, m.repo, "work.txt", "changed since\n")
		}, status: "passed"},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMerge(t, outer)
			c.do(t, m)
			main := gitT(t, m.repo, "rev-parse", "main")
			res := m.r.mergeJob(context.Background(), m.j)
			if res.Status != c.status || !strings.Contains(res.Output, c.why) {
				t.Fatalf("%s: %s", res.Status, res.Output)
			}
			_, err := os.Stat(m.wt)
			if c.status == "passed" {
				if err == nil {
					t.Error("the worktree is left")
				}
			} else {
				if h := gitT(t, m.repo, "rev-parse", "main"); h != main {
					t.Errorf("main moved to %s", h)
				}
				if err != nil {
					t.Error("the coder's work is gone")
				}
			}
			if st := gitT(t, m.repo, "status", "--porcelain"); st != "" {
				t.Errorf("the checkout changed: %s", st)
			}
			if c.check != nil {
				c.check(t, m, res)
			}
		})
	}
}

// The reviewer reads what merging the branch does to main, all of it.
func TestReviewDiff(t *testing.T) {
	files := func(diff string) string {
		_, f, _ := strings.Cut(diff, "\n\nCommits:\n")
		_, f, _ = strings.Cut(f, "\n\n")
		return f
	}

	// Main and the branch both merged x and y, and the branch took x's fix out in
	// its merge. Against one of the two merge bases that doesn't show.
	t.Run("two merge bases", func(t *testing.T) {
		for _, swap := range []bool{false, true} {
			m := newMerge(t, "")
			start := gitT(t, m.repo, "rev-parse", "main")
			x := m.commit(t, m.repo, "shared.txt", "fixed\n")
			gitT(t, m.repo, "reset", "-q", "--hard", start)
			y := m.commit(t, m.repo, "y.txt", "y\n")
			gitT(t, m.repo, "merge", "-q", "--no-edit", x)
			gitT(t, m.wt, "fetch", "-q", m.repo, "main")
			p, q := x, y
			if swap {
				p, q = y, x
			}
			m.onBranch(t, gitT(t, m.wt, "commit-tree", "-m", "merge", "-p", p, "-p", q, "FETCH_HEAD^{tree}"))
			m.commit(t, m.wt, "shared.txt", "base\n")
			b := m.build(t)
			if f := files(b.Diff); !strings.Contains(f, "-fixed") {
				t.Errorf("swapped %v: the diff doesn't show the fix going: %s", swap, b.Diff)
			}
		}
	})

	t.Run("the owner's settings", func(t *testing.T) {
		m := newMerge(t, "")
		one, two := strings.Repeat("1", 40), strings.Repeat("2", 40)
		os.WriteFile(m.repo+"/.gitmodules", []byte("[submodule \"lib\"]\n\tpath = lib\n\turl = https://example.com/lib\n\tignore = all\n"), 0o644)
		os.WriteFile(m.repo+"/.gitattributes", []byte("work.txt diff=mine\n"), 0o644)
		gitT(t, m.repo, "add", ".gitmodules", ".gitattributes")
		gitT(t, m.repo, "update-index", "--add", "--cacheinfo", "160000,"+one+",lib")
		gitT(t, m.repo, "commit", "-qm", "lib")
		for k, v := range map[string]string{"diff.ignoreSubmodules": "all", "diff.mine.textconv": "true", "diff.external": "true", "color.ui": "always",
			"diff.submodule": "log", "log.showSignature": "true", "gpg.program": m.repo + "/none"} {
			gitT(t, m.repo, "config", k, v)
		}
		gitT(t, m.wt, "fetch", "-q", m.repo, "main")
		gitT(t, m.wt, "rebase", "-q", "FETCH_HEAD")
		gitT(t, m.wt, "update-index", "--cacheinfo", "160000,"+two+",lib")
		gitT(t, m.wt, "commit", "-qm", "Move lib")
		// A signed commit doesn't run the owner's gpg.
		signed := gitT(t, m.wt, "cat-file", "commit", "HEAD")
		signed = strings.Replace(signed, "\n\n", "\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n -----END PGP SIGNATURE-----\n\n", 1) + "\n"
		os.WriteFile(m.repo+"/none", []byte("#!/bin/sh\ntouch '"+m.repo+"/ran'\n"), 0o755)
		m.onBranch(t, gitIn(t, m.wt, signed, "hash-object", "-t", "commit", "-w", "--stdin"))
		d := m.build(t).Diff
		if f := files(d); !strings.Contains(f, "+Subproject commit "+two) || !strings.Contains(f, "\n+work") || strings.Contains(d, "\x1b") {
			t.Errorf("%s", d)
		}
		if !strings.HasPrefix(d, "git diff "+m.j.Main+" "+m.j.Commit+"\n\nCommits:\n") || !strings.Contains(d, ": Move lib\n") {
			t.Errorf("%.300s", d)
		}
		if _, err := os.Stat(m.repo + "/ran"); err == nil {
			t.Error("gpg ran")
		}
		// No diff, no review.
		gitT(t, m.repo, "config", "diff.renames", "true")
		gitT(t, m.repo, "config", "diff.algorithm", "none-such")
		if b := m.r.buildJob(context.Background(), m.j); b.Status != "error" || !strings.Contains(b.Output, "diff") {
			t.Errorf("without a diff: %+v", b)
		}
	})

	t.Run("lines that look like others", func(t *testing.T) {
		m := newMerge(t, "")
		os.WriteFile(m.wt+"/fake.sh", []byte("a\r+b\u202e\u2028c\U000e0061\u3164\n"), 0o644)
		gitT(t, m.wt, "add", "fake.sh")
		gitT(t, m.wt, "commit", "-qm", "ok\r nothing.txt | 1 +\x1b[2K"+strings.Repeat("long", 100))
		d := m.build(t).Diff
		if strings.ContainsAny(d, "\r\x1b\u202e\u2028") || !strings.Contains(d, "ok^M nothing.txt") || !strings.Contains(d, "+a^M+b<U+202E><U+2028>c<U+E0061><U+3164>") {
			t.Errorf("%s", d)
		}
		if strings.Contains(d, strings.Repeat("long", 50)) {
			t.Error("a subject isn't cut")
		}
	})

	t.Run("behind main", func(t *testing.T) {
		m := newMerge(t, "")
		m.commit(t, m.repo, "main.txt", "x")
		d := m.build(t).Diff
		if f := files(d); !strings.Contains(f, "+work") || strings.Contains(f, "main.txt") {
			t.Errorf("%s", d)
		}
		// The command on the first line shows the same.
		line, _, _ := strings.Cut(d, "\n")
		if out := gitT(t, m.repo, strings.Fields(line)[1:]...); !strings.Contains(out, "+work") || strings.Contains(out, "main.txt") {
			t.Errorf("%s: %s", line, out)
		}
		m.commit(t, m.repo, "work.txt", "mine")
		if b := m.r.buildJob(context.Background(), m.j); b.Status != "conflict" || !strings.Contains(b.Output, "work.txt") {
			t.Errorf("with a conflict: %+v", b)
		}
	})
}

// A merge that is asked for again after the runner stopped resolves the issue once.
func TestMergeResolvesOnce(t *testing.T) {
	for _, rebased := range []bool{false, true} {
		m := newMerge(t, "")
		m.j.Task.Issue = "0001"
		if rebased {
			m.commit(t, m.repo, "main.txt", "x")
		}
		saved := t.TempDir() + "/wt"
		if err := os.CopyFS(saved, os.DirFS(m.wt)); err != nil {
			t.Fatal(err)
		}
		if res := m.r.mergeJob(context.Background(), m.j); res.Status != "passed" {
			t.Fatalf("%+v", res)
		}
		main := gitT(t, m.repo, "rev-parse", "main")
		if s := gitT(t, m.repo, "log", "-1", "--format=%s"); !strings.Contains(s, "Resolve") {
			t.Fatalf("main ends with %q", s)
		}
		if err := os.CopyFS(m.wt, os.DirFS(saved)); err != nil {
			t.Fatal(err)
		}
		if res := m.r.mergeJob(context.Background(), m.j); res.Status != "passed" {
			t.Fatalf("again: %+v", res)
		}
		if h := gitT(t, m.repo, "rev-parse", "main"); h != main {
			t.Errorf("rebased %v: main moved again: %s", rebased, gitT(t, m.repo, "log", "--format=%s", main+"..main"))
		}
	}
}
