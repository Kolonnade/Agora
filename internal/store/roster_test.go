package store

import (
	"strings"
	"testing"
)

// TestRosterInstructionsAvoidChatter pins the tuning from the first live
// run (0049, docs/experiments/0049-live-run.md): with haiku in every
// role, two thirds of the runs were agents woken by other agents'
// @mentions of status they already had, and a coder woken that way
// rebased a task under review.
func TestRosterInstructionsAvoidChatter(t *testing.T) {
	cases := []struct {
		name, text string
		want       []string
	}{
		{"lead", LeadInstructions, []string{
			"update_task with assignee", "do\n  not also @mention it", "do not post a summary", "final answer is exactly NO_REPLY",
			"assign it to the planner first", "name agents without the @", "reply NO_REPLY",
		}},
		{"coder", CoderInstructions, []string{
			"out of your hands until it comes back as changes_requested", "do not rebase it",
			"the merge rebases onto main itself", "don't @mention them", "so don't write one yourself",
		}},
		{"reviewer", ReviewerInstructions, []string{
			"breaks something the old code\nhandled", "don't approve it\nwith a follow-up",
			"don't @mention the coder or the lead", "reply NO_REPLY",
		}},
	}
	for _, c := range cases {
		for _, w := range c.want {
			if !strings.Contains(c.text, w) {
				t.Errorf("%s instructions lack %q", c.name, w)
			}
		}
	}
	// The roster uses these texts.
	for _, r := range Roster {
		want := map[string]string{"lead": LeadInstructions, "planner": PlannerInstructions, "coder": CoderInstructions, "reviewer": ReviewerInstructions}[r.Key]
		if r.Instructions != want {
			t.Errorf("roster role %s does not use its instructions constant", r.Key)
		}
	}
}
