package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// WorkerProc is a running worker, as the parent sees it.
type WorkerProc interface {
	Pid() int
	// Events delivers the worker's events and is closed when they end.
	Events() <-chan WorkerEvent
	// Done is closed when the worker has exited; Err is then its error.
	Done() <-chan struct{}
	Err() error
	// Drain asks the worker to stop claiming, finish its runs and exit.
	Drain() error
	// Signal sends sig: syscall.SIGTERM stops it as a stopped runner always
	// did (runs in progress end as failed), os.Kill kills it.
	Signal(sig os.Signal) error
}

// Supervisor is the runner's parent: the one process the service manager
// sees. It keeps one active worker, replaces it on reload, and lets the old
// one drain.
type Supervisor struct {
	// Start starts a worker with the current settings and kolo binary.
	Start func() (WorkerProc, error)
	// Status is written to StatusPath (if set) with Workers filled in.
	Status     ParentStatus
	StatusPath string
	// ReadyTimeout is how long a new worker has to report to the server
	// before the parent gives up on it and keeps the old one (default 5m).
	ReadyTimeout time.Duration
	// KillGrace is how long past its drain deadline a draining worker may
	// take to post what it stopped and exit before it is killed (default
	// 3m, as posting retries for up to 2m).
	KillGrace time.Duration
	// Tick is how often deadlines are checked (default 1s).
	Tick time.Duration
	Logf func(format string, args ...any)
	// Stop, when it delivers, asks the parent to stop working without
	// exiting (kolo runner disconnect, 0088): every worker drains (claims
	// nothing more, finishes its runs, exits) and no new one starts, not
	// even on reload. The parent then waits, idle, for the service manager
	// to stop it, so a KeepAlive or Restart=always service does not start
	// it again in the meantime. A second delivery stops the workers, and
	// their runs in progress, at once (SIGTERM).
	Stop <-chan struct{}
}

type supWorker struct {
	p       WorkerProc
	st      WorkerStatus
	readyBy time.Time // a new worker that must report by then
	killAt  time.Time // a draining worker
	killed  bool
}

type supMsg struct {
	w    *supWorker
	ev   WorkerEvent
	exit bool
}

