package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Klimax/filelock"
)

// A task's files folder (0053). A task's runs (0043) share one CLI session,
// so they share one files folder too: <scratch>/task-<id8>/files, kept
// until the task is done, cancelled or moved, its session is dropped, or it
// sits unused for TaskFilesIdle. Other runs keep 0041's per-run folder.
const (
	taskDirPrefix = "task-"
	// DefaultTaskFilesLimit bounds one task's folder (kolo runner
	// --task-files-limit): past it the oldest files go first.
	DefaultTaskFilesLimit = 500 << 20
	// TaskFilesIdle is how long an unused task folder is kept.
	TaskFilesIdle = 14 * 24 * time.Hour
	// taskFilesSweepEvery is how often the runner checks its task folders.
	taskFilesSweepEvery = time.Hour
)

// taskFolder is what the runner knows of one task's folder, in its own
// index (<runner dir>/task-files.json), out of the agent's reach: the
// agent can write in its scratch directory, so nothing the runner trusts
// is kept there.
type taskFolder struct {
	TaskID   string     `json:"task_id"`
	AgentID  string     `json:"agent_id"`
	RoomID   string     `json:"room_id"`
	TeamID   string     `json:"team_id,omitempty"`
	LastUsed time.Time  `json:"last_used"`
	Files    []taskFile `json:"files,omitempty"`
}

// taskFile is a file the runner saved in a task's folder.
type taskFile struct {
	AssetID string    `json:"asset_id"`
	Variant string    `json:"variant,omitempty"`
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Added   time.Time `json:"added"`
}

// taskIndex is the runner's index of task folders, keyed by the folder's
// path (<scratch>/task-<id8>). Both workers of a runner (0040) use it, so
// every change re-reads it under a lock on the file.
type taskIndex struct{ Path string }

