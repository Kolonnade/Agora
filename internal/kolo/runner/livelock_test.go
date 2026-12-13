package runner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestAgentLockPerRoom (0173): an agent runs one run at a time in a room,
// but its runs in different rooms run side by side.
func TestAgentLockPerRoom(t *testing.T) {
	s := newSetup(t, Claude, `log="$(dirname "$0")/spans.txt"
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