func (s *Supervisor) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// Run starts a worker and supervises it until ctx ends, which stops every
// worker (SIGTERM) and returns nil once they have exited. Each value on
// reload starts a new worker; once it is up, the active one drains. Run
// returns an error when the active worker exits on its own, or when the
// first worker exits before it is up.
func (s *Supervisor) Run(ctx context.Context, reload <-chan struct{}) error {
	readyTimeout := orDur(s.ReadyTimeout, 5*time.Minute)
	killGrace := orDur(s.KillGrace, 3*time.Minute)
	tick := time.NewTicker(orDur(s.Tick, time.Second))
	defer tick.Stop()

	msgs := make(chan supMsg)
	stop := make(chan struct{})
	defer close(stop)
	var workers []*supWorker
	var active, pending *supWorker
	stopping := false
	again := false // a reload asked for while a worker was starting
	if s.StatusPath != "" {
		defer os.Remove(s.StatusPath)
	}
	write := func() {
		if s.StatusPath == "" {
			return
		}
		st := s.Status
		st.Workers = []WorkerStatus{}
		for _, w := range workers {
			st.Workers = append(st.Workers, w.st)
		}
		if err := WriteStatus(s.StatusPath, st); err != nil {
			s.logf("writing %s: %v", s.StatusPath, err)
		}
	}
	start := func() (*supWorker, error) {
		p, err := s.Start()
		if err != nil {
			return nil, err
		}
		w := &supWorker{p: p, st: WorkerStatus{Pid: p.Pid(), State: WorkerStarting, Started: time.Now().UTC(), Runs: []RunInfo{}}}
		workers = append(workers, w)
		go func() {
			for ev := range p.Events() {
				select {
				case msgs <- supMsg{w: w, ev: ev}:
				case <-stop:
					return
				}
			}
			select {
			case <-p.Done():
			case <-stop:
				return
			}
			select {
			case msgs <- supMsg{w: w, exit: true}:
			case <-stop:
			}
		}()
		write()
		return w, nil
	}
	remove := func(w *supWorker) {
		for i, x := range workers {
			if x == w {
				workers = append(workers[:i], workers[i+1:]...)
				break
			}
		}
	}
	// stopAll stops every worker and waits for them to exit.
	stopAll := func() {
		for _, w := range workers {
			w.st.State = WorkerStopping
			_ = w.p.Signal(syscall.SIGTERM)
		}
		write()
		for len(workers) > 0 {
			m := <-msgs
			if m.exit {
				remove(m.w)
				write()
			}
		}
	}

	swap := func() {
		s.logf("reload: starting a new worker with the saved settings and the kolo on disk")
		w, err := start()
		if err != nil {
			s.logf("reload: could not start a new worker: %v; worker %d keeps running", err, active.p.Pid())
			return
		}
		w.readyBy = time.Now().Add(readyTimeout)
		pending = w
		s.logf("reload: started worker %d", w.p.Pid())
	}

	w, err := start()
	if err != nil {
		return fmt.Errorf("starting the runner worker: %w", err)
	}
	pending = w
	s.logf("started worker %d", w.p.Pid())

	for {
		select {
		case <-ctx.Done():
			s.logf("stopping %d worker(s)", len(workers))
			stopAll()
			return nil

		case <-s.Stop:
			if stopping {
				// Asked again: stop the runs still going now.
				s.logf("stop: stopping %d worker(s) and their runs in progress now", len(workers))
				for _, w := range workers {
					if w.st.State != WorkerStopping {
						w.st.State = WorkerStopping
						_ = w.p.Signal(syscall.SIGTERM)
					}
				}
				write()
				continue
			}
			stopping = true
			s.Status.Stopping = true
			now := time.Now().UTC()
			s.logf("stop: %d worker(s) drain and exit; the runner then waits, idle, to be stopped", len(workers))
			for _, w := range workers {
				if w.st.State == WorkerDraining || w.st.State == WorkerStopping {
					continue
				}
				w.st.State = WorkerDraining
				w.st.DrainStarted = &now
				w.readyBy = time.Time{}
				dt, _ := time.ParseDuration(w.st.DrainTimeout)
				if dt <= 0 {
					dt = DefaultTimeout
				}
				w.killAt = time.Now().Add(dt + killGrace)
				if err := w.p.Drain(); err != nil {
					s.logf("telling worker %d to drain: %v", w.p.Pid(), err)
				}
			}
			active, pending = nil, nil
			write()

		case <-reload:
			if stopping {
				s.logf("reload: the runner is stopping; not starting a worker")
				continue
			}
			if pending != nil {
				// It may have read the settings before they were changed.
				s.logf("reload: worker %d is still starting; a new one follows it", pending.p.Pid())
				again = true
				continue
			}
			again = false
			swap()

		case now := <-tick.C:
			if again && pending == nil && active != nil && !stopping {
				again = false
				swap()
			}
			if pending != nil && active != nil && !pending.readyBy.IsZero() && now.After(pending.readyBy) {
				s.logf("reload: worker %d has not reported to the server after %s; stopping it, worker %d keeps running", pending.p.Pid(), readyTimeout, active.p.Pid())
				pending.st.State = WorkerStopping
				_ = pending.p.Signal(syscall.SIGTERM)
				pending = nil
				write()
			}
			for _, w := range workers {
				if w.st.State == WorkerDraining && !w.killed && now.After(w.killAt) {
					s.logf("old worker %d is still running past its drain deadline; killing it", w.p.Pid())
					_ = w.p.Signal(os.Kill)
					w.killed = true
				}
			}

		case m := <-msgs:
			w := m.w
			if m.exit {
				remove(w)
				err := w.p.Err()
				switch {
				case w == pending:
					pending = nil
					if active == nil {
						stopAll()
						return fmt.Errorf("the runner worker exited before it was up: %w", orErr(err))
					}
					s.logf("reload: worker %d exited before it was up (%v); worker %d keeps running", w.p.Pid(), orErr(err), active.p.Pid())
				case w == active:
					active = nil
					s.logf("worker %d exited (%v); stopping", w.p.Pid(), orErr(err))
					stopAll()
					return fmt.Errorf("the runner worker exited: %w", orErr(err))
				case w.st.State == WorkerDraining:
					s.logf("old worker %d exited after draining for %s", w.p.Pid(), time.Since(*w.st.DrainStarted).Round(time.Second))
					if stopping && len(workers) == 0 {
						s.logf("stop: every worker has exited; waiting to be stopped")
					}
				default:
					s.logf("worker %d exited", w.p.Pid())
				}
				write()
				continue
			}
			switch m.ev.Type {
			case "hello":
				if m.ev.Info != nil {
					w.st.WorkerInfo = *m.ev.Info
				}
			case "runs":
				w.st.Runs = append([]RunInfo{}, m.ev.Runs...)
			case "ready":
				if w != pending || stopping {
					break
				}
				pending = nil
				w.readyBy = time.Time{}
				w.st.State = WorkerActive
				old := active
				active = w
				if old == nil {
					s.logf("worker %d is up (kolo %s)", w.p.Pid(), w.st.Version)
					break
				}
				now := time.Now().UTC()
				old.st.State = WorkerDraining
				old.st.DrainStarted = &now
				dt, _ := time.ParseDuration(old.st.DrainTimeout)
				if dt <= 0 {
					dt = DefaultTimeout
				}
				old.killAt = time.Now().Add(dt + killGrace)
				s.logf("reload: new worker %d is up (kolo %s); old worker %d draining (%d run(s) in progress)", w.p.Pid(), w.st.Version, old.p.Pid(), len(old.st.Runs))
				if err := old.p.Drain(); err != nil {
					s.logf("telling worker %d to drain: %v", old.p.Pid(), err)
				}
			}
			write()
		}
	}
}

