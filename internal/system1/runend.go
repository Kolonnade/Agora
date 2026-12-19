package system1

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Run ends (0060). A coder's run ends whenever its CLI finishes a turn,
// hits its turn or time limit, fails, or the model decides to stop, often
// with the task half done. When a task run ends, the server decides once
// what happens next:
//
//   - The coder's explicit next step (update_task's next, or a last line
//     "Next: …" in its final message) is acted on as given: continue
//     queues another run of it on the task, review hands the task to the
//     pipeline (or wakes the lead), blocked wakes the lead (and tells the
//     owner when it needs a person), waiting and done do nothing.
//   - With no step, the task's status may say it: a task the run handed
//     on (needs_build, in review, done…) needs nothing; a blocked one is
//     treated as blocked with its status note as the reason.
//   - Otherwise (no step, a malformed one, or one that contradicts the
//     task's status) Laya reads the end reason, the status note and the
//     final message and picks continue, wake_pm, notify_owner or leave.
//     When Laya is unsure or unreachable, the lead is woken: never silence.
//
// Code caps what Laya or the agent asks for: after MaxContinues automatic
// continues in a row on one task, or a second error end in a row, the lead
// is woken instead of another continue.

// Next steps a coder can give.
const (
	NextContinue = "continue"
	NextReview   = "review"
	NextBlocked  = "blocked"
	NextWaiting  = "waiting"
	NextDone     = "done"
)

// Run-end actions beyond the next steps (which are also actions).
const (
	// EndWakeLead keeps its value from before 0069: it is stored in run
	// ends (agent_runs.end_action) and is the choice Laya was tuned with.
	EndWakeLead    = "wake_pm"
	EndNotifyOwner = "notify_owner"
	EndLeave       = "leave"
	// EndNone: nothing to decide (the task was handed on).
	EndNone = "none"
)

// Who decided a run end.
const (
	ByAgent    = "agent"    // the agent's explicit next step
	ByStatus   = "status"   // the task's status
	ByLaya     = "laya"     // Laya
	ByFallback = "fallback" // Laya unsure, down or not configured
	ByLimit    = "limit"    // a cap turned a continue into a lead wake
	ByRule     = "rule"     // the resting rule (0154)
)

// How a run ended.
const (
	EndOK    = "ok"    // the CLI finished its turn
	EndLimit = "limit" // its turn or time limit
	EndError = "error" // it failed
)

// RunEnd is what code knows when a task run ends.
type RunEnd struct {
	Agent string // the agent's handle
	Task  string // the task's title
	// Status is the task's status now; StatusNote its status note.
	Status, StatusNote string
	// End is how the run ended (EndOK, EndLimit, EndError), Error the
	// runner's error text.
	End, Error string
	// Final is the run's final message ("" for none, NO_REPLY).
	Final string
	// Next is the explicit next step given during the run with update_task
	// ("" for none); a "Next:" line in Final is read when it is empty.
	Next string
	// Continues is how many automatic continues in a row this agent has
	// had on the task before this run end; MaxContinues the team's cap
	// (DefaultMaxContinues unless the team changed it; 0: no automatic
	// continues).
	Continues, MaxContinues int
	// Errors is how many error ends in a row on the task, this one
	// included.
	Errors int
	// Pipeline: the team has its pipeline on (review → needs_build).
	Pipeline bool
}

// DefaultMaxContinues is the team default for max_continues.
const DefaultMaxContinues = 6

// NextStep is a parsed next step: one of the Next* kinds, and what follows
// it ("blocked: no access to the staging DB").
type NextStep struct {
	Kind, Detail string
}

func (n NextStep) String() string {
	if n.Detail == "" {
		return n.Kind
	}
	return n.Kind + ": " + n.Detail
}

var (
	// nextRE is a step: its kind, then an optional ':' or dash and detail.
	nextRE = regexp.MustCompile(`(?is)^\s*\**\s*(continue|review|blocked|waiting|done)\b\**\s*(?:[:\-–—]\s*)?(.*)$`)
	// nextLineRE is a "Next: …" line in a final message.
	nextLineRE = regexp.MustCompile(`(?i)^\s*[*_>\-\s]*next(?:\s+step)?\s*[*_]*\s*[:：]\s*[*_]*\s*(.+?)\s*$`)
	// personRE: a blocked reason only a person can clear.
	personRE = regexp.MustCompile(`(?i)\b(access|permission|secret|credential|password|token|api[ _-]?key|\.env|install|approv\w*|sudo|sandbox|log ?in|sign ?in|account|owner|decision|decide)`)
)

// ParseNext parses an explicit next step. ok is false for a step that is
// not one of the five kinds.
func ParseNext(s string) (NextStep, bool) {
	s = strings.TrimSpace(s)
	m := nextRE.FindStringSubmatch(s)
	if m == nil {
		return NextStep{}, false
	}
	d := strings.TrimSpace(strings.Trim(strings.TrimSpace(m[2]), "*_."))
	return NextStep{Kind: strings.ToLower(m[1]), Detail: oneLineTitle(d)}, true
}

