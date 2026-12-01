package schedjobs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const id = "0b6c2f7e-1d2a-4c3b-9e8f-112233445566"

func installer(t *testing.T, goos string) (*Installer, *[]string) {
	t.Helper()
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip(err)
	}
	var calls []string
	return &Installer{
		GOOS: goos, Home: t.TempDir(), Exe: "/opt/homebrew/bin/kolo", Args: []string{"--profile", "work"}, Path: "/opt/homebrew/bin:/usr/bin:/bin",
		Local: la, Now: func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, la) },
		Run: func(_ context.Context, name string, args ...string) error {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return nil
		},
	}, &calls
}

func TestCalendarSameZone(t *testing.T) {
	in, _ := installer(t, "darwin")
	cal, err := in.calendar(Job{ID: id, Times: []string{"07:15", "15:30"}, Days: "weekdays", TZ: "America/Los_Angeles"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cal) != 10 {
		t.Fatalf("got %d slots, want 10: %v", len(cal), cal)
	}
	if cal[0] != (slot{1, 7, 15}) || cal[1] != (slot{1, 15, 30}) || cal[9] != (slot{5, 15, 30}) {
		t.Errorf("got %v", cal)
	}
}

func TestCalendarOtherZone(t *testing.T) {
	in, _ := installer(t, "darwin")
	// 07:15 in New York is 04:15 in Los Angeles; Monday 01:00 in Tokyo is
	// Sunday 08:00 here.
	cal, err := in.calendar(Job{ID: id, Times: []string{"07:15"}, Days: "mon", TZ: "America/New_York"})
	if err != nil || len(cal) != 1 || cal[0] != (slot{1, 4, 15}) {
		t.Errorf("New York: %v %v", cal, err)
	}
	cal, err = in.calendar(Job{ID: id, Times: []string{"01:00"}, Days: "mon", TZ: "Asia/Tokyo"})
	if err != nil || len(cal) != 1 || cal[0] != (slot{0, 8, 0}) {
		t.Errorf("Tokyo: %v %v", cal, err)
	}
}

func TestOnCalendar(t *testing.T) {
	got, err := onCalendar(Job{Times: []string{"07:15", "15:30"}, Days: "mon-fri", TZ: "America/Los_Angeles"})
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != "Mon,Tue,Wed,Thu,Fri *-*-* 07:15:00 America/Los_Angeles" || len(got) != 2 {
		t.Errorf("got %q", got)
	}
	got, _ = onCalendar(Job{Times: []string{"07:15"}, Days: "daily", TZ: "UTC"})
	if got[0] != "*-*-* 07:15:00 UTC" {
		t.Errorf("daily: got %q", got)
	}
}

func TestSyncDarwin(t *testing.T) {
	in, calls := installer(t, "darwin")
	ctx := context.Background()
	j := Job{ID: id, Agent: "elliot", Room: "homelab", Name: "Morning report", Times: []string{"07:15"}, Days: "daily", TZ: "America/Los_Angeles"}
	ch, err := in.Sync(ctx, []Job{j})
	if err != nil || len(ch) != 1 || ch[0].Action != "installed" || ch[0].Err != nil {
		t.Fatalf("install: %+v %v", ch, err)
	}
	b, err := os.ReadFile(filepath.Join(in.Dir(), LabelPrefix+id+".plist"))
	if err != nil {
		t.Fatal(err)
	}
	p := string(b)
	for _, want := range []string{"<string>/opt/homebrew/bin/kolo</string>", "<string>--profile</string>", "<string>fire</string>", "<string>" + id + "</string>",
		"<key>PATH</key>", "<key>Weekday</key><integer>0</integer><key>Hour</key><integer>7</integer><key>Minute</key><integer>15</integer>", "schedule-" + id + ".log"} {
		if !strings.Contains(p, want) {
			t.Errorf("plist lacks %q:\n%s", want, p)
		}
	}
	if len(*calls) != 1 || !strings.HasPrefix((*calls)[0], "launchctl bootstrap gui/") {
		t.Errorf("calls %v", *calls)
	}
	// Unchanged: nothing happens.
	*calls = nil
	if ch, _ := in.Sync(ctx, []Job{j}); len(ch) != 0 || len(*calls) != 0 {
		t.Errorf("unchanged: %+v %v", ch, *calls)
	}
	// Changed: booted out, then bootstrapped.
	j.Times = []string{"07:30"}
	if ch, _ := in.Sync(ctx, []Job{j}); len(ch) != 1 || ch[0].Action != "updated" {
		t.Errorf("update: %+v", ch)
	}
	if len(*calls) != 2 || !strings.Contains((*calls)[0], "bootout") || !strings.Contains((*calls)[1], "bootstrap") {
		t.Errorf("update calls %v", *calls)
	}
	// Gone from Agora: removed.
	*calls = nil
	if ch, _ := in.Sync(ctx, nil); len(ch) != 1 || ch[0].Action != "removed" {
		t.Errorf("remove: %+v", ch)
	}
	if ids, _ := in.Installed(); len(ids) != 0 {
		t.Errorf("still installed: %v", ids)
	}
	// Not an id: never a file name.
	if ch, _ := in.Sync(ctx, []Job{{ID: "../../evil", Times: []string{"07:15"}, TZ: "UTC"}}); len(ch) != 0 {
		t.Errorf("bad id: %+v", ch)
	}
}

func TestSyncLinux(t *testing.T) {
	in, calls := installer(t, "linux")
	j := Job{ID: id, Agent: "darlene", Room: "daily-status", Name: "Afternoon", Times: []string{"15:30"}, Days: "weekdays", TZ: "America/Los_Angeles"}
	if ch, err := in.Sync(context.Background(), []Job{j}); err != nil || len(ch) != 1 || ch[0].Err != nil {
		t.Fatalf("%+v %v", ch, err)
	}
	timer, _ := os.ReadFile(filepath.Join(in.Dir(), UnitPrefix+id+".timer"))
	svc, _ := os.ReadFile(filepath.Join(in.Dir(), UnitPrefix+id+".service"))
	if !strings.Contains(string(timer), "OnCalendar=Mon,Tue,Wed,Thu,Fri *-*-* 15:30:00 America/Los_Angeles") || !strings.Contains(string(timer), "Persistent=false") {
		t.Errorf("timer:\n%s", timer)
	}
	if !strings.Contains(string(svc), "ExecStart=/opt/homebrew/bin/kolo --profile work schedule fire "+id) || !strings.Contains(string(svc), "Environment=PATH=") {
		t.Errorf("service:\n%s", svc)
	}
	if strings.Join(*calls, ";") != "systemctl --user daemon-reload;systemctl --user enable --now "+UnitPrefix+id+".timer" {
		t.Errorf("calls %v", *calls)
	}
}
