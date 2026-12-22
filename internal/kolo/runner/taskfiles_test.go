package runner

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/confine"
)

const (
	taskA = "1a2b3c4d-0000-4000-8000-000000000001"
	taskB = "5e6f7a8b-0000-4000-8000-000000000002"
)

// downloads counts the original-content requests for an asset.
func downloads(f *fake, id string) int {
	n := 0
	for _, r := range f.requests() {
		if r.Method == "GET" && r.Path == "/api/v1/assets/"+id+"/content" {
			n++
		}
	}
	return n
}

// TestTaskFilesReuse: two runs of one task share <scratch>/task-<id8>/files
// and the second doesn't download again; the folder outlives Close.
func TestTaskFilesReuse(t *testing.T) {
	f, c := filesFake(t)
	scratch, _ := filepath.EvalSymlinks(t.TempDir())
	ix := &taskIndex{Path: filepath.Join(t.TempDir(), "task-files.json")}
	ctx := context.Background()

	rf, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(scratch, "task-1a2b3c4d", "files")
	if rf.Dir != want {
		t.Fatalf("dir %s, want %s", rf.Dir, want)
	}
	for _, d := range []string{filepath.Dir(want), want} {
		if fi, err := os.Lstat(d); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, fi, err)
		}
	}
	// Another run can't take the folder while this one holds it.
	if _, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 0); err == nil {
		t.Fatal("two runs held one task's folder")
	}
	got := rf.Prefetch(ctx, []client.Asset{asset(t, f, "3f2a9c1e-aaaa")}, t.Logf)
	if got["3f2a9c1e-aaaa"] != filepath.Join(want, "3f2a9c1e-logo.png") {
		t.Fatalf("prefetch %v", got)
	}
	if len(rf.Existing()) != 1 {
		t.Errorf("existing %v", rf.Existing())
	}
	rf.Close()
	if _, err := os.Stat(filepath.Join(want, "3f2a9c1e-logo.png")); err != nil {
		t.Fatalf("the task's folder did not outlive the run: %v", err)
	}

	rf2, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rf2.Close()
	kept := rf2.Existing()
	if len(kept) != 1 || kept[0].AssetID != "3f2a9c1e-aaaa" || kept[0].Size != 18 {
		t.Errorf("kept %+v", kept)
	}
	got = rf2.Prefetch(ctx, []client.Asset{asset(t, f, "3f2a9c1e-aaaa")}, t.Logf)
	if got["3f2a9c1e-aaaa"] != filepath.Join(want, "3f2a9c1e-logo.png") {
		t.Fatalf("prefetch %v", got)
	}
	if n := downloads(f, "3f2a9c1e-aaaa"); n != 1 {
		t.Errorf("downloaded %d times, want 1", n)
	}
	// A changed file (another size) is downloaded again.
	os.WriteFile(filepath.Join(want, "3f2a9c1e-logo.png"), []byte("edited"), 0o600)
	if _, err := rf2.Save(ctx, asset(t, f, "3f2a9c1e-aaaa"), ""); err != nil {
		t.Fatal(err)
	}
	if n := downloads(f, "3f2a9c1e-aaaa"); n != 2 {
		t.Errorf("an edited file was reused (%d downloads)", n)
	}
	// Another task gets its own folder.
	other, err := newTaskFiles(scratch, ix, taskB, "ag1", "r1", c, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if other.Dir == rf2.Dir || len(other.Existing()) != 0 {
		t.Errorf("other task %s %v", other.Dir, other.Existing())
	}
	// The per-run limit counts this run's downloads only.
	if rf2.used != 18 {
		t.Errorf("used %d", rf2.used)
	}
}

// TestTaskFilesSymlink: a folder name the agent swapped for a symlink is
// replaced, not followed.
func TestTaskFilesSymlink(t *testing.T) {
	_, c := filesFake(t)
	scratch, _ := filepath.EvalSymlinks(t.TempDir())
	ix := &taskIndex{Path: filepath.Join(t.TempDir(), "task-files.json")}
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(scratch, "task-1a2b3c4d")); err != nil {
		t.Fatal(err)
	}
	rf, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	if fi, err := os.Lstat(filepath.Join(scratch, "task-1a2b3c4d")); err != nil || !fi.IsDir() {
		t.Fatalf("not a directory: %v %v", fi, err)
	}
	if ents, _ := os.ReadDir(elsewhere); len(ents) != 0 {
		t.Errorf("made the folder through the link: %v", ents)
	}
}

