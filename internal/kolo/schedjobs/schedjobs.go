// Package schedjobs installs Agora schedules (0126) as native OS jobs:
// a launchd LaunchAgent on macOS, a systemd user timer on Linux. Each job
// runs `kolo schedule fire <id>` at the schedule's times; the Agora server
// decides whether this runner runs the slot.
package schedjobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Job is one schedule as the runner installs it.
type Job struct {
	ID    string   `json:"id"`
	Agent string   `json:"agent"`
	Room  string   `json:"room"`
	Name  string   `json:"name"`
	Times []string `json:"times"` // "HH:MM", local to TZ
	Days  string   `json:"days"`  // daily, weekdays, weekends, mon-fri, mon,wed,fri…
	TZ    string   `json:"tz"`
}

// LabelPrefix starts every schedule job's launchd label; UnitPrefix every
// systemd unit's name.
const (
	LabelPrefix = "dev.kolonnade.kolo.schedule."
	UnitPrefix  = "kolo-schedule-"
)

// Installer writes and loads the jobs. Its fields default to the real
// system; tests set them.
type Installer struct {
	// GOOS is runtime.GOOS unless set.
	GOOS string
	// Home is the user's home directory.
	Home string
	// Exe is the kolo binary the jobs run: a path that stays the same
	// across upgrades (Homebrew's bin symlink, not its Cellar path).
	Exe string
	// Args go before "schedule fire <id>" (--profile NAME).
	Args []string
	// Path is the PATH the jobs get: launchd and systemd start jobs with a
	// minimal one.
	Path string
	// Local is the machine's time zone (time.Local unless set).
	Local *time.Location
	// Now is the clock (time.Now unless set).
	Now func() time.Time
	// Run runs a command (launchctl, systemctl); nil runs it for real.
	Run func(ctx context.Context, name string, args ...string) error
}

func (in *Installer) goos() string {
	if in.GOOS != "" {
		return in.GOOS
	}
	return runtime.GOOS
}

func (in *Installer) local() *time.Location {
	if in.Local != nil {
		return in.Local
	}
	return time.Local
}

func (in *Installer) now() time.Time {
	if in.Now != nil {
		return in.Now()
	}
	return time.Now()
}

