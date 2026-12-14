package runner_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Agora/internal/kolo/runner/runtime"
)

// e2eTart stands in for tart, tart-lease and tart-golden behind the
// gateway: a lease per acquire, clones by name.
type e2eTart struct {
	mu     sync.Mutex
	calls  []string
	leases int
	vms    map[string]bool
}

func (f *e2eTart) run(_ context.Context, argv []string, _ io.Reader, out, _ io.Writer) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(argv, " "))
	switch {
	case argv[0] == "tart-lease" && argv[1] == "acquire":
		f.leases++
		fmt.Fprintf(out, "lease-%d\n", f.leases)
	case argv[0] == "tart-golden" && argv[1] == "path":
		io.WriteString(out, "uitest-golden\n")
	case argv[0] == "tart" && argv[1] == "clone":
		f.vms[argv[3]] = true
	case argv[0] == "tart" && argv[1] == "delete":
		delete(f.vms, argv[2])
	case argv[0] == "tart" && argv[1] == "list":
		io.WriteString(out, "Source Name          State\nlocal  uitest-golden stopped\n")
		for vm := range f.vms {
			fmt.Fprintf(out, "local  %s stopped\n", vm)
		}
	}
	return 0
}

func (f *e2eTart) ran(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, s) {
			return true
		}
	}
	return false
}

