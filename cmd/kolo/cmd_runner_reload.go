package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/config"
	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Klimax/update"
)

// runnerParent is `kolo runner` as launchd or systemd see it: a small,
// long-lived process that runs the runner's work in a worker process and,
// on SIGHUP (kolo runner reload), swaps in a new worker without stopping
// the runs of the old one.
func runnerParent(a *app, f *flags, o *runnerOpts) error {
	exe, err := update.Executable()
	if err != nil {
		return err
	}
	sdir, err := runner.StatusDir()
	if err != nil {
		return err
	}
	path := runner.StatusPath(sdir, os.Getpid())
	unlock, err := runner.HoldStatusLock(path)
	if err != nil {
		return fmt.Errorf("runner status file: %w", err)
	}
	defer func() {
		os.Remove(path + ".lock")
		unlock()
	}()
	logger := log.New(&termWriter{w: a.stderr}, "kolo runner: ", log.LstdFlags)
	argv := a.argv
	if argv == nil {
		argv = os.Args[1:]
	}
	profile := a.profile
	if *f.profile != "" {
		profile = *f.profile
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	// SIGUSR2 (kolo runner disconnect, 0088): drain every worker and wait,
	// idle, for the service manager to stop the parent; a second one stops
	// the workers at once.
	usr2 := make(chan os.Signal, 1)
	signal.Notify(usr2, syscall.SIGUSR2)
	defer signal.Stop(usr2)
	reload := make(chan struct{}, 1)
	stop := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-hup:
				select {
				case reload <- struct{}{}:
				default:
				}
			case <-usr2:
				select {
				case stop <- struct{}{}:
				default:
				}
			case <-a.ctx.Done():
				return
			}
		}
	}()
	logger.Printf("runner parent %d (kolo runner reload or SIGHUP swaps in a new worker without stopping runs)", os.Getpid())
	sup := &runner.Supervisor{
		// Each worker (the first, and each reload's) gets the folders saved
		// from the person's terminal on its PATH, read again every time (0066).
		Start: func() (runner.WorkerProc, error) {
			env := os.Environ()
			if dir, err := config.Dir(); err == nil {
				if extra := config.LoadShellPath(dir); len(extra) > 0 {
					env = config.WithPath(env, config.MergePath(os.Getenv("PATH"), extra))
				}
			}
			return runner.ExecWorker{
				Exe:    exe,
				Args:   argv,
				Env:    append(env, envRunnerWorker+"=1", envRunnerStatus+"="+path),
				Stdout: a.stdout,
				Stderr: a.stderr,
			}.Start()
		},
		Status:     runner.ParentStatus{Pid: os.Getpid(), Exe: exe, Name: strings.TrimSpace(*o.name), Profile: profile, Started: time.Now().UTC(), Stoppable: true},
		StatusPath: path,
		Stop:       stop,
		Logf:       logger.Printf,
	}
	err = sup.Run(a.ctx, reload)
	if a.ctx.Err() != nil {
		logger.Printf("shutting down")
		return nil
	}
	return err
}

// runnerParents lists the running runner parents, of one profile if f or
// the global flag names one. It is a variable for tests.
var runnerParents = func() ([]runner.ParentStatus, error) {
	sdir, err := runner.StatusDir()
	if err != nil {
		return nil, err
	}
	return runner.LiveParents(sdir)
}

// signalPid sends sig to a process; a variable for tests.
var signalPid = func(pid int, sig os.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(sig)
}

func profileParents(a *app, f *flags) ([]runner.ParentStatus, error) {
	ps, err := runnerParents()
	if err != nil {
		return nil, err
	}
	want := a.profile
	if *f.profile != "" {
		want = *f.profile
	}
	if want == "" {
		return ps, nil
	}
	return slices.DeleteFunc(ps, func(p runner.ParentStatus) bool { return p.Profile != want }), nil
}

const helpRunnerReload = `usage: kolo runner reload [--profile name] [--no-wait] [--wait 2m]

Reloads the running kolo runner (each one, or the profile's) without
stopping a run: the runner starts a new worker with the saved settings
(kolo config set) and the kolo on disk; once the new worker has reported to
Agora, the old one stops claiming, finishes its runs and exits. It waits
for the new worker to come up, unless --no-wait. Same as kill -HUP on the
runner's process.
`

