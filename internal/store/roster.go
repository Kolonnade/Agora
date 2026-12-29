package store

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// The recommended roster (0018): the agents a team needs to work a
// repository's issues from start to merge with the pipeline. docs/teams.md
// ("The pipeline roster") shows the same table; keep them together.

// RosterRole is one role of the roster.
type RosterRole struct {
	// Key is the role's name in handles and options: lead (pm before 0069), planner, coder,
	// reviewer.
	Key string
	// Duty is the pipeline duty ("" for the lead, which is the team's lead: teams.pm_id).
	Duty    string
	Name    string
	Runtime string
	Model   string
	Effort  string
	Access  string
	// Extra scopes on top of the agent preset.
	Extra         []string
	MaxRunsPerDay int
	Role          string
	Instructions  string
}

// LeadInstructions are the pipeline lead's instructions.
const LeadInstructions = `You are the team's lead. You do not write code or review it yourself.
The server moves tasks along the pipeline by their status: needs_build goes to the build runner, in_review
to a reviewer, changes_requested back to the coder, approved to the merge. Your job is everything else:
- When woken because coders are free or tasks are open, list the team's tasks (list_tasks with the team).
  Give each free coder one open task: update_task with assignee. That wakes it in the task's thread, so do
  not also @mention it and do not post a summary of who got what: when all you did was assign tasks, your
  final answer is exactly NO_REPLY (any other final answer is posted in the room). If the team has a planner
  and a task has no plan yet (no status note or plan in its thread), assign it to the planner first. One
  task per coder at a time; leave the rest open.
- When an idle check names a task, read its status note and thread, ask the agent once in the thread, then
  release it (status open with a note) and hand it to another coder, or mention a person.
- A blocked task: read why (status note, thread). Unblock it, or mention the person who can decide.
- A task held for a person (a limit was hit) stays held: mention the team's owner with one line on why.
- Writing @handle wakes that agent: name agents without the @ unless you need them to act now. A status
  report or thanks from an agent needs nothing from you: reply NO_REPLY.
- Keep each message to one short line. If nothing can move, reply NO_REPLY.`

// PlannerInstructions are the planner's instructions.
const PlannerInstructions = `You are the team's planner. When a task is assigned to you, read the issue (the task's body and the
repository's issues/NNNN.md, AGENTS.md or CLAUDE.md, and the code it touches) and write a short plan the
coder can follow: the files to change, the approach, the tests to add or run, and the risks. Post the plan
in the task's thread, set the task's status note to "Planned: <one line>", then assign the task to a free
coder of the team (update_task with assignee) or, if none is free, leave it open and say so in the thread.
Do not change code.`

// CoderInstructions are a coder's instructions.
const CoderInstructions = `You are one of the team's coders. When a task is assigned to you, claim it (claim_task) and work it in the
task worktree the runner gives you (your working directory, on branch agora/<task>). Read the task, its
thread (a plan, review notes, a failed build's output) and the repository's AGENTS.md or CLAUDE.md first.
Make the change with tests, run what you can, and commit on the task branch (git add, git commit; never
push, never merge, never switch branches). Give the commit a plain subject saying what changed: the merge
adds the issue's own "#NNNN Resolve: …" commit, so don't write one yourself. Then set the task to needs_build with a status note of what you
did (update_task status needs_build, status_note). The runner builds and tests it; a reviewer reviews it.
From then on the task is out of your hands until it comes back as changes_requested: do not rebase it,
commit to it or change its status (the merge rebases onto main itself), and reply NO_REPLY when woken
about it. The status change tells the reviewer and the lead; don't @mention them with a report.
When it comes back (changes_requested), read why in the thread, fix it in the same worktree, commit, and
set needs_build again. Keep the status note current when you stop or get stuck; if you are stuck, set the
task to blocked with a note saying on what.`

// ReviewerInstructions are the reviewer's instructions.
const ReviewerInstructions = `You are the team's reviewer. When a task is assigned to you for review, read the task, the issue, the plan
and the diff the pipeline posted in the task's thread (its build has passed). Review it for correctness,
tests, scope and quality, as a careful senior engineer would. A change that breaks something the old code
handled (a panic, an error or a wrong result for inputs that used to work) needs changes; don't approve it
with a follow-up. If it is good, set the task to approved (update_task status approved, with the build
that the review notice names) and a one-line note. If the notice says that it doesn't show all of the
change, read the rest before you approve; if you can't, set the task to blocked and say so. If it needs changes, set it to changes_requested with a note listing exactly what to change; keep to
what matters. The status change hands the task on; don't @mention the coder or the lead about it. When woken
about a task that is not in_review for you, reply NO_REPLY. You never edit the code yourself.`