func (f *e2eTart) waitFor(t *testing.T, s string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f.ran(s) {
		if time.Now().After(deadline) {
			f.mu.Lock()
			defer f.mu.Unlock()
			t.Fatalf("the gateway never ran %q; it ran %q", s, f.calls)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// grantTart grants tart to elliot in r's grants file (kolo runner grant
// tart).
func grantTart(t *testing.T, r *runner.Runner) {
	t.Helper()
	cfg := t.TempDir()
	g := &runner.Grants{}
	if err := g.Grant("tart", []string{"elliot"}, nil, "tart"); err != nil {
		t.Fatal(err)
	}
	if err := g.Save(runner.GrantsPath(cfg)); err != nil {
		t.Fatal(err)
	}
	if err := (&runner.UserTools{Tools: []runner.UserTool{{Name: "tart", Gateway: "tart"}}}).Save(runner.UserToolsPath(cfg)); err != nil {
		t.Fatal(err)
	}
	r.GrantsPath, r.ToolsPath = runner.GrantsPath(cfg), runner.UserToolsPath(cfg)
}

// TestLiveTartGateway (0187): a coder granted Tart runs live. Its process
// gets a VM gateway whose address lasts as long as the process; each turn
// binds it to that turn's run (lease, own clones), between turns it
// refuses, and a turn's VMs and lease are released at its end.
func TestLiveTartGateway(t *testing.T) {
	vm := &e2eTart{vms: map[string]bool{}}
	s := newLiveSetup(t, runtime.Fake, func(r *runner.Runner) {
		grantTart(t, r)
		runner.SetVMExecForTest(r, vm.run)
	})

	fin1 := s.runOne(t, coderRun("run-t1", "assignment", taskA, "**Task:** #0001 UI tests\n"+
		"kolo-fake: run printenv KOLO_VM_GATE\n"+
		"kolo-fake: run tart-lease acquire --label ui\n"+
		"kolo-fake: run tart clone uitest-golden play-1\n"+
		"kolo-fake: run tart list\n"+
		"kolo-fake: pid"))
	if fin1["status"] != "done" {
		t.Fatalf("run 1: %v\n%s", fin1, s.log())
	}
	body1, pid1, turn1 := s.lastReply(t)
	for _, want := range []string{"run[tart-lease acquire --label ui] exit 0:", "\nlease-1\n", "run[tart clone uitest-golden play-1] exit 0", "local  play-1 stopped"} {
		if !strings.Contains(body1, want) {
			t.Errorf("run 1's reply lacks %q: %q", want, body1)
		}
	}
	if pid1 == "" || turn1 != "1" {
		t.Fatalf("run 1 was not a live turn: %q", body1)
	}
	if strings.Contains(s.log(), "one-shot, not live") || !strings.Contains(s.log(), "run run-t1: live runtime") {
		t.Errorf("run 1 should be live:\n%s", s.log())
	}
	if !vm.ran("tart-lease acquire --label agora-elliot-ui --pid ") {
		t.Errorf("the lease was not taken for @elliot: %q", vm.calls)
	}
	// The turn ended: its clone is deleted and its lease released.
	vm.waitFor(t, "tart delete play-1")
	vm.waitFor(t, "tart-lease release --id lease-1")

	// Between turns the gateway is there, at the same address, and refuses.
	gate, bound, bin := runner.LiveVMGate(s.r, "ag1", "queue:r1")
	if gate == "" || bound != "" {
		t.Fatalf("between turns: gateway %q bound to %q", gate, bound)
	}
	if !strings.Contains(body1, "run[printenv KOLO_VM_GATE] exit 0: "+gate) {
		t.Errorf("the process's KOLO_VM_GATE is not its gateway's (%q): %q", gate, body1)
	}
	t.Setenv(runner.VMGateEnv, gate)
	var out, errw bytes.Buffer
	if code := runner.VMGateClient("tart", []string{"list"}, nil, &out, &errw); code == 0 || !strings.Contains(errw.String(), "refused between turns") {
		t.Errorf("a call between turns: exit %d %q", code, errw.String())
	}

	// Turn 2, in the same process, is bound to run 2: run 1's clone is
	// not its own, and it needs its own lease.
	fin2 := s.runOne(t, coderRun("run-t2", "status", taskA, "**Status → changes_requested**\n"+
		"kolo-fake: run printenv KOLO_VM_GATE\n"+
		"kolo-fake: run tart exec play-1 true\n"+
		"kolo-fake: run tart clone uitest-golden play-2\n"+
		"kolo-fake: run tart-lease acquire --label ui\n"+
		"kolo-fake: run tart clone uitest-golden play-2\n"+
		"kolo-fake: run tart list\n"+
		"kolo-fake: pid"))
	if fin2["status"] != "done" {
		t.Fatalf("run 2: %v", fin2)
	}
	body2, pid2, turn2 := s.lastReply(t)
	if pid2 != pid1 || turn2 != "2" || runner.LiveStarts(s.r) != 1 {
		t.Fatalf("run 2: pid %s turn %s (%d starts), want pid %s turn 2", pid2, turn2, runner.LiveStarts(s.r), pid1)
	}
	for _, want := range []string{
		"run[printenv KOLO_VM_GATE] exit 0: " + gate,
		`run[tart exec play-1 true] exit 2: kolo: tart exec: "play-1" is not a clone this run made`,
		"run[tart clone uitest-golden play-2] exit 2: kolo: tart clone: take your turn first",
		"run[tart-lease acquire --label ui] exit 0:",
		"\nlease-2\n",
		"run[tart clone uitest-golden play-2] exit 0",
		"local  play-2 stopped",
	} {
		if !strings.Contains(body2, want) {
			t.Errorf("run 2's reply lacks %q: %q", want, body2)
		}
	}
	if strings.Contains(body2, "play-1") && strings.Contains(body2, "local  play-1") {
		t.Errorf("run 1's clone outlived its turn: %q", body2)
	}
	vm.waitFor(t, "tart delete play-2")
	vm.waitFor(t, "tart-lease release --id lease-2")

	// The process stops: its gateway closes and its commands go.
	s.stop()
	s.stop = func() {}
	if _, err := os.Stat(bin); !os.IsNotExist(err) {
		t.Errorf("the gateway's commands outlived the process: %v", err)
	}
	if len(vm.vms) != 0 {
		t.Errorf("clones left: %v", vm.vms)
	}
}

// TestLiveTartOneRunAtATime (0187): a coder granted Tart whose second
// task run arrives while its first runs gets one live process, the second
// run delivered into it, never a second process or CLI beside it.
func TestLiveTartOneRunAtATime(t *testing.T) {
	vm := &e2eTart{vms: map[string]bool{}}
	s := newLiveSetup(t, runtime.Fake, func(r *runner.Runner) {
		grantTart(t, r)
		runner.SetVMExecForTest(r, vm.run)
	})
	s.a.Queue(coderRun("run-q1", "assignment", taskA, "**Task:** count 1 to 60"))
	deadline := time.Now().Add(15 * time.Second)
	for !runner.LiveBusy(s.r, "ag1", "queue:r1") {
		if time.Now().After(deadline) {
			t.Fatalf("the first turn never started\n%s", s.log())
		}
		time.Sleep(10 * time.Millisecond)
	}
	for {
		if _, bound, _ := runner.LiveVMGate(s.r, "ag1", "queue:r1"); bound == "run-q1" {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("during run 1's turn the gateway is bound to %q", bound)
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.a.Queue(coderRun("run-q2", "assignment", taskB, "**Task:** #0002 kolo-fake: run tart-lease acquire\nkolo-fake: pid"))
	for range 2 {
		if fin := s.finish(t); fin["status"] != "done" {
			t.Errorf("a run failed: %v", fin)
		}
	}
	if n := runner.LiveStarts(s.r); n != 1 {
		t.Errorf("%d live processes started for one coder in one room, want 1", n)
	}
	var turn2 bool
	for _, p := range s.a.Posts() {
		b, _ := p["body"].(string)
		if strings.Contains(b, "turn=2") && strings.Contains(b, "run[tart-lease acquire] exit 0:") && strings.Contains(b, "\nlease-1\n") {
			turn2 = true
		}
	}
	if !turn2 {
		t.Errorf("run 2 was not turn 2 of the process with its own lease: %v", s.a.Posts())
	}
	if strings.Contains(s.log(), "one-shot, not live") {
		t.Errorf("a run fell back to one-shot:\n%s", s.log())
	}
}