// FinalNext is the step in a final message's last "Next:" line, or "".
func FinalNext(final string) string {
	lines := strings.Split(strings.TrimSpace(final), "\n")
	// The last few non-empty lines: an agent may add a sign-off after it.
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < 3; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.HasPrefix(l, "(") {
			continue
		}
		seen++
		if m := nextLineRE.FindStringSubmatch(l); m != nil {
			return m[1]
		}
	}
	return ""
}

// NeedsPerson reports whether a blocked reason needs a person: access,
// secrets, installs, approvals.
func NeedsPerson(why string) bool { return personRE.MatchString(why) }

// RunEndDecision is what to do when a task run ends.
type RunEndDecision struct {
	// Action is a Next* kind or an End* action.
	Action string
	// Why is one line on why, for the run and the task's thread.
	Why string
	// By says who decided (By*).
	By string
	// Step is the explicit step, when there was one.
	Step NextStep
	// Person: a blocked step needs a person (the owner is told too).
	Person bool
	// P is Laya's probability for its choice (-1: Laya not asked).
	P float64
}

// handedOn are statuses a run hands its task on with: nothing for the
// coder to do next.
var handedOn = map[string]bool{"needs_build": true, "needs_review": true, "in_review": true, "approved": true, "done": true, "cancelled": true}

// finished statuses: no more work on the task.
var finished = map[string]bool{"done": true, "cancelled": true}

// working statuses: the coder's work is not done.
var working = map[string]bool{"open": true, "claimed": true, "changes_requested": true}

// contradicts reports whether an explicit step contradicts the task's
// status: more work on a finished task, or done on a task still being
// worked.
func contradicts(n NextStep, status string) bool {
	if n.Kind == NextDone {
		return working[status]
	}
	return finished[status]
}

// RunEndSettings tune the decision. Zero values take the defaults.
type RunEndSettings struct {
	// Sure is the least probability of Laya's top choice to act on it.
	Sure float64
}

// DefaultRunEnd are the defaults.
var DefaultRunEnd = RunEndSettings{Sure: 0.5}

// DecideRunEnd decides what to do when a task run ends. Laya (ask) is
// asked only when code cannot decide; a nil ask, an error or an unsure
// answer wakes the lead. It never fails.
func DecideRunEnd(ctx context.Context, ask Asker, e RunEnd, set RunEndSettings) RunEndDecision {
	d, unclear := RuleRunEnd(e)
	if unclear != "" {
		d = askRunEnd(ctx, ask, e, set, unclear)
	}
	return limitRunEnd(e, d)
}

// CouldNotStart begins a run's error when its runner could not start it
// (0196): the agent never began, so the task is not at fault and a retry
// fails the same way until the runner's machine is fixed. kolo writes it
// (runner.CouldNotStart); a kolo from before it wrote "starting the live
// <runtime> runtime: …" alone.
const CouldNotStart = "could not start: "

// StartFailure reports a run error from before its agent began.
func StartFailure(errText string) bool {
	e := strings.TrimSpace(errText)
	return strings.HasPrefix(e, CouldNotStart) || strings.HasPrefix(e, "starting the live ")
}

// StartFailureWhy is the reason given for a run that could not start,
// with the runner's error (up to 400 bytes): what the lead and the task's
// status note say.
func StartFailureWhy(errText string) string {
	e := strings.TrimPrefix(strings.Join(strings.Fields(errText), " "), CouldNotStart)
	if len(e) > 400 {
		cut := 400
		for cut > 0 && !utf8Start(e[cut]) {
			cut--
		}
		e = e[:cut] + "…"
	}
	return "the run could not start on its runner, so the agent never began the task (the runner's machine, not the task; a retry fails the same way until it is fixed): " + e
}

// RuleRunEnd is code's decision: the explicit step, or what the task's
// status says. unclear is why Laya must be asked ("" when code decided).
func RuleRunEnd(e RunEnd) (d RunEndDecision, unclear string) {
	if e.End == EndError && StartFailure(e.Error) {
		// No retry (0196): the lead hears what failed, once.
		return RunEndDecision{Action: EndWakeLead, By: ByRule, P: -1, Why: StartFailureWhy(e.Error)}, ""
	}
	raw := strings.TrimSpace(e.Next)
	if raw == "" {
		raw = FinalNext(e.Final)
	}
	if raw != "" {
		n, ok := ParseNext(raw)
		switch {
		case !ok:
			return RunEndDecision{P: -1}, fmt.Sprintf("the next step %q is not continue, review, blocked, waiting or done", short(raw))
		case contradicts(n, e.Status):
			return RunEndDecision{Step: n, P: -1}, fmt.Sprintf("the next step %q contradicts the task's status (%s)", n.Kind, e.Status)
		}
		d := RunEndDecision{Action: n.Kind, Step: n, By: ByAgent, P: -1, Why: "the agent's next step: " + short(n.String())}
		if n.Kind == NextBlocked {
			why := n.Detail
			if why == "" {
				why = e.StatusNote
			}
			d.Person = NeedsPerson(why)
		}
		return d, ""
	}
	switch {
	case handedOn[e.Status]:
		return RunEndDecision{Action: EndNone, By: ByStatus, P: -1, Why: "the run handed the task on (" + e.Status + ")"}, ""
	case e.Status == "blocked":
		return RunEndDecision{Action: NextBlocked, Step: NextStep{Kind: NextBlocked, Detail: oneLineTitle(e.StatusNote)}, By: ByStatus, P: -1,
			Person: NeedsPerson(e.StatusNote), Why: "the agent set the task blocked"}, ""
	}
	return RunEndDecision{P: -1}, "no next step"
}

