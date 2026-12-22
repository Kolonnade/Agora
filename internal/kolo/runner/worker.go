package runner

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Klimax/filelock"
)

// kolo runner is a small, long-lived parent (what launchd or systemd
// starts) and one or more workers it starts, each a `kolo runner` process
// doing the runner's work. On `kolo runner reload` (SIGHUP to the parent)
// the parent starts a new worker with the saved settings and the kolo on
// disk, and once the new one has reported to the server it tells the old
// one to drain: claim nothing more, finish its runs, exit.
//
// The parent talks to a worker over two pipes: it writes "drain" lines to
// the worker's stdin, and the worker writes JSON WorkerEvents to file
// descriptor 3. The parent keeps a status file (ParentStatus) under
// StatusDir, which `kolo runner status` and `reload` and `kolo update` read,
// and through which a new worker counts the old one's runs against its cap.

// Worker states in the status file.
const (
	WorkerStarting = "starting"
	WorkerActive   = "active"
	WorkerDraining = "draining"
	WorkerStopping = "stopping"
)

// RunInfo is a run in progress.
type RunInfo struct {
	ID      string    `json:"id"`
	Agent   string    `json:"agent"`
	Room    string    `json:"room"`
	Started time.Time `json:"started"`
}

// WorkerInfo is what a worker says about itself when it starts.
type WorkerInfo struct {
	Version     string `json:"version"`
	Concurrency int    `json:"concurrency"`
	// Timeout is the cost backstop; Budget what agents are told they
	// have; Stall how long a run may show no progress (0064).
	Timeout      string `json:"timeout"`
	DrainTimeout string `json:"drain_timeout"`
	Budget       string `json:"budget,omitempty"`
	Stall        string `json:"stall,omitempty"`
	// Settings summarises the rest (runtimes, workspace, sandbox).
	Settings string `json:"settings,omitempty"`
	// Flags are its kolo runner flags that differ from the defaults
	// (given or saved), with values; secret-looking values are not
	// included (0056).
	Flags map[string][]string `json:"flags,omitempty"`
}

// WorkerStatus is one worker in the parent's status file.
type WorkerStatus struct {
	Pid     int       `json:"pid"`
	State   string    `json:"state"`
	Started time.Time `json:"started"`
	// DrainStarted is when the parent told the worker to drain.
	DrainStarted *time.Time `json:"drain_started,omitempty"`
	WorkerInfo
	Runs []RunInfo `json:"runs"`
}

// ParentStatus is the status file a runner parent keeps.
type ParentStatus struct {
	Pid     int            `json:"pid"`
	Exe     string         `json:"exe"`
	Name    string         `json:"name,omitempty"`
	Profile string         `json:"profile,omitempty"`
	Started time.Time      `json:"started"`
	Workers []WorkerStatus `json:"workers"`
	// Stoppable: the parent drains and idles on SIGUSR2, and stops its
	// workers at once on a second one (kolo runner disconnect, 0088);
	// Stopping: it was asked to, so its workers are draining and no new
	// one starts.
	Stoppable bool `json:"stoppable,omitempty"`
	Stopping  bool `json:"stopping,omitempty"`
}

// WorkerEvent is a line a worker writes to its parent.
type WorkerEvent struct {
	// Type is "hello" (Info set), "ready" (the server took a heartbeat) or
	// "runs" (Runs is the runs in progress).
	Type string      `json:"type"`
	Info *WorkerInfo `json:"info,omitempty"`
	Runs []RunInfo   `json:"runs,omitempty"`
}

// StatusDir is where runner parents keep their status files, one per
// parent: ~/.local/share/agora-runner/.runner/<pid>.json (whatever --dir
// is, so kolo update and kolo runner reload find every runner).
func StatusDir() (string, error) {
	d, err := DefaultDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, ".runner"), nil
}

// StatusPath is the status file of the parent with this pid.
func StatusPath(dir string, pid int) string {
	return filepath.Join(dir, strconv.Itoa(pid)+".json")
}

// WriteStatus replaces the status file at path.
func WriteStatus(path string, st ParentStatus) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".status-*")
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
	return os.Rename(tmp.Name(), path)
}

