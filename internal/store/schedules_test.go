package store

import (
	"testing"
	"time"
)

func TestParseTimes(t *testing.T) {
	got, err := ParseTimes([]string{"15:30", "7:15", "07:15,23:59"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"07:15", "15:30", "23:59"}; len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, bad := range []string{"24:00", "7", "7:5", "ab:cd", "07:60", ""} {
		if _, err := ParseTimes([]string{bad}); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestParseDays(t *testing.T) {
	cases := map[string]string{
		"": "daily", "daily": "daily", "mon-fri": "weekdays", "weekdays": "weekdays", "sat,sun": "weekends",
		"sun": "sun", "mon,wed,fri": "mon,wed,fri", "fri-mon": "mon,fri-sun", "Tuesday": "tue", "mon-wed,fri": "mon-wed,fri",
		"mon,tue": "mon,tue",
	}
	for in, want := range cases {
		mask, err := ParseDays(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got := FormatDays(mask); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
		if back, err := ParseDays(FormatDays(mask)); err != nil || back != mask {
			t.Errorf("%q: %q does not read back (%v)", in, FormatDays(mask), err)
		}
	}
	for _, bad := range []string{"mo", "funday", "mon-", "1"} {
		if _, err := ParseDays(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestNextDue(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skip(err)
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, la)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	times := []string{"07:15", "15:30"}
	weekdays, _ := ParseDays("weekdays")
	cases := []struct {
		after string
		days  int
		want  string
	}{
		{"2026-11-30 06:00", AllDays, "2026-11-30 07:15"},  // Monday morning
		{"2026-11-30 07:15", AllDays, "2026-11-30 15:30"},  // strictly after
		{"2026-11-30 16:00", AllDays, "2026-12-01 07:15"},  // next day
		{"2026-12-04 16:00", weekdays, "2026-12-07 07:15"}, // Friday → Monday
		{"2027-03-13 16:00", AllDays, "2027-03-14 07:15"},  // over spring forward: still 07:15 local
		{"2027-11-06 16:00", AllDays, "2027-11-07 07:15"},  // over fall back
	}
	for _, c := range cases {
		got, ok := NextDue(times, c.days, la, at(c.after))
		if !ok || !got.Equal(at(c.want)) {
			t.Errorf("after %s: got %v, want %s", c.after, got.In(la), c.want)
		}
		if got.In(la).Format("15:04") != at(c.want).Format("15:04") {
			t.Errorf("after %s: wall clock moved: %s", c.after, got.In(la).Format("15:04"))
		}
	}
	// Across spring forward the gap is 23 hours, across fall back 25.
	a, _ := NextDue(times, AllDays, la, at("2027-03-13 16:00"))
	b, _ := NextDue(times, AllDays, la, at("2027-03-12 16:00"))
	if d := a.Sub(b); d != 23*time.Hour {
		t.Errorf("spring forward gap %v, want 23h", d)
	}
	if _, ok := NextDue(times, 0, la, at("2026-11-30 06:00")); ok {
		t.Error("no days: want no slot")
	}
}

func TestSlotNear(t *testing.T) {
	utc := time.UTC
	times := []string{"07:15", "07:17"}
	at := func(h, m, s int) time.Time { return time.Date(2026, 12, 1, h, m, s, 0, utc) }
	cases := []struct {
		now  time.Time
		want time.Time
		ok   bool
	}{
		{at(7, 15, 0), at(7, 15, 0), true},
		{at(7, 14, 30), at(7, 15, 0), true}, // a clock a little fast
		{at(7, 16, 50), at(7, 17, 0), true}, // nearer the second slot
		{at(7, 16, 0), at(7, 15, 0), true},  // nearer the first
		{at(7, 25, 0), time.Time{}, false},  // late: a missed slot isn't fired
		{at(12, 0, 0), time.Time{}, false},  // no slot near
	}
	for _, c := range cases {
		got, ok := SlotNear(times, AllDays, utc, c.now)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("%s: got %v %v, want %v %v", c.now.Format("15:04:05"), got.Format("15:04:05"), ok, c.want.Format("15:04:05"), c.ok)
		}
	}
	// Not on a day the schedule runs (1 Dec 2026 is a Tuesday).
	mon, _ := ParseDays("mon")
	if _, ok := SlotNear(times, mon, utc, at(7, 15, 0)); ok {
		t.Error("a Monday schedule fired on a Tuesday")
	}
}