// RunEndPrompt asks Laya what should happen after a run ended with no
// clear next step. The state is the run's end, the status note and the
// final message: what a lead reading the thread would look at.
func RunEndPrompt(e RunEnd) Prompt {
	how := "finished its turn"
	switch e.End {
	case EndLimit:
		how = "stopped at its turn or time limit"
	case EndError:
		how = "failed"
		if e.Error != "" {
			how += " (" + short(e.Error) + ")"
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Coder %s's run on its task %s. The task is %s.", e.Agent, how, e.Status)
	if n := strings.TrimSpace(e.StatusNote); n != "" {
		fmt.Fprintf(&b, " Status note: %s.", strings.TrimRight(short(n), "."))
	} else {
		b.WriteString(" No status note.")
	}
	if f := strings.TrimSpace(e.Final); f != "" {
		fmt.Fprintf(&b, " Its last message: %s", lastPart(f, 400))
	} else {
		b.WriteString(" It left no last message.")
	}
	return Prompt{State: b.String(), Questions: map[string]Question{"next": {Type: "choice",
		Instructions: "What should happen next with this task?",
		Criteria: map[string]string{
			NextContinue:   "the work is unfinished and the coder can go on by itself: it stopped at a limit, paused mid-way, or planned more runs",
			EndWakeLead:    "the team lead should look: the work seems finished or ready for review, or the coder is stuck or going in circles",
			EndNotifyOwner: "a person must act first: access, secrets, an install, an approval or a decision only a person can make",
			EndLeave:       "nothing now: the coder is waiting for an answer it already asked for",
		}}}}
}

func askRunEnd(ctx context.Context, ask Asker, e RunEnd, set RunEndSettings, unclear string) RunEndDecision {
	if set.Sure <= 0 {
		set.Sure = DefaultRunEnd.Sure
	}
	d := RunEndDecision{Action: EndWakeLead, By: ByFallback, P: -1}
	if ask == nil {
		d.Why = unclear + ", and System 1 is off"
		return d
	}
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ans, err := ask.Ask(actx, map[string]Prompt{"run_end": RunEndPrompt(e)})
	if err != nil {
		d.Why = unclear + ", and Laya is not available"
		return d
	}
	a, ok := ans["run_end.next"]
	if !ok {
		d.Why = unclear + ", and Laya did not answer"
		return d
	}
	best, p := "", -1.0
	for _, opt := range []string{NextContinue, EndWakeLead, EndNotifyOwner, EndLeave} {
		if q := a.P(opt); q > p {
			best, p = opt, q
		}
	}
	if p < set.Sure {
		d.Why, d.P = fmt.Sprintf("%s, and Laya is unsure (%s %.2f)", unclear, best, p), p
		return d
	}
	return RunEndDecision{Action: best, By: ByLaya, P: p, Why: fmt.Sprintf("%s; Laya: %s (%.2f)", unclear, layaWhy[best], p)}
}

var layaWhy = map[string]string{
	NextContinue:   "the work is unfinished and the coder can go on",
	EndWakeLead:    "the lead should look",
	EndNotifyOwner: "a person must act first",
	EndLeave:       "the coder is waiting for an answer",
}

// limitRunEnd turns a continue past a cap into a lead wake.
func limitRunEnd(e RunEnd, d RunEndDecision) RunEndDecision {
	if d.Action != NextContinue {
		return d
	}
	limit := max(e.MaxContinues, 0)
	switch {
	case e.Errors >= 2:
		d.Action, d.By, d.Why = EndWakeLead, ByLimit, fmt.Sprintf("the run failed %d times in a row on this task", e.Errors)
		if e.Error != "" {
			d.Why += "; the last error: " + short(e.Error)
		}
	case e.Continues >= limit:
		d.Action, d.By, d.Why = EndWakeLead, ByLimit, fmt.Sprintf("%d automatic continues in a row on this task (the team allows %d)", e.Continues, limit)
	}
	return d
}

// lastPart is the end of s, on one line, at most n bytes: how a run's
// final message ends says more about what comes next than how it starts.
func lastPart(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	cut := len(s) - n
	for cut < len(s) && !utf8Start(s[cut]) {
		cut++
	}
	return "…" + s[cut:]
}
