package runner

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Karyatid/cli"
	"github.com/Kolonnade/Karyatid/detect"
)

// TestHelperWorkerProcess is a worker process for TestExecWorkerReload: it
// does nothing unless that test starts it.
func TestHelperWorkerProcess(t *testing.T) {
	if os.Getenv("KOLO_TEST_WORKER_URL") == "" {
		t.Skip("helper process")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	bin := os.Getenv("KOLO_TEST_WORKER_BIN")
	r := &Runner{
		Client: client.New(os.Getenv("KOLO_TEST_WORKER_URL"), runnerKey), Name: "test", Hostname: "host",
		Dir: os.Getenv("KOLO_TEST_WORKER_DIR"), Version: os.Getenv("KOLO_TEST_WORKER_VERSION"),
		Detector: &detect.Detector{Bins: map[string]string{cli.Claude: bin}, Only: []string{cli.Claude}, Home: os.Getenv("KOLO_TEST_WORKER_DIR")},
		Environ:  []string{"HOME=" + os.Getenv("KOLO_TEST_WORKER_DIR"), "PATH=/usr/bin:/bin"},
		Timeout:  10 * time.Second, HeartbeatEvery: 50 * time.Millisecond, ClaimWait: 1,
		Logf: func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "worker %d: "+format+"\n", append([]any{os.Getpid()}, args...)...)
		},
	}
	events := os.NewFile(3, "events")
	l := &WorkerLink{In: os.Stdin, Out: events, StatusPath: os.Getenv("KOLO_TEST_WORKER_STATUS"), Pid: os.Getpid()}
	l.Attach(r, WorkerInfo{Version: r.Version, Concurrency: 3, Timeout: "10s", DrainTimeout: "10s"})
	if err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestExecWorkerReload runs real worker processes under a Supervisor: a
// reload while a run is in progress lets it finish on the old process,
// which then exits, while the new process takes the next run.
func TestExecWorkerReload(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	f := newFake(t)
	dir := t.TempDir()
	bins := t.TempDir()
	// The reply names the worker process (the CLI's parent).
	bin := script(t, bins, cli.Claude, `if [ "$1" = --version ]; then echo 1.0.0; exit 0; fi
sleep 1
echo "{\"type\":\"result\",\"is_error\":false,\"result\":\"pid $PPID\",\"session_id\":\"s\"}"`)
	status := filepath.Join(t.TempDir(), "1.json")
	version := 0
	sup := &Supervisor{
		Start: func() (WorkerProc, error) {
			version++
			return ExecWorker{
				Exe:  os.Args[0],
				Args: []string{"-test.run=^TestHelperWorkerProcess$", "-test.v"},
				Env: append(os.Environ(), "KOLO_TEST_WORKER_URL="+f.URL, "KOLO_TEST_WORKER_BIN="+bin, "KOLO_TEST_WORKER_DIR="+dir,
					"KOLO_TEST_WORKER_STATUS="+status, "KOLO_TEST_WORKER_VERSION=v"+strconv.Itoa(version)),
				Stdout: os.Stderr, Stderr: os.Stderr,
			}.Start()
		},
		StatusPath: status,
		Tick:       20 * time.Millisecond,
		Logf:       t.Logf,
	}
	reload := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sup.Run(ctx, reload) }()

	var first int
	waitFor(t, "the first worker", func() bool {
		st, err := ReadStatus(status)
		if err == nil && len(st.Workers) == 1 && st.Workers[0].State == WorkerActive {
			first = st.Workers[0].Pid
			return true
		}
		return false
	})
	f.queue(sampleRun())
	waitFor(t, "the run to start", func() bool {
		st, _ := ReadStatus(status)
		return len(st.Workers) == 1 && len(st.Workers[0].Runs) == 1
	})
	reload <- struct{}{}
	var second int
	waitFor(t, "the old worker to drain", func() bool {
		st, _ := ReadStatus(status)
		if len(st.Workers) == 2 && st.Workers[0].State == WorkerDraining && st.Workers[1].State == WorkerActive {
			second = st.Workers[1].Pid
			return true
		}
		return false
	})
	time.Sleep(200 * time.Millisecond)
	run2 := sampleRun()
	run2.ID, run2.Agent.ID = "run-2", "ag2"
	f.queue(run2)
	for range 2 {
		select {
		case fin := <-f.finished:
			if fin["status"] != "done" {
				t.Fatalf("finish %v", fin)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("runs did not finish")
		}
	}
	got := map[string]bool{}
	for _, p := range f.posts() {
		got[fmt.Sprint(p.Body["body"])] = true
	}
	if !got[fmt.Sprint("pid ", first)] || !got[fmt.Sprint("pid ", second)] {
		t.Errorf("replies %v: want one from the old worker %d and one from the new %d", got, first, second)
	}
	waitFor(t, "the old worker to exit", func() bool {
		st, _ := ReadStatus(status)
		return len(st.Workers) == 1 && st.Workers[0].Pid == second
	})
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the supervisor did not stop")
	}
}