// TestTaskFilesCap: past the task's cap the oldest files go first, but
// never the trigger's files nor the file just saved.
func TestTaskFilesCap(t *testing.T) {
	f, c := filesFake(t)
	f.addFile(client.Asset{ID: "half0000-bin", Filename: "half.bin", ContentType: "application/octet-stream", Status: "ready"}, bytes.Repeat([]byte("h"), 2048), nil)
	scratch := t.TempDir()
	ix := &taskIndex{Path: filepath.Join(t.TempDir(), "task-files.json")}
	ctx := context.Background()
	old := time.Now().Add(-time.Hour)

	rf, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 5000)
	if err != nil {
		t.Fatal(err)
	}
	// The agent's own file, oldest of all, counts and goes first.
	os.WriteFile(filepath.Join(rf.Dir, "notes.txt"), bytes.Repeat([]byte("n"), 100), 0o600)
	os.Chtimes(filepath.Join(rf.Dir, "notes.txt"), old.Add(-time.Hour), old.Add(-time.Hour))
	if _, err := rf.Save(ctx, asset(t, f, "big00000-zip"), ""); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(filepath.Join(rf.Dir, "big00000-big.zip"), old, old)
	if _, err := rf.Save(ctx, asset(t, f, "3f2a9c1e-aaaa"), ""); err != nil {
		t.Fatal(err)
	}
	rf.Close()
	names := func(dir string) string {
		ents, _ := os.ReadDir(dir)
		var ns []string
		for _, e := range ents {
			ns = append(ns, e.Name())
		}
		return strings.Join(ns, ",")
	}
	if got := names(rf.Dir); got != "3f2a9c1e-logo.png,big00000-big.zip,notes.txt" {
		t.Fatalf("under the cap: %s", got)
	}

	// 4214 + 2048 > 5000: the agent's notes and the old zip go, oldest first.
	rf2, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 5000)
	if err != nil {
		t.Fatal(err)
	}
	rf2.Prefetch(ctx, []client.Asset{asset(t, f, "half0000-bin")}, t.Logf)
	if got := names(rf2.Dir); got != "3f2a9c1e-logo.png,half0000-half.bin" {
		t.Errorf("after eviction: %s", got)
	}
	e, _ := ix.get(filepath.Dir(rf2.Dir))
	for _, tf := range e.Files {
		if tf.AssetID == "big00000-zip" {
			t.Errorf("evicted file still in the index: %+v", e.Files)
		}
	}
	rf2.Close()

	// The trigger's files stay even when they alone are over the cap.
	rf3, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 5000)
	if err != nil {
		t.Fatal(err)
	}
	defer rf3.Close()
	rf3.Prefetch(ctx, []client.Asset{asset(t, f, "half0000-bin"), asset(t, f, "big00000-zip")}, t.Logf)
	if got := names(rf3.Dir); got != "big00000-big.zip,half0000-half.bin" {
		t.Errorf("trigger's files: %s", got)
	}
}

// TestTaskFilesClear: a dropped session empties the folder and its index.
func TestTaskFilesClear(t *testing.T) {
	f, c := filesFake(t)
	scratch := t.TempDir()
	ix := &taskIndex{Path: filepath.Join(t.TempDir(), "task-files.json")}
	rf, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	rf.Save(context.Background(), asset(t, f, "3f2a9c1e-aaaa"), "")
	os.MkdirAll(filepath.Join(rf.Dir, "sub"), 0o700)
	rf.Clear()
	if ents, _ := os.ReadDir(rf.Dir); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
	if e, ok := ix.get(filepath.Dir(rf.Dir)); !ok || len(e.Files) != 0 {
		t.Errorf("index %+v %v", e, ok)
	}
	// Non-task folders: Clear and Existing do nothing.
	plain, _ := newRunFiles(scratch, c, 0, 0)
	defer plain.Close()
	os.WriteFile(filepath.Join(plain.Dir, "x"), []byte("x"), 0o600)
	plain.Clear()
	if _, err := os.Stat(filepath.Join(plain.Dir, "x")); err != nil || plain.Existing() != nil {
		t.Error("Clear touched a run's folder")
	}
}

