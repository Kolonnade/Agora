package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Kolonnade/Karyatid/cli"
)

// TestAgentLockPerRoom (0173): an agent runs one run at a time in a room,
// but its runs in different rooms run side by side.
func TestAgentLockPerRoom(t *testing.T) {
	s := newSetup(t, cli.Claude, `log="$(dirname "$0")/spans.txt"
room=$(basename "$PWD")
echo "start $room $(perl -MTime::HiRes=time -e 'printf "%d", time*1000')" >> "$log"
sleep 0.6
echo "end $room $(perl -MTime::HiRes=time -e 'printf "%d", time*1000')" >> "$log"
echo '{"type":"result","is_error":false,"result":"ok","session_id":"s-'$room'"}'`)
	s.r.Concurrency = 3
	mk := func(id, roomID, slug string) *Run {
		run := sampleRun()
		run.ID = id
		run.Room.ID, run.Room.Slug = roomID, slug
		return run
	}
	s.f.mu.Lock()
	s.f.runs = append(s.f.runs, mk("run-1", "r1", "studio"), mk("run-2", "r1", "studio"), mk("run-3", "r2", "garden"))
	s.f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	for range 3 {
		select {
		case fin := <-s.f.finished:
			if fin["status"] != "done" {
				t.Errorf("finish %v", fin)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("runs never finished")
		}
	}
	cancel()
	<-done

	raw, _ := os.ReadFile(filepath.Join(s.bin, "spans.txt"))
	type span struct{ start, end int64 }
	spans := map[string][]span{}
	open := map[string][]int64{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		at, _ := strconv.ParseInt(f[2], 10, 64)
		if f[0] == "start" {
			open[f[1]] = append(open[f[1]], at)
		} else {
			spans[f[1]] = append(spans[f[1]], span{open[f[1]][0], at})
			open[f[1]] = open[f[1]][1:]
		}
	}
	st, gd := spans["studio"], spans["garden"]
	if len(st) != 2 || len(gd) != 1 {
		t.Fatalf("spans %v\n%s", spans, raw)
	}
	if st[1].start < st[0].end {
		t.Errorf("two runs of @elliot in #studio overlapped: %v", st)
	}
	if !(gd[0].start < st[0].end && st[0].start < gd[0].end) && !(gd[0].start < st[1].end && st[1].start < gd[0].end) {
		t.Errorf("@elliot's run in #garden waited for #studio's: studio %v garden %v", st, gd)
	}
}

// noLive is a live host manager with no adapters.
type noLive struct{}

func (noLive) Supports(string) bool { return false }
func (noLive) Open(context.Context, LiveSpec) (LiveHost, error) {
	return nil, errors.New("no live runtimes here")
}

// TestOneShotFallbackLogged (0187): with live runtimes on, a coder's run
// that stays one-shot says so and why, the runner's start-up log names
// the agents that can't run live, and its claims name the agent in
// one_shot, so Agora keeps that coder to one run per room instead of
// handing out a second for a live delivery kolo can't make.
func TestOneShotFallbackLogged(t *testing.T) {
	s := newSetup(t, cli.Claude, `echo '{"type":"result","is_error":false,"result":"ok","session_id":"s1"}'`)
	var mu sync.Mutex
	var logs strings.Builder
	s.r.Logf = func(f string, a ...any) { mu.Lock(); fmt.Fprintf(&logs, f+"\n", a...); mu.Unlock() }
	s.r.LiveRuntimes, s.r.Live = true, noLive{}
	run := sampleRun()
	me := "elliot"
	run.TaskID = "a1b2c3d4-0000-4000-8000-000000000001"
	run.Task = &TaskInfo{ID: run.TaskID, Title: "#0001 A", Status: "claimed", Team: "core", Room: "studio", Assignee: &me}
	run.Reason = "assignment"
	s.f.mu.Lock()
	s.f.runs = append(s.f.runs, run)
	s.f.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.r.Run(ctx) }()
	select {
	case <-s.f.finished:
	case <-time.After(20 * time.Second):
		t.Fatal("the run never finished")
	}
	// The next claim names the agent.
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.f.mu.Lock()
		last := s.f.claimBodies[len(s.f.claimBodies)-1]
		s.f.mu.Unlock()
		if ids, _ := last["one_shot"].([]any); len(ids) == 1 && ids[0] == "ag1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no claim named ag1 in one_shot: %v", last)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	out := logs.String()
	mu.Unlock()
	for _, want := range []string{
		"run run-1: one-shot, not live: kolo has no live adapter for claude",
		"live runtimes: these agents can't run live, so their coder and reviewer runs are one-shot: @elliot: kolo has no live adapter for claude",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}