func orDur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func orErr(err error) error {
	if err == nil {
		return errors.New("exit status 0")
	}
	return err
}

// ExecWorker starts workers as processes: Exe with Args and Env, stdin a
// pipe for "drain", file descriptor 3 a pipe for events.
type ExecWorker struct {
	Exe            string
	Args           []string
	Env            []string
	Stdout, Stderr io.Writer
}

// Start starts one worker.
func (e ExecWorker) Start() (WorkerProc, error) {
	cmd := exec.Command(e.Exe, e.Args...)
	cmd.Env = e.Env
	cmd.Stdout, cmd.Stderr = e.Stdout, e.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	evR, evW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{evW}
	if err := cmd.Start(); err != nil {
		evR.Close()
		evW.Close()
		return nil, err
	}
	evW.Close()
	p := &execProc{cmd: cmd, in: in, events: make(chan WorkerEvent), done: make(chan struct{})}
	go func() {
		defer close(p.events)
		defer evR.Close()
		sc := bufio.NewScanner(evR)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var ev WorkerEvent
			if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Type != "" {
				p.events <- ev
			}
		}
	}()
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

type execProc struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	mu     sync.Mutex
	events chan WorkerEvent
	done   chan struct{}
	err    error
}

func (p *execProc) Pid() int                   { return p.cmd.Process.Pid }
func (p *execProc) Events() <-chan WorkerEvent { return p.events }
func (p *execProc) Done() <-chan struct{}      { return p.done }
func (p *execProc) Err() error                 { <-p.done; return p.err }
func (p *execProc) Signal(sig os.Signal) error { return p.cmd.Process.Signal(sig) }
func (p *execProc) Drain() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := io.WriteString(p.in, "drain\n")
	return err
}
