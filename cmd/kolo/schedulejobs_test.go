package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
	"github.com/Kolonnade/Klimax/schedjobs"
)

// testdata/schedules holds the job files kolo wrote before it used Klimax
// (0199): launchd's as if on a Mac in Los Angeles on 2026-11-30, and
// systemd's. The first job was written with --profile work, the second
// without a profile.
var oldSchedules = []struct {
	profile string
	s       runnerSchedule
}{
	{"work", runnerSchedule{ID: "0b6c2f7e-1d2a-4c3b-9e8f-112233445566", Agent: "helper", Room: "status", Name: "R&D morning",
		Times: []string{"07:15", "15:30"}, Days: "mon-fri", TZ: "America/Los_Angeles"}},
	{"", runnerSchedule{ID: "1c7d3f8e-2e3b-4d5c-8f9a-223344556677", Agent: "helper", Room: "status", Name: `It's "late" -- 100%`,
		Times: []string{"01:00"}, Days: "daily", TZ: "Asia/Tokyo"}},
}

func testInstaller(t *testing.T, goos, home, profile string) (*schedjobs.Installer, *[]string) {
	t.Helper()
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	in := scheduleInstaller(home, "/opt/homebrew/bin/kolo", profile)
	in.GOOS, in.Local = goos, la
	in.Now = func() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, la) }
	in.Run = func(_ context.Context, name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	return in, &calls
}

// asKlimax is an old job file with the differences Klimax makes: launchd
// comments don't escape quotes, and the timer's comment is worded
// differently.
func asKlimax(old string) string {
	head, rest, ok := strings.Cut(old, "-->")
	if ok {
		old = strings.NewReplacer("&#39;", "'", "&#34;", `"`).Replace(head) + "-->" + rest
	}
	return strings.Replace(old, "# A missed slot is not run late (0126).", "# A missed time is not run late.", 1)
}

func TestScheduleFilesMatchInstalledOnes(t *testing.T) {
	seen := 0
	for _, goos := range []string{"darwin", "linux"} {
		for _, o := range oldSchedules {
			in, _ := testInstaller(t, goos, "/Users/me", o.profile)
			files, err := in.Render(o.s.job())
			if err != nil {
				t.Fatal(err)
			}
			for name, got := range files {
				old, err := os.ReadFile(filepath.Join("testdata", "schedules", name))
				if err != nil {
					t.Fatal(err)
				}
				if want := asKlimax(string(old)); got != want {
					t.Errorf("%s: got\n%s\nwant\n%s", name, got, want)
				}
				seen++
			}
		}
	}
	if ents, err := os.ReadDir(filepath.Join("testdata", "schedules")); err != nil || len(ents) != seen {
		t.Errorf("compared %d files of %d (%v)", seen, len(ents), err)
	}
}

// The first sync after the upgrade leaves a Mac's jobs alone and restarts
// each systemd timer once; the second does nothing. A schedule deleted in
// Agora is removed, and no job is installed a second time under another name.
func TestScheduleSyncAdoptsInstalledJobs(t *testing.T) {
	s := oldSchedules[0].s
	for goos, want := range map[string][]string{
		"darwin": nil,
		"linux":  {"systemctl --user daemon-reload", "systemctl --user restart kolo-schedule-" + s.ID + ".timer"},
	} {
		home := t.TempDir()
		in, calls := testInstaller(t, goos, home, "work")
		if err := os.MkdirAll(in.Dir(), 0o755); err != nil {
			t.Fatal(err)
		}
		old, err := filepath.Glob(filepath.Join("testdata", "schedules", "*"+s.ID+"*"))
		if err != nil || len(old) != 3 {
			t.Fatal(old, err)
		}
		n := 0
		for _, p := range old {
			if strings.HasSuffix(p, ".plist") != (goos == "darwin") {
				continue
			}
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			b = []byte(strings.ReplaceAll(string(b), "/Users/me", home))
			if err := os.WriteFile(filepath.Join(in.Dir(), filepath.Base(p)), b, 0o644); err != nil {
				t.Fatal(err)
			}
			n++
		}
		for range 2 {
			ch, err := in.Sync(context.Background(), []schedjobs.Job{s.job()})
			if err != nil || !slices.Equal(*calls, want) {
				t.Errorf("%s: %+v %v, ran %q, want %q", goos, ch, err, *calls, want)
			}
			*calls, want = nil, nil
		}
		if ents, _ := os.ReadDir(in.Dir()); len(ents) != n {
			t.Errorf("%s: %d files, want %d", goos, len(ents), n)
		}
		if ch, err := in.Sync(context.Background(), nil); err != nil || len(ch) != 1 || ch[0].Action != "removed" || ch[0].Err != nil {
			t.Errorf("%s: remove: %+v %v", goos, ch, err)
		}
		if ents, _ := os.ReadDir(in.Dir()); len(ents) != 0 {
			t.Errorf("%s: files left: %v", goos, ents)
		}
	}
}

func TestScheduleIDs(t *testing.T) {
	in, _ := testInstaller(t, "darwin", t.TempDir(), "")
	for _, id := range []string{"../../evil", "report", "0B6C2F7E-1D2A-4C3B-9E8F-112233445566", "0b6c2f7e-1d2a-4c3b-9e8f-11223344556g", "0b6c2f7e-1d2a-4c3b-9e8f-112233445566\n", ""} {
		s := oldSchedules[0].s
		s.ID = id
		if ch, err := in.Sync(context.Background(), []schedjobs.Job{s.job()}); err != nil || len(ch) != 1 || ch[0].Err == nil {
			t.Errorf("%q: %+v %v", id, ch, err)
		}
		if err := in.Remove(context.Background(), id); err == nil {
			t.Errorf("%q removed", id)
		}
	}
	if ents, _ := os.ReadDir(in.Dir()); len(ents) != 0 {
		t.Errorf("wrote %v", ents)
	}
}

// Without kolo's own path, jobs can be listed and removed but not
// installed, and the error says what to do.
func TestScheduleInstallerWithoutExe(t *testing.T) {
	in := scheduleInstaller(t.TempDir(), "", "work")
	in.GOOS = "linux"
	in.Run = func(context.Context, string, ...string) error { return nil }
	if ids, err := in.Installed(); err != nil || len(ids) != 0 {
		t.Errorf("%v %v", ids, err)
	}
	if err := in.Remove(context.Background(), oldSchedules[0].s.ID); err != nil {
		t.Error(err)
	}
	if _, _, err := syncJobs(context.Background(), &client.Client{}, in); err == nil || !strings.Contains(err.Error(), "on the PATH") {
		t.Errorf("sync: %v", err)
	}
	if exe := stableExe(); !filepath.IsAbs(exe) {
		t.Errorf("stableExe %q", exe)
	}
}