func (ix *taskIndex) update(fn func(m map[string]*taskFolder) error) error {
	if err := os.MkdirAll(filepath.Dir(ix.Path), 0o700); err != nil {
		return err
	}
	unlock, err := filelock.Lock(ix.Path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	m := map[string]*taskFolder{}
	if b, err := os.ReadFile(ix.Path); err == nil {
		// A corrupt index only loses track of folders; they age out.
		_ = json.Unmarshal(b, &m)
	}
	if m == nil {
		m = map[string]*taskFolder{}
	}
	if err := fn(m); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(ix.Path), ".task-files-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), ix.Path)
}

// read returns the index under the same lock as update, without writing
// it back.
func (ix *taskIndex) read() map[string]*taskFolder {
	m := map[string]*taskFolder{}
	unlock, err := filelock.Lock(ix.Path + ".lock")
	if err != nil {
		return m
	}
	defer unlock()
	if b, err := os.ReadFile(ix.Path); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	if m == nil {
		m = map[string]*taskFolder{}
	}
	return m
}

// get returns a copy of a folder's entry.
func (ix *taskIndex) get(dir string) (taskFolder, bool) {
	if e := ix.read()[dir]; e != nil {
		return *e, true
	}
	return taskFolder{}, false
}

// newTaskFiles opens (or makes) a task's files folder, <scratch>/task-<id8>/
// files, mode 0700, and locks it like a run's folder. The runner makes it
// through a handle on scratch, so a name the agent swapped for a symlink
// can't lead it out of scratch, and writes in it only through root.
func newTaskFiles(scratch string, ix *taskIndex, task, agent, room string, c *client.Client, fileMax, totalMax, taskMax int64) (*runFiles, error) {
	// One name per folder in the index, however scratch was spelled
	// (/var/folders and /private/var/folders on macOS).
	if real, err := filepath.EvalSymlinks(scratch); err == nil {
		scratch = real
	}
	sr, err := os.OpenRoot(scratch)
	if err != nil {
		return nil, err
	}
	defer sr.Close()
	parent := taskDirPrefix + idPrefix(task)
	sub := parent + "/files"
	dir := filepath.Join(scratch, parent, "files")
	key := filepath.Join(scratch, parent)
	var root *os.Root
	var unlock func()
	// Under the index's lock, so a sweep (this worker's or the other's,
	// 0040) can't remove the folder between making and locking it.
	err = ix.update(func(m map[string]*taskFolder) error {
		for _, p := range []string{parent, sub} {
			if fi, err := sr.Lstat(p); err == nil && !fi.IsDir() {
				// Not ours (an agent's file or symlink): remove the name only.
				_ = sr.Remove(p)
			}
			if err := sr.Mkdir(p, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			if err := sr.Chmod(p, 0o700); err != nil {
				return err
			}
		}
		u, ok, err := filelock.TryLockDir(dir)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("the task's files folder is in use by another run")
		}
		r, err := sr.OpenRoot(sub)
		if err != nil {
			u()
			return err
		}
		root, unlock = r, u
		e := m[key]
		if e != nil && e.TaskID != task {
			// Another task with the same id prefix had this folder: its
			// files are not this task's.
			for _, n := range dirNames(r) {
				_ = r.RemoveAll(n)
			}
		}
		if e == nil || e.TaskID != task {
			e = &taskFolder{TaskID: task}
			m[key] = e
		}
		e.AgentID, e.RoomID, e.LastUsed = agent, room, time.Now().UTC()
		return nil
	})
	if err != nil {
		if root != nil {
			root.Close()
			unlock()
		}
		return nil, err
	}
	if fileMax <= 0 {
		fileMax = DefaultFileLimit
	}
	if totalMax <= 0 {
		totalMax = DefaultFilesLimit
	}
	if taskMax <= 0 {
		taskMax = DefaultTaskFilesLimit
	}
	return &runFiles{Dir: dir, root: root, unlock: unlock, c: c, fileMax: fileMax, totalMax: totalMax,
		task: &taskState{ix: ix, key: key, max: taskMax}}, nil
}

// taskState is what a task folder's runFiles has besides a run's.
type taskState struct {
	ix  *taskIndex
	key string // the task-<id8> folder
	max int64
	// keep are the names never evicted in this run: the trigger's files.
	keep map[string]bool
}

// reuse returns the file already in the folder for an asset (the same id,
// variant and, for an original, size), or nil. f.mu is held.
func (f *runFiles) reuse(a client.Asset, variant string) *Saved {
	if f.task == nil {
		return nil
	}
	e, ok := f.task.ix.get(f.task.key)
	if !ok {
		return nil
	}
	for _, tf := range e.Files {
		if tf.AssetID != a.ID || tf.Variant != variant {
			continue
		}
		if variant == "" && (a.Size <= 0 || tf.Size != a.Size) {
			continue
		}
		fi, err := f.root.Lstat(tf.Name)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() != tf.Size {
			continue
		}
		return &Saved{Path: filepath.Join(f.Dir, tf.Name), AssetID: a.ID, Filename: a.Filename, ContentType: a.ContentType, Size: tf.Size, Variant: variant}
	}
	return nil
}

// recorded notes a saved file in the index and keeps the folder under its
// cap. f.mu is held.
func (f *runFiles) recorded(s *Saved) {
	if f.task == nil {
		return
	}
	name := filepath.Base(s.Path)
	_ = f.task.ix.update(func(m map[string]*taskFolder) error {
		e := m[f.task.key]
		if e == nil {
			return nil
		}
		e.Files = slices.DeleteFunc(e.Files, func(tf taskFile) bool { return tf.Name == name })
		e.Files = append(e.Files, taskFile{AssetID: s.AssetID, Variant: s.Variant, Name: name, Size: s.Size, Added: time.Now().UTC()})
		return nil
	})
	f.evict(name)
}

// evict removes the oldest files (by modification time) until the folder
// is within its cap, never the trigger's files nor just, the file just
// saved. Files the agent put there count too. f.mu is held.
func (f *runFiles) evict(just string) {
	if f.task == nil {
		return
	}
	type ent struct {
		name string
		size int64
		mod  time.Time
	}
	var es []ent
	var total int64
	for _, de := range f.list() {
		fi, err := f.root.Lstat(de)
		if err != nil {
			continue
		}
		n := fi.Size()
		if fi.IsDir() {
			n = f.dirSize(de)
		}
		es = append(es, ent{de, n, fi.ModTime()})
		total += n
	}
	if total <= f.task.max {
		return
	}
	sort.Slice(es, func(i, j int) bool { return es[i].mod.Before(es[j].mod) })
	var gone []string
	for _, e := range es {
		if total <= f.task.max {
			break
		}
		if e.name == just || f.task.keep[e.name] || strings.HasPrefix(e.name, ".download-") {
			continue
		}
		if f.root.RemoveAll(e.name) == nil {
			total -= e.size
			gone = append(gone, e.name)
		}
	}
	if len(gone) > 0 {
		f.forget(gone...)
	}
}

// forget drops files from the folder's index entry.
func (f *runFiles) forget(names ...string) {
	_ = f.task.ix.update(func(m map[string]*taskFolder) error {
		if e := m[f.task.key]; e != nil {
			e.Files = slices.DeleteFunc(e.Files, func(tf taskFile) bool { return slices.Contains(names, tf.Name) })
		}
		return nil
	})
}

// list names what is in the folder.
func (f *runFiles) list() []string { return dirNames(f.root) }

// dirNames names what is in a root's top folder, sorted.
func dirNames(root *os.Root) []string {
	d, err := root.Open(".")
	if err != nil {
		return nil
	}
	defer d.Close()
	ns, _ := d.Readdirnames(-1)
	sort.Strings(ns)
	return ns
}

// dirSize adds up the regular files under a directory of the folder.
func (f *runFiles) dirSize(name string) int64 {
	var n int64
	_ = fs.WalkDir(f.root.FS(), name, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// Existing lists the files already in a task's folder when the run starts,
// with the asset each came from when the runner saved it.
func (f *runFiles) Existing() []KeptFile {
	if f == nil || f.task == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	e, _ := f.task.ix.get(f.task.key)
	var out []KeptFile
	for _, n := range f.list() {
		if strings.HasPrefix(n, ".download-") {
			continue
		}
		fi, err := f.root.Lstat(n)
		if err != nil || !(fi.Mode().IsRegular() || fi.IsDir()) {
			continue
		}
		k := KeptFile{Path: filepath.Join(f.Dir, n), Size: fi.Size()}
		if fi.IsDir() {
			k.Size = f.dirSize(n)
		}
		for _, tf := range e.Files {
			if tf.Name == n {
				k.AssetID = tf.AssetID
			}
		}
		out = append(out, k)
	}
	return out
}

// KeptFile is a file a task's folder held when the run started.
type KeptFile struct {
	Path    string
	AssetID string
	Size    int64
}

// Clear empties a task's folder: its CLI session was dropped, so nothing
// remembers the files (0037 profile switch, session limits).
func (f *runFiles) Clear() {
	if f == nil || f.task == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.list() {
		_ = f.root.RemoveAll(n)
	}
	_ = f.task.ix.update(func(m map[string]*taskFolder) error {
		if e := m[f.task.key]; e != nil {
			e.Files = nil
		}
		return nil
	})
}

// removeTaskFolder deletes a task's folder unless a run holds it, and
// drops it from the index. It reports whether the folder is gone.
func removeTaskFolder(ix *taskIndex, key string) bool {
	gone := false
	// Under the index's lock, like newTaskFiles.
	_ = ix.update(func(m map[string]*taskFolder) error {
		files := filepath.Join(key, "files")
		if fi, err := os.Lstat(files); err == nil && fi.IsDir() {
			unlock, ok, err := filelock.TryLockDir(files)
			if err != nil || !ok {
				return nil
			}
			defer unlock()
		}
		// RemoveAll never follows symlinks: if the agent put one where the
		// folder was, only the link goes.
		if err := os.RemoveAll(key); err != nil {
			return nil
		}
		delete(m, key)
		gone = true
		return nil
	})
	return gone
}

// remoteTask is a task as Agora reports it to the runner.
type remoteTask struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	RoomID string `json:"room_id"`
	TeamID string `json:"team_id"`
}

// taskStates asks Agora where tasks stand (POST /api/v1/runner/tasks/state).
// A task missing from the answer is gone, or its agent left its team.
func (r *Runner) taskStates(ctx context.Context, es []taskFolder) (map[string]remoteTask, error) {
	out := map[string]remoteTask{}
	for len(es) > 0 {
		n := min(len(es), 200)
		var in []map[string]string
		for _, e := range es[:n] {
			in = append(in, map[string]string{"id": e.TaskID, "agent": e.AgentID})
		}
		es = es[n:]
		var res struct {
			Tasks []remoteTask `json:"tasks"`
		}
		if _, err := r.Client.JSON(ctx, "POST", "/api/v1/runner/tasks/state", map[string]any{"tasks": in}, &res); err != nil {
			return nil, err
		}
		for _, t := range res.Tasks {
			out[t.ID] = t
		}
	}
	return out, nil
}

// taskFolderStale says why a folder should go, given Agora's answer, or "".
func taskFolderStale(e taskFolder, ts map[string]remoteTask) string {
	t, ok := ts[e.TaskID]
	switch {
	case !ok:
		return "the task is gone"
	case t.Status == "done" || t.Status == "cancelled":
		return "the task is " + t.Status
	case e.RoomID != "" && t.RoomID != "" && t.RoomID != e.RoomID:
		return "the task moved to another room"
	case e.TeamID != "" && t.TeamID != "" && t.TeamID != e.TeamID:
		return "the task moved to another team"
	}
	return ""
}

// taskIdx is the runner's index of task folders.
func (r *Runner) taskIdx() *taskIndex {
	return &taskIndex{Path: filepath.Join(r.Dir, "task-files.json")}
}

// afterTaskRun removes a task's folder when the run left the task done,
// cancelled or moved (the agent often finishes it in its last run). It is
// called once the run is finished in Agora, so it also sees what the server
// did when the run ended (0060).
func (r *Runner) afterTaskRun(ctx context.Context, run *Run, key string) {
	if key == "" {
		return
	}
	ix := r.taskIdx()
	e, ok := ix.get(key)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	ts, err := r.taskStates(ctx, []taskFolder{e})
	if err != nil {
		return // an older Agora, or offline: the sweep sees to it later
	}
	if why := taskFolderStale(e, ts); why != "" && removeTaskFolder(ix, key) {
		r.logf("run %s: removed the task's files folder (%s)", short(run.ID), why)
	}
}

// sweepTaskFiles removes the task folders whose task is finished, gone or
// moved, and those unused for TaskFilesIdle. A folder a live run holds is
// locked and stays. When Agora can't say (offline, or a version before
// 0053), only the idle ones go.
func (r *Runner) sweepTaskFiles(ctx context.Context) {
	ix := r.taskIdx()
	var keys []string
	var es []taskFolder
	for k, e := range ix.read() {
		keys = append(keys, k)
		es = append(es, *e)
	}
	if len(keys) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	ts, err := r.taskStates(cctx, es)
	cancel()
	n := 0
	for i, k := range keys {
		e := es[i]
		why := ""
		if time.Since(e.LastUsed) > TaskFilesIdle {
			why = "unused"
		} else if err == nil {
			why = taskFolderStale(e, ts)
		}
		if why == "" {
			continue
		}
		if _, statErr := os.Lstat(k); errors.Is(statErr, fs.ErrNotExist) {
			_ = ix.update(func(m map[string]*taskFolder) error { delete(m, k); return nil })
			continue
		}
		if removeTaskFolder(ix, k) {
			n++
		}
	}
	if n > 0 {
		r.logf("removed %d task files folder(s) of finished, moved or unused tasks", n)
	}
}

// sweepTaskFilesLoop sweeps at start and then every taskFilesSweepEvery.
func (r *Runner) sweepTaskFilesLoop(ctx context.Context) {
	t := time.NewTicker(taskFilesSweepEvery)
	defer t.Stop()
	for {
		r.sweepTaskFiles(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// filesFor makes the run's files folder: a task's, kept between its runs,
// for a task run (0053), else a fresh one for this run (0041). When the
// task's folder can't be had (another run holds it), the run gets its own.
func (r *Runner) filesFor(run *Run, work string) (*runFiles, error) {
	c := r.runClient(run)
	if run.TaskID != "" && run.Agent.ID != "" {
		f, err := newTaskFiles(work, r.taskIdx(), run.TaskID, run.Agent.ID, run.Room.ID, c, r.FileLimit, r.FilesLimit, r.TaskFilesLimit)
		if err == nil {
			if run.Task != nil && run.Task.TeamID != "" {
				// Its team now, so a later move to another team is seen.
				_ = f.task.ix.update(func(m map[string]*taskFolder) error {
					if e := m[f.task.key]; e != nil {
						e.TeamID = run.Task.TeamID
					}
					return nil
				})
			}
			return f, nil
		}
		r.logf("run %s: the task's files folder: %v; using one for this run", short(run.ID), err)
	}
	return newRunFiles(work, c, r.FileLimit, r.FilesLimit)
}