// ReadStatus reads a status file.
func ReadStatus(path string) (ParentStatus, error) {
	var st ParentStatus
	b, err := os.ReadFile(path)
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(b, &st)
	return st, err
}

// HoldStatusLock locks <path>.lock for as long as the parent lives, which
// is how readers tell a live parent from a status file left behind by one
// that was killed (a pid alone could have been reused).
func HoldStatusLock(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return filelock.Lock(path + ".lock")
}

// LiveParents reads the status files in dir of the runner parents that are
// still running, oldest first, and removes those of parents that are gone.
func LiveParents(dir string) ([]ParentStatus, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ParentStatus
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".json") || strings.HasPrefix(n, ".") {
			continue
		}
		p := filepath.Join(dir, n)
		held, err := filelock.Held(p + ".lock")
		if err != nil {
			continue
		}
		if !held {
			os.Remove(p)
			os.Remove(p + ".lock")
			continue
		}
		st, err := ReadStatus(p)
		if err != nil || st.Pid <= 0 {
			continue
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out, nil
}

// WorkerLink is a worker's end of its parent's pipes.
type WorkerLink struct {
	// In carries "drain" lines from the parent. Its end (the parent is
	// gone) drains the worker too.
	In io.Reader
	// Out takes WorkerEvents, one JSON object per line.
	Out io.Writer
	// StatusPath is the parent's status file; Pid is this worker's.
	StatusPath string
	Pid        int

	mu sync.Mutex
}

func (l *WorkerLink) send(ev WorkerEvent) {
	b, err := json.Marshal(ev)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.Out.Write(append(b, '\n'))
}

// Attach wires r to the parent: it says hello with info, reports when the
// server took the first heartbeat and whenever the runs in progress change,
// drains when the parent says so, and counts the other workers' runs
// against the cap.
func (l *WorkerLink) Attach(r *Runner, info WorkerInfo) {
	drain := make(chan struct{})
	r.Drain = drain
	go func() {
		defer close(drain)
		sc := bufio.NewScanner(l.In)
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == "drain" {
				return
			}
		}
		r.logf("the runner's parent is gone; draining")
	}()
	r.OnReady = func() { l.send(WorkerEvent{Type: "ready"}) }
	r.OnRuns = func(runs []RunInfo) { l.send(WorkerEvent{Type: "runs", Runs: runs}) }
	if l.Pid != 0 {
		r.Pid = l.Pid
	}
	if l.StatusPath != "" {
		r.OtherRuns = func() int { return OtherRuns(l.StatusPath, l.Pid) }
		r.OtherWorkers = func() []HeartbeatWorker { return OtherWorkers(l.StatusPath, l.Pid) }
	}
	l.send(WorkerEvent{Type: "hello", Info: &info})
}

// OtherWorkers lists the workers in the status file at path other than
// pid, as the runner's heartbeat reports them (0038).
func OtherWorkers(path string, pid int) []HeartbeatWorker {
	st, err := ReadStatus(path)
	if err != nil {
		return nil
	}
	var out []HeartbeatWorker
	for _, w := range st.Workers {
		if w.Pid == pid || w.Pid <= 0 {
			continue
		}
		hw := HeartbeatWorker{Pid: w.Pid, Version: w.Version, State: w.State, Concurrency: w.Concurrency, DrainStarted: w.DrainStarted, Runs: []string{}}
		switch hw.State {
		case WorkerStarting, WorkerActive, WorkerDraining, WorkerStopping:
		default:
			hw.State = WorkerActive
		}
		if hw.Concurrency < 0 {
			hw.Concurrency = 0
		}
		for _, ri := range w.Runs {
			hw.Runs = append(hw.Runs, ri.ID)
		}
		out = append(out, hw)
	}
	return out
}

// OtherRuns counts the runs in progress of the workers in the status file
// at path other than pid.
func OtherRuns(path string, pid int) int {
	st, err := ReadStatus(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, w := range st.Workers {
		if w.Pid != pid {
			n += len(w.Runs)
		}
	}
	return n
}