// TestSweepTaskFiles: the sweep removes the folders of done, cancelled,
// moved, gone and long-unused tasks, keeps the active ones and the ones a
// live run holds, and only the unused ones when Agora can't say.
func TestSweepTaskFiles(t *testing.T) {
	ids := map[string]string{
		"done":      "d0000000-0000-4000-8000-000000000001",
		"cancelled": "c0000000-0000-4000-8000-000000000002",
		"moved":     "e0000000-0000-4000-8000-000000000003",
		"gone":      "90000000-0000-4000-8000-000000000004",
		"idle":      "10000000-0000-4000-8000-000000000005",
		"active":    "a0000000-0000-4000-8000-000000000006",
		"live":      "11000000-0000-4000-8000-000000000007",
	}
	mk := func(t *testing.T, legacy bool) (*Runner, map[string]string, *runFiles) {
		f := newFake(t)
		if !legacy {
			f.taskState = map[string]map[string]any{
				ids["done"]:      {"status": "done", "room_id": "r1"},
				ids["cancelled"]: {"status": "cancelled", "room_id": "r1"},
				ids["moved"]:     {"status": "claimed", "room_id": "r2"},
				ids["idle"]:      {"status": "claimed", "room_id": "r1"},
				ids["active"]:    {"status": "claimed", "room_id": "r1"},
				ids["live"]:      {"status": "done", "room_id": "r1"},
			}
		}
		r := &Runner{Client: client.New(f.URL, runnerKey), Dir: t.TempDir(), Logf: testLogf(t)}
		scratch := filepath.Join(r.Dir, "elliot", "studio")
		os.MkdirAll(scratch, 0o700)
		ix := r.taskIdx()
		dirs := map[string]string{}
		var live *runFiles
		for k, id := range ids {
			rf, err := newTaskFiles(scratch, ix, id, "ag1", "r1", nil, 0, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(rf.Dir, "f.txt"), []byte("x"), 0o600)
			dirs[k] = filepath.Dir(rf.Dir)
			if k == "live" {
				live = rf
			} else {
				rf.Close()
			}
		}
		ix.update(func(m map[string]*taskFolder) error {
			m[dirs["idle"]].LastUsed = time.Now().Add(-TaskFilesIdle - time.Hour)
			return nil
		})
		return r, dirs, live
	}
	check := func(t *testing.T, r *Runner, dirs map[string]string, gone ...string) {
		t.Helper()
		for k, d := range dirs {
			_, err := os.Stat(d)
			_, indexed := r.taskIdx().get(d)
			if want := strings.Contains(" "+strings.Join(gone, " ")+" ", " "+k+" "); want != errors.Is(err, os.ErrNotExist) || want == indexed {
				t.Errorf("%s: removed=%v indexed=%v, want removed=%v", k, err != nil, indexed, want)
			}
		}
	}

	t.Run("agora", func(t *testing.T) {
		r, dirs, live := mk(t, false)
		r.sweepTaskFiles(context.Background())
		check(t, r, dirs, "done", "cancelled", "moved", "gone", "idle")
		// Once the live run ends, the next sweep takes it.
		live.Close()
		r.sweepTaskFiles(context.Background())
		check(t, r, dirs, "done", "cancelled", "moved", "gone", "idle", "live")
	})
	t.Run("older agora", func(t *testing.T) {
		r, dirs, live := mk(t, true)
		defer live.Close()
		r.sweepTaskFiles(context.Background())
		check(t, r, dirs, "idle")
	})
	t.Run("missing folder", func(t *testing.T) {
		r, dirs, live := mk(t, false)
		defer live.Close()
		os.RemoveAll(dirs["done"])
		r.sweepTaskFiles(context.Background())
		if _, ok := r.taskIdx().get(dirs["done"]); ok {
			t.Error("a missing folder stayed in the index")
		}
	})
}