func (in *Installer) run(ctx context.Context, name string, args ...string) error {
	if in.Run != nil {
		return in.Run(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Supported reports whether this OS has a scheduler kolo installs into.
func (in *Installer) Supported() bool {
	return in.goos() == "darwin" || in.goos() == "linux"
}

// Dir is where the job files go.
func (in *Installer) Dir() string {
	if in.goos() == "darwin" {
		return filepath.Join(in.Home, "Library", "LaunchAgents")
	}
	return filepath.Join(in.Home, ".config", "systemd", "user")
}

// LogPath is where a job's output goes (macOS; on Linux the journal).
func (in *Installer) LogPath(id string) string {
	return filepath.Join(in.Home, "Library", "Logs", "kolo", "schedule-"+id+".log")
}

// Installed lists the ids of the schedule jobs installed now.
func (in *Installer) Installed() ([]string, error) {
	ents, err := os.ReadDir(in.Dir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range ents {
		n := e.Name()
		switch {
		case in.goos() == "darwin" && strings.HasPrefix(n, LabelPrefix) && strings.HasSuffix(n, ".plist"):
			ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(n, LabelPrefix), ".plist"))
		case in.goos() != "darwin" && strings.HasPrefix(n, UnitPrefix) && strings.HasSuffix(n, ".timer"):
			ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(n, UnitPrefix), ".timer"))
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// Change is what Sync did to one job.
type Change struct {
	ID, Name, Action string // installed, updated, removed
	Err              error
}

// Sync makes the installed jobs match jobs: new and changed ones are
// written and (re)loaded, ones no longer listed are unloaded and removed.
// An unchanged job is left alone. A job that fails is reported in its
// Change and the rest go on.
func (in *Installer) Sync(ctx context.Context, jobs []Job) ([]Change, error) {
	if !in.Supported() {
		return nil, fmt.Errorf("schedules need launchd (macOS) or systemd (Linux); this is %s", in.goos())
	}
	if err := os.MkdirAll(in.Dir(), 0o755); err != nil {
		return nil, err
	}
	have, err := in.Installed()
	if err != nil {
		return nil, err
	}
	var out []Change
	want := map[string]bool{}
	for _, j := range jobs {
		if !safeID(j.ID) {
			continue
		}
		want[j.ID] = true
		files, err := in.Render(j)
		if err != nil {
			out = append(out, Change{ID: j.ID, Name: j.Name, Action: "installed", Err: err})
			continue
		}
		changed := false
		existed := slices.Contains(have, j.ID)
		for name, body := range files {
			p := filepath.Join(in.Dir(), name)
			if cur, err := os.ReadFile(p); err == nil && bytes.Equal(cur, []byte(body)) {
				continue
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				out = append(out, Change{ID: j.ID, Name: j.Name, Action: "installed", Err: err})
				changed = false
				break
			}
			changed = true
		}
		if !changed {
			continue
		}
		action := "installed"
		if existed {
			action = "updated"
		}
		out = append(out, Change{ID: j.ID, Name: j.Name, Action: action, Err: in.load(ctx, j.ID, existed)})
	}
	for _, id := range have {
		if !want[id] {
			out = append(out, Change{ID: id, Action: "removed", Err: in.Remove(ctx, id)})
		}
	}
	return out, nil
}

// Render is the job's files, by file name.
func (in *Installer) Render(j Job) (map[string]string, error) {
	if in.goos() == "darwin" {
		cal, err := in.calendar(j)
		if err != nil {
			return nil, err
		}
		return map[string]string{LabelPrefix + j.ID + ".plist": in.plist(j, cal)}, nil
	}
	cal, err := onCalendar(j)
	if err != nil {
		return nil, err
	}
	svc, timer := in.units(j, cal)
	return map[string]string{UnitPrefix + j.ID + ".service": svc, UnitPrefix + j.ID + ".timer": timer}, nil
}

// load (re)loads a job: launchd doesn't reliably re-read a loaded plist,
// so a changed one is booted out first.
func (in *Installer) load(ctx context.Context, id string, existed bool) error {
	if in.goos() == "darwin" {
		dom := "gui/" + strconv.Itoa(os.Getuid())
		if existed {
			_ = in.run(ctx, "launchctl", "bootout", dom+"/"+LabelPrefix+id)
		}
		if err := os.MkdirAll(filepath.Dir(in.LogPath(id)), 0o755); err != nil {
			return err
		}
		return in.run(ctx, "launchctl", "bootstrap", dom, filepath.Join(in.Dir(), LabelPrefix+id+".plist"))
	}
	if err := in.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if existed {
		return in.run(ctx, "systemctl", "--user", "restart", UnitPrefix+id+".timer")
	}
	return in.run(ctx, "systemctl", "--user", "enable", "--now", UnitPrefix+id+".timer")
}

// Remove unloads and deletes a job.
func (in *Installer) Remove(ctx context.Context, id string) error {
	if !safeID(id) {
		return fmt.Errorf("%q is not a schedule id", id)
	}
	if in.goos() == "darwin" {
		_ = in.run(ctx, "launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+LabelPrefix+id)
		err := os.Remove(filepath.Join(in.Dir(), LabelPrefix+id+".plist"))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return err
	}
	_ = in.run(ctx, "systemctl", "--user", "disable", "--now", UnitPrefix+id+".timer")
	var errs []error
	for _, ext := range []string{".timer", ".service"} {
		if err := os.Remove(filepath.Join(in.Dir(), UnitPrefix+id+ext)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	_ = in.run(ctx, "systemctl", "--user", "daemon-reload")
	return errors.Join(errs...)
}

// safeID: schedule ids are UUIDs; anything else never becomes a file name.
func safeID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i, c := range id {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'):
		default:
			return false
		}
	}
	return true
}

var dayNames = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
var dayFull = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}

// days reads a days string as the server writes it into weekdays (0 is
// Sunday).
func days(s string) ([]int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "", "daily":
		return []int{0, 1, 2, 3, 4, 5, 6}, nil
	case "weekdays":
		return []int{1, 2, 3, 4, 5}, nil
	case "weekends":
		return []int{0, 6}, nil
	}
	day := func(d string) (int, error) {
		d = strings.TrimSpace(d)
		for i, n := range dayNames {
			if len(d) >= 3 && strings.HasPrefix(n, d[:3]) && strings.HasPrefix(dayFull[i], d) {
				return i, nil
			}
		}
		return 0, fmt.Errorf("%q is not a day", d)
	}
	set := map[int]bool{}
	for _, part := range strings.Split(s, ",") {
		a, b, isRange := strings.Cut(part, "-")
		from, err := day(a)
		if err != nil {
			return nil, err
		}
		to := from
		if isRange {
			if to, err = day(b); err != nil {
				return nil, err
			}
		}
		for i := from; ; i = (i + 1) % 7 {
			set[i] = true
			if i == to {
				break
			}
		}
	}
	var out []int
	for i := range 7 {
		if set[i] {
			out = append(out, i)
		}
	}
	return out, nil
}

type slot struct{ weekday, hour, minute int }

// calendar is the job's launchd calendar: launchd knows only the Mac's
// own time zone, so each slot of the coming week in the schedule's time
// zone is written as the Mac's local weekday and time. With the same zone
// that is exact; with another, it is right until one of the two zones
// changes its DST offset, and the runner rewrites it when it syncs. A
// fire that lands off the schedule's slot is refused by the server, never
// run at the wrong time.
func (in *Installer) calendar(j Job) ([]slot, error) {
	loc, err := time.LoadLocation(j.TZ)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q: %v", j.TZ, err)
	}
	ds, err := days(j.Days)
	if err != nil {
		return nil, err
	}
	now := in.now().In(loc)
	seen := map[slot]bool{}
	var out []slot
	for i := range 7 {
		d := time.Date(now.Year(), now.Month(), now.Day()+i, 12, 0, 0, 0, loc)
		if !slices.Contains(ds, int(d.Weekday())) {
			continue
		}
		for _, t := range j.Times {
			hh, mm, ok := hhmm(t)
			if !ok {
				return nil, fmt.Errorf("%q is not a time", t)
			}
			l := time.Date(d.Year(), d.Month(), d.Day(), hh, mm, 0, 0, loc).In(in.local())
			s := slot{int(l.Weekday()), l.Hour(), l.Minute()}
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	slices.SortFunc(out, func(a, b slot) int {
		return (a.weekday*24*60 + a.hour*60 + a.minute) - (b.weekday*24*60 + b.hour*60 + b.minute)
	})
	return out, nil
}

func hhmm(t string) (int, int, bool) {
	h, m, ok := strings.Cut(t, ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	return hh, mm, ok && err1 == nil && err2 == nil && hh >= 0 && hh < 24 && mm >= 0 && mm < 60
}

func (in *Installer) argv(j Job) []string {
	return append(append([]string{in.Exe}, in.Args...), "schedule", "fire", j.ID)
}

func (in *Installer) plist(j Job, cal []slot) string {
	x := html.EscapeString
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!--
  Agora schedule "` + x(strings.ReplaceAll(j.Name, "--", "- -")) + `" (@` + x(j.Agent) + ` in #` + x(j.Room) + `): ` + x(strings.Join(j.Times, ", ")) + ` ` + x(j.Days) + ` ` + x(j.TZ) + `.
  Written by kolo runner from Agora; edit the schedule with kolo schedule, not this file.
-->
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>` + x(LabelPrefix+j.ID) + `</string>
  <key>ProgramArguments</key>
  <array>
`)
	for _, a := range in.argv(j) {
		b.WriteString("    <string>" + x(a) + "</string>\n")
	}
	b.WriteString(`  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key>
    <string>` + x(in.Path) + `</string>
  </dict>
  <key>WorkingDirectory</key>
  <string>` + x(in.Home) + `</string>
  <key>StartCalendarInterval</key>
  <array>
`)
	for _, s := range cal {
		fmt.Fprintf(&b, "    <dict><key>Weekday</key><integer>%d</integer><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>\n", s.weekday, s.hour, s.minute)
	}
	b.WriteString(`  </array>
  <key>ProcessType</key>
  <string>Background</string>
  <key>StandardOutPath</key>
  <string>` + x(in.LogPath(j.ID)) + `</string>
  <key>StandardErrorPath</key>
  <string>` + x(in.LogPath(j.ID)) + `</string>
</dict>
</plist>
`)
	return b.String()
}

// onCalendar is the job's systemd OnCalendar lines: systemd takes the
// schedule's own time zone, so they are exact across DST.
func onCalendar(j Job) ([]string, error) {
	if _, err := time.LoadLocation(j.TZ); err != nil {
		return nil, fmt.Errorf("unknown time zone %q: %v", j.TZ, err)
	}
	ds, err := days(j.Days)
	if err != nil {
		return nil, err
	}
	names := []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}
	var dn []string
	for _, d := range ds {
		dn = append(dn, names[d])
	}
	prefix := ""
	if len(ds) < 7 {
		prefix = strings.Join(dn, ",") + " "
	}
	var out []string
	for _, t := range j.Times {
		if _, _, ok := hhmm(t); !ok {
			return nil, fmt.Errorf("%q is not a time", t)
		}
		out = append(out, prefix+"*-*-* "+t+":00 "+j.TZ)
	}
	return out, nil
}

func sdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", "$$", "%", "%%").Replace(s) + `"`
}

func (in *Installer) units(j Job, cal []string) (string, string) {
	var args []string
	for _, a := range in.argv(j) {
		args = append(args, sdQuote(a))
	}
	desc := strings.NewReplacer("\n", " ", "%", "%%").Replace(`Agora schedule "` + j.Name + `" (@` + j.Agent + ` in #` + j.Room + `)`)
	svc := `# Written by kolo runner from Agora; edit the schedule with kolo schedule, not this file.
[Unit]
Description=` + desc + `

[Service]
Type=oneshot
ExecStart=` + strings.Join(args, " ") + `
Environment=` + sdQuote("PATH="+in.Path) + `
WorkingDirectory=` + sdQuote(in.Home) + `
`
	var b strings.Builder
	b.WriteString(`# Written by kolo runner from Agora; edit the schedule with kolo schedule, not this file.
[Unit]
Description=` + desc + `

[Timer]
`)
	for _, c := range cal {
		b.WriteString("OnCalendar=" + c + "\n")
	}
	b.WriteString(`AccuracySec=1s
# A missed slot is not run late (0126).
Persistent=false

[Install]
WantedBy=timers.target
`)
	return svc, b.String()
}