func runnerReload(a *app, args []string) error {
	f := newFlags("runner reload")
	noWait := f.Bool("no-wait", false, "do not wait for the new worker")
	wait := f.String("wait", "2m", "how long to wait for the new worker")
	if pos, err := f.parse(args); err != nil {
		return subHelp(a, err, helpRunnerReload)
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	limit, err := parseTimeout(*wait)
	if err != nil {
		return usagef("--wait: %v", err)
	}
	ps, err := profileParents(a, f)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return fmt.Errorf("no kolo runner is running here to reload (a runner started by a kolo from before reload support needs a restart)")
	}
	since := time.Now().UTC()
	for _, p := range ps {
		if err := signalPid(p.Pid, syscall.SIGHUP); err != nil {
			return fmt.Errorf("reloading runner %d: %w", p.Pid, err)
		}
		a.printf("Reloading kolo runner %s(pid %d)\n", nameOf(p), p.Pid)
	}
	if *noWait {
		return nil
	}
	var failed []string
	for _, p := range ps {
		if err := waitReloaded(a, p.Pid, since, limit); err != nil {
			failed = append(failed, err.Error())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%s", strings.Join(failed, "; "))
	}
	return nil
}

func nameOf(p runner.ParentStatus) string {
	if p.Name != "" {
		return p.Name + " "
	}
	return ""
}

// waitReloaded waits for the parent's new worker (started after since) to
// be up, and says what the old one is doing.
func waitReloaded(a *app, pid int, since time.Time, limit time.Duration) error {
	sdir, err := runner.StatusDir()
	if err != nil {
		return err
	}
	path := runner.StatusPath(sdir, pid)
	deadline := time.Now().Add(limit)
	seen := 0 // pid of the new worker once it shows up
	for {
		st, err := runner.ReadStatus(path)
		if err != nil {
			return fmt.Errorf("runner %d stopped during the reload", pid)
		}
		var fresh *runner.WorkerStatus
		for i, w := range st.Workers {
			if !w.Started.Before(since) {
				fresh = &st.Workers[i]
			}
		}
		switch {
		case fresh != nil && fresh.State == runner.WorkerActive:
			a.printf("New worker %d is up (kolo %s, up to %d runs, %s).\n", fresh.Pid, fresh.Version, fresh.Concurrency, timesLine(fresh.WorkerInfo))
			for _, w := range st.Workers {
				if w.State == runner.WorkerDraining {
					a.printf("Old worker %d is draining: %d run(s) in progress finish there, then it exits.\n", w.Pid, len(w.Runs))
				}
			}
			return nil
		case fresh != nil:
			seen = fresh.Pid
		case seen != 0:
			return fmt.Errorf("the new worker %d of runner %d did not come up and the old one keeps running; see the runner's log", seen, pid)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("runner %d's new worker is not up after %s; see kolo runner status and the runner's log", pid, limit)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

const helpRunnerStatus = `usage: kolo runner status [--profile name] [--json]

Shows the kolo runners running on this computer: each parent process and
its workers (pid, state, kolo version, settings, runs in progress). During
a reload the old worker shows as draining until its runs finish.
`

func runnerStatus(a *app, args []string) error {
	f := newFlags("runner status")
	asJSON := f.Bool("json", false, "print JSON")
	if pos, err := f.parse(args); err != nil {
		return subHelp(a, err, helpRunnerStatus)
	} else if len(pos) > 0 {
		return usagef("unexpected argument %q", pos[0])
	}
	ps, err := profileParents(a, f)
	if err != nil {
		return err
	}
	if *asJSON {
		if ps == nil {
			ps = []runner.ParentStatus{}
		}
		b, _ := json.Marshal(map[string]any{"runners": ps})
		return a.printJSON(b)
	}
	if len(ps) == 0 {
		a.printf("No kolo runner is running here.\n")
		return nil
	}
	now := time.Now()
	for i, p := range ps {
		if i > 0 {
			a.printf("\n")
		}
		a.printf("kolo runner %s(pid %d", nameOf(p), p.Pid)
		if p.Profile != "" {
			a.printf(", profile %s", p.Profile)
		}
		a.printf(", up %s)\n  %s\n", now.Sub(p.Started).Round(time.Second), p.Exe)
		for _, w := range p.Workers {
			a.printf("  worker %d  %s  kolo %s, up to %d runs, %s", w.Pid, w.State, orDefault(w.Version, "?"), w.Concurrency, timesLine(w.WorkerInfo))
			if w.Settings != "" {
				a.printf(", %s", w.Settings)
			}
			if w.State == runner.WorkerDraining && w.DrainStarted != nil {
				if dt, err := time.ParseDuration(w.DrainTimeout); err == nil {
					a.printf("; runs still going in %s are stopped", time.Until(w.DrainStarted.Add(dt)).Round(time.Second))
				}
			}
			a.printf("\n")
			for _, r := range w.Runs {
				a.printf("    run %s  @%s in #%s, %s\n", shortID(r.ID), r.Agent, r.Room, now.Sub(r.Started).Round(time.Second))
			}
		}
	}
	return nil
}

// subHelp prints a subcommand's own help for --help.
func subHelp(a *app, err error, help string) error {
	if errors.Is(err, flag.ErrHelp) {
		a.printf("%s", help)
		return nil
	}
	return err
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// savedFlagsString shows saved runner flags as a command line.
func savedFlagsString(m map[string][]string) string {
	var parts []string
	for _, n := range slices.Sorted(maps.Keys(m)) {
		for _, v := range m[n] {
			if strings.ContainsAny(v, " \t\"'") || v == "" {
				v = strconv.Quote(v)
			}
			parts = append(parts, "--"+n+" "+v)
		}
	}
	return strings.Join(parts, " ")
}

// timesLine is a worker's budget, stall window and backstop (0064):
// "budget 1h, stall 15m, backstop 3h". A worker from before 0064 reports
// only its timeout.
func timesLine(w runner.WorkerInfo) string {
	if w.Budget == "" && w.Stall == "" {
		return "timeout " + orDefault(durText(w.Timeout), "?")
	}
	return "budget " + orDefault(durText(w.Budget), "?") + ", stall " + orDefault(durText(w.Stall), "?") + ", backstop " + orDefault(durText(w.Timeout), "?")
}

// durText shows a duration string without zero units: 1h0m0s is 1h.
func durText(s string) string {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return s
	}
	out := d.String()
	if strings.HasSuffix(out, "m0s") {
		out = strings.TrimSuffix(out, "0s")
	}
	if strings.HasSuffix(out, "h0m") {
		out = strings.TrimSuffix(out, "0m")
	}
	return out
}