// TestRunnerTaskFiles runs a task's runs end to end: they share a folder
// and don't download again, the prompt lists what is kept, a dropped
// session empties it, and the run that leaves the task done removes it.
// A run that isn't a task's still gets a fresh folder, deleted after.
func TestRunnerTaskFiles(t *testing.T) {
	s := newSetup(t, cli.Claude, `printf '%s' "$AGORA_FILES_DIR" > "$(dirname "$0")/files-dir"
ls "$AGORA_FILES_DIR" > "$(dirname "$0")/files-ls"
echo '{"type":"result","is_error":false,"result":"ok","session_id":"sess-1"}'`)
	s.f.addFile(client.Asset{ID: "3f2a9c1e-aaaa", Filename: "logo.png", ContentType: "image/png", Kind: "image", Status: "ready"},
		[]byte("ORIGINAL-PNG-BYTES"), []byte("DISPLAY-JPEG"))
	s.f.taskState = map[string]map[string]any{taskA: {"status": "claimed", "room_id": "r1"}}
	n := 0
	task := func(atts ...client.Asset) *Run {
		n++
		r := sampleRun()
		r.ID, r.TaskID = "run-"+itoa(n), taskA
		r.Task = &TaskInfo{ID: taskA, Title: "Crop the logo", Status: "claimed"}
		r.Trigger.Attachments = atts
		return r
	}
	logo := client.Asset{ID: "3f2a9c1e-aaaa", Filename: "logo.png", ContentType: "image/png", Size: 18, Status: "ready"}
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(s.bin, name)); return string(b) }
	real, _ := filepath.EvalSymlinks(s.dir)
	dir := filepath.Join(real, "elliot", "studio", "task-1a2b3c4d", "files")

	if fin := s.runOne(t, task(logo)); fin["status"] != "done" {
		t.Fatalf("finish %v", fin)
	}
	if got := read("files-dir"); got != dir {
		t.Fatalf("AGORA_FILES_DIR %q, want %q", got, dir)
	}
	args := read("args.txt")
	if !strings.Contains(args, "kept for the task's next runs") || strings.Contains(args, "deleted when this run ends") {
		t.Errorf("prompt:\n%s", args)
	}
	if _, err := os.Stat(filepath.Join(dir, "3f2a9c1e-logo.png")); err != nil {
		t.Fatalf("not kept: %v", err)
	}

	// The follow-up resumes the session and reuses the file.
	s.runOne(t, task(logo))
	if n := downloads(s.f, "3f2a9c1e-aaaa"); n != 1 {
		t.Errorf("downloaded %d times, want 1", n)
	}
	if args := read("args.txt"); !strings.Contains(args, "--resume") || !strings.Contains(args, "Already there from earlier runs:\n- "+filepath.Join(dir, "3f2a9c1e-logo.png")+" (") {
		t.Errorf("prompt:\n%s", args)
	}

	// A run outside the task: a fresh ag_ folder, deleted afterwards.
	plain := sampleRun()
	plain.ID = "run-plain"
	s.runOne(t, plain)
	if got := read("files-dir"); !strings.HasPrefix(filepath.Base(got), "ag_") {
		t.Errorf("non-task folder %q", got)
	} else if _, err := os.Stat(got); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("non-task folder kept: %v", err)
	}

	// New instructions drop the session: the folder starts empty.
	r := task()
	r.Agent.Instructions += " Be brief."
	s.runOne(t, r)
	if ls := read("files-ls"); strings.TrimSpace(ls) != "" {
		t.Errorf("a new session saw old files: %q", ls)
	}

	// The run that leaves the task done removes its folder.
	s.f.mu.Lock()
	s.f.taskState[taskA] = map[string]any{"status": "done", "room_id": "r1"}
	s.f.mu.Unlock()
	r = task(logo)
	r.Agent.Instructions += " Be brief."
	s.runOne(t, r)
	waitFor(t, "the folder to go", func() bool { _, err := os.Stat(filepath.Dir(dir)); return errors.Is(err, os.ErrNotExist) })
	if _, ok := s.r.taskIdx().get(filepath.Dir(dir)); ok {
		b, _ := os.ReadFile(filepath.Join(s.dir, "task-files.json"))
		t.Errorf("still in the index: %s", b)
	}
}

// TestRunnerTaskFilesCleanup: cancelled and moved tasks lose their folder
// at the end of the run.
func TestRunnerTaskFilesCleanup(t *testing.T) {
	for name, st := range map[string]map[string]any{
		"cancelled": {"status": "cancelled", "room_id": "r1"},
		"moved":     {"status": "claimed", "room_id": "r9"},
		"new team":  {"status": "claimed", "room_id": "r1", "team_id": "team-2"},
		"gone":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
			s.f.taskState = map[string]map[string]any{}
			if st != nil {
				s.f.taskState[taskA] = st
			}
			r := sampleRun()
			r.TaskID = taskA
			r.Task = &TaskInfo{ID: taskA, Title: "T", Status: "claimed", TeamID: "team-1"}
			s.runOne(t, r)
			d := filepath.Join(s.dir, "elliot", "studio", "task-1a2b3c4d")
			waitFor(t, "the folder to go", func() bool { _, err := os.Stat(d); return errors.Is(err, os.ErrNotExist) })
		})
	}
	// A task still in progress in the same room and team keeps its folder,
	// and the index remembers the task's team.
	{
		s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
		s.f.taskState = map[string]map[string]any{taskA: {"status": "claimed", "room_id": "r1", "team_id": "team-1"}}
		r := sampleRun()
		r.TaskID = taskA
		r.Task = &TaskInfo{ID: taskA, Title: "T", Status: "claimed", TeamID: "team-1"}
		s.runOne(t, r)
		d := filepath.Join(s.dir, "elliot", "studio", "task-1a2b3c4d")
		if _, err := os.Stat(filepath.Join(d, "files")); err != nil {
			t.Errorf("an active task's folder was removed: %v", err)
		}
		real, _ := filepath.EvalSymlinks(d)
		if e, ok := s.r.taskIdx().get(real); !ok || e.TeamID != "team-1" {
			t.Errorf("index entry %+v %v", e, ok)
		}
	}
	// An older Agora (no tasks/state): the folder stays for the idle sweep.
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s"}'`)
	r := sampleRun()
	r.TaskID = taskA
	r.Task = &TaskInfo{ID: taskA, Title: "T", Status: "claimed"}
	s.runOne(t, r)
	if _, err := os.Stat(filepath.Join(s.dir, "elliot", "studio", "task-1a2b3c4d", "files")); err != nil {
		t.Errorf("removed without Agora's answer: %v", err)
	}
}

