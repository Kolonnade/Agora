package store

import (
	"reflect"
	"testing"
)

// TestTaskQuery: the Tasks tab filter's rules (0044), shared by the web
// board, ?q= on the task list, list_tasks and kolo task list.
func TestTaskQuery(t *testing.T) {
	const id = "3f9a12bc-0d4e-4c1a-9e2f-123456789abc"
	cases := []struct {
		q, title string
		want     bool
	}{
		// Title: case-insensitive substring, punctuation and spaces ignored.
		{"", "Anything", true},
		{"   ", "Anything", true},
		{"flicker", "Bisect LED Flicker below brightness 8", true},
		{"FLICK", "Bisect LED flicker", true},
		{"led-flicker", "Bisect LED flicker", true},
		{"led   flicker", "Bisect LED, flicker!", true},
		{"don't", "Dont break the build", true},
		{"upload", "Bisect LED flicker", false},
		// Several words must all match, in any order.
		{"flicker bisect", "Bisect LED flicker", true},
		{"flicker upload", "Bisect LED flicker", false},
		// Short id: 4+ characters that begin the id.
		{"3f9a12bc", "Unrelated", true},
		{"3f9a", "Unrelated", true},
		{"#3f9a12bc", "Unrelated", true},
		{"3f9", "Unrelated", false},
		{"12bc", "Unrelated", false},
		{id, "Unrelated", true},
		{"3f9a12bc flicker", "Bisect LED flicker", true},
		{"3f9a12bc upload", "Bisect LED flicker", false},
		// Issue numbers in each form.
		{"#0024", "#0024 — The board scrolls", true},
		{"0024", "#0024 — The board scrolls", true},
		{"24", "#0024 — The board scrolls", true},
		{"#24", "#0024 — The board scrolls", true},
		{"24", "0024 — The board scrolls", true},
		{"24", "Fix #0024: the board scrolls", true},
		{"24", "Board scrolls (#24)", true},
		{"24", "0024 - The board scrolls", true},
		{"24 board", "0024 — The board scrolls", true},
		{"24", "#0124 — Something else", false},
		{"24", "0124 — Something else", false},
		{"24", "#2400 — Something else", false},
		{"24", "2400 — Something else", false},
		{"0024", "#0124 — Something else", false},
		{"0024", "#2400 — Something else", false},
		{"124", "#0124 — Something else", true},
		// A number that is a word of the title matches; part of one does not.
		{"8", "Bisect LED flicker below brightness 8", true},
		{"1.24", "Upgrade to Go 1.24", true},
		{"24", "Upgrade to Go 1.124", false},
		{"2026", "Release 20261121", false},
	}
	for _, c := range cases {
		if got := ParseTaskQuery(c.q).Match(id, c.title); got != c.want {
			t.Errorf("%q against %q: got %v, want %v", c.q, c.title, got, c.want)
		}
	}
	// A short all-digit id prefix is an issue number, not an id.
	if ParseTaskQuery("1234").Match("12345678-0000-4000-8000-000000000000", "Unrelated") {
		t.Error("a 4-digit number matched an id prefix")
	}
	if !ParseTaskQuery("123456").Match("12345678-0000-4000-8000-000000000000", "Unrelated") {
		t.Error("a 6-digit id prefix did not match")
	}
}

func TestTaskTitleWordsAndIssues(t *testing.T) {
	if got := TaskTitleWords("  #0024 — LED-Flicker,  below   8! "); got != "0024 led flicker below 8" {
		t.Errorf("words %q", got)
	}
	for title, want := range map[string][]int{
		"#0024 — The board":      {24},
		"0013 — Task files":      {13},
		"0013: Task files":       {13},
		"Fix #12 and #0034":      {12, 34},
		"Release 2026-11-21":     nil,
		"Go 1.24 upgrade":        nil,
		"Upload 3 files — today": nil,
		"x#5":                    {5},
	} {
		if got := TaskIssueNumbers(title); !reflect.DeepEqual(got, want) {
			t.Errorf("issues of %q: %v, want %v", title, got, want)
		}
	}
}