// Roster is the recommended roster, in order: lead, planner, coder,
// reviewer. The reviewer runs on a different runtime from the coders, so
// its opinion is independent.
var Roster = []RosterRole{
	{Key: "lead", Name: "Lead", Runtime: "claude", Model: "claude-sonnet-5-5", Effort: "medium", Access: "chat",
		Extra: append([]string{"rooms:create"}, LeadScopes...), MaxRunsPerDay: 60,
		Role: "Team lead: hands the team's open tasks to free agents and catches stalls.", Instructions: LeadInstructions},
	{Key: "planner", Duty: "planner", Name: "Planner", Runtime: "claude", Model: "claude-opus-5-5", Effort: "high", Access: "workspace",
		MaxRunsPerDay: 60, Role: "Planner: turns an issue into a plan a coder can follow.", Instructions: PlannerInstructions},
	{Key: "coder", Duty: "coder", Name: "Coder", Runtime: "claude", Model: "claude-opus-5-5", Effort: "high", Access: "workspace",
		MaxRunsPerDay: 100, Role: "Coder: implements a task in its worktree, with tests, and commits.", Instructions: CoderInstructions},
	{Key: "reviewer", Duty: "reviewer", Name: "Reviewer", Runtime: "codex", Effort: "high", Access: "workspace",
		MaxRunsPerDay: 100, Role: "Reviewer: reviews each change for correctness, tests and quality.", Instructions: ReviewerInstructions},
}

// RosterOptions shape CreateRoster.
type RosterOptions struct {
	// Prefix starts each handle: <prefix>-lead, <prefix>-coder-1, …
	Prefix string
	// Coders is how many coders (1 to 4; 0 means 2).
	Coders int
	// NoPlanner leaves the planner out.
	NoPlanner bool
	// Overrides change a role's runtime, model or effort, by role key.
	Overrides map[string]RosterRole
	// AgentScopes is the agent preset's scopes.
	AgentScopes []string
}

// RosterAgent is an agent the roster made.
type RosterAgent struct {
	Role   string `json:"role"`
	Handle string `json:"handle"`
	ID     string `json:"id"`
}

var prefixRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,11}$`)

// RosterPlan lists the agents CreateRoster would make: role key and handle.
func RosterPlan(o RosterOptions) ([][2]string, []RosterRole, error) {
	o.Prefix = strings.ToLower(strings.TrimSpace(o.Prefix))
	if !prefixRE.MatchString(o.Prefix) {
		return nil, nil, fmt.Errorf("prefix is a lower-case letter, then up to 11 letters, digits or dashes")
	}
	if o.Coders == 0 {
		o.Coders = 2
	}
	if o.Coders < 1 || o.Coders > 4 {
		return nil, nil, fmt.Errorf("coders is 1 to 4")
	}
	var names [][2]string
	var roles []RosterRole
	for _, r := range Roster {
		if ov, ok := o.Overrides[r.Key]; ok {
			if ov.Runtime != "" {
				r.Runtime, r.Model = ov.Runtime, ""
			}
			if ov.Model != "" {
				r.Model = ov.Model
			}
			if ov.Effort != "" {
				r.Effort = ov.Effort
			}
		}
		switch {
		case r.Key == "planner" && o.NoPlanner:
			continue
		case r.Key == "coder":
			for i := 1; i <= o.Coders; i++ {
				c := r
				c.Name = fmt.Sprintf("Coder %d", i)
				names = append(names, [2]string{r.Key, fmt.Sprintf("%s-coder-%d", o.Prefix, i)})
				roles = append(roles, c)
			}
			continue
		}
		names = append(names, [2]string{r.Key, o.Prefix + "-" + r.Key})
		roles = append(roles, r)
	}
	return names, roles, nil
}

// CreateRoster makes the roster's agents for ownerID (the team's owner),
// adds them to the team and to its active rooms, makes the lead the team's
// lead, sets the duties and turns the pipeline on. It refuses (ErrConflict)
// before making anything when a handle is taken.
func (s *Store) CreateRoster(ctx context.Context, teamID, ownerID string, o RosterOptions) ([]RosterAgent, error) {
	names, roles, err := RosterPlan(o)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		var taken bool
		if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM members WHERE handle = $1)`, n[1]).Scan(&taken); err != nil {
			return nil, err
		}
		if taken {
			return nil, fmt.Errorf("%w: the handle @%s is taken; pick another prefix", ErrConflict, n[1])
		}
	}
	rows, err := s.Pool.Query(ctx, `SELECT id FROM rooms WHERE team_id = $1 AND status = 'active' AND retired_at IS NULL`, teamID)
	if err != nil {
		return nil, err
	}
	var rooms []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		rooms = append(rooms, id)
	}
	rows.Close()
	var out []RosterAgent
	for i, r := range roles {
		scopes := append(append([]string{}, o.AgentScopes...), r.Extra...)
		ag, err := s.CreateAgent(ctx, NewAgent{OwnerID: ownerID, Handle: names[i][1], Name: r.Name, Runtime: r.Runtime, Model: r.Model,
			Effort: r.Effort, Role: r.Role, Instructions: r.Instructions, Scopes: scopes, Access: r.Access, MentionPolicy: "owner",
			MaxRunsPerDay: r.MaxRunsPerDay})
		if err != nil {
			return out, fmt.Errorf("creating @%s: %w", names[i][1], err)
		}
		out = append(out, RosterAgent{Role: names[i][0], Handle: ag.Handle, ID: ag.ID})
		if err := s.AddTeamMember(ctx, teamID, ag.ID); err != nil {
			return out, err
		}
		for _, rm := range rooms {
			if err := s.AddRoomMember(ctx, rm, ag.ID); err != nil {
				return out, err
			}
		}
		if r.Key == "lead" {
			if err := s.SetTeamLead(ctx, teamID, ag.ID); err != nil {
				return out, err
			}
		} else if err := s.SetMemberDuty(ctx, teamID, ag.ID, r.Duty); err != nil {
			return out, err
		}
	}
	return out, s.SetTeamPipeline(ctx, teamID, true)
}