// TestTaskFilesPrefixCollision: a task whose id starts like another's gets
// the same folder name, but never the other task's files.
func TestTaskFilesPrefixCollision(t *testing.T) {
	_, c := filesFake(t)
	scratch, _ := filepath.EvalSymlinks(t.TempDir())
	ix := &taskIndex{Path: filepath.Join(t.TempDir(), "task-files.json")}
	a, err := newTaskFiles(scratch, ix, taskA, "ag1", "r1", c, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(a.Dir, "a.txt"), []byte("a"), 0o600)
	a.Close()
	twin := "1a2b3c4d-ffff-4000-8000-00000000000f"
	b, err := newTaskFiles(scratch, ix, twin, "ag1", "r1", c, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.Dir != a.Dir {
		t.Fatalf("dirs %s %s", a.Dir, b.Dir)
	}
	if ents, _ := os.ReadDir(b.Dir); len(ents) != 0 {
		t.Errorf("the other task's files: %v", ents)
	}
	if e, _ := ix.get(filepath.Dir(b.Dir)); e.TaskID != twin {
		t.Errorf("index %+v", e)
	}
}

// TestSeatbeltTaskFiles: an agent may use its own task's folder, but not
// another agent's, nor the runner's index of task folders.
func TestSeatbeltTaskFiles(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS only")
	}
	if _, err := confine.OuterSandbox(context.Background()); err != nil {
		t.Skipf("no Seatbelt here: %v", err)
	}
	home, _ := filepath.EvalSymlinks(t.TempDir())
	runnerDir := filepath.Join(home, ".local", "share", "agora-runner")
	mine, theirs := filepath.Join(runnerDir, "elliot", "studio"), filepath.Join(runnerDir, "joey", "studio")
	os.MkdirAll(mine, 0o700)
	os.MkdirAll(theirs, 0o700)
	r := &Runner{Dir: runnerDir, Home: home}
	a, err := newTaskFiles(mine, r.taskIdx(), taskA, "ag1", "r1", nil, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := newTaskFiles(theirs, r.taskIdx(), taskB, "ag2", "r1", nil, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	os.WriteFile(filepath.Join(a.Dir, "mine.png"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(b.Dir, "theirs.png"), []byte("x"), 0o600)

	ws := r.workspace(&Run{}, mine, filepath.Join(mine, "outbox"))
	j := r.jail(cli.Claude, ws, filepath.Join(runnerDir, ".runs", "run-1"), "")
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	j.ProxyPort = 1
	index := filepath.Join(runnerDir, "task-files.json")
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"cat " + filepath.Join(a.Dir, "mine.png"), true},
		{"echo x > " + filepath.Join(a.Dir, "new.txt"), true},
		{"cat " + filepath.Join(b.Dir, "theirs.png"), false},
		{"ls " + b.Dir, false},
		{"echo x > " + filepath.Join(b.Dir, "planted.txt"), false},
		{"echo '{}' > " + index, false},
	} {
		out, err := exec.Command(confine.SandboxExec, "-p", j.Seatbelt(), "/bin/sh", "-c", c.cmd).CombinedOutput()
		if (err == nil) != c.want {
			t.Errorf("%q: allowed=%v, want %v (%s)", c.cmd, err == nil, c.want, strings.TrimSpace(string(out)))
		}
	}
}
