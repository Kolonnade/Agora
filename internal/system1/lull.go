package system1

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Lull checks. Agents wake on a mention, an assignment or a reply, so a
// team's open tasks can sit untouched once its rooms go quiet. A lull check
// is timer-driven: when a team with a lead agent has had no message in any of
// its rooms for the team's lull minutes while tasks wait (open, blocked or
// needs_review), it decides whether to wake the lead to hand them out.
//
// Code rules out what it can be sure of: no tasks waiting, an agent still
// working, nothing changed since the lead was last woken, the lead cannot be
// woken, someone asked everyone to wait, or the latest turn asks a question
// nobody has answered. Otherwise Laya judges from the
// latest turn whether its writer is done or still busy or waiting for an
// answer, and code decides. A lull that lasts StallAfter periods wakes the
// Lead without asking.

// Lull is a team whose rooms went quiet.
type Lull struct {
	Team    string // the team's name
	Lead    Agent
	Minutes int           // the team's lull setting
	Quiet   time.Duration // since the latest message in the team's rooms
	// Waiting tasks by status.
	Open, Blocked, Review int
	// Prev are the latest messages in the team's rooms, oldest first, with
	// when they were written.
	Prev []Line
	// Working is how many agent runs are queued or running in the team's
	// rooms.
	Working int
	// Woke: an earlier lull check woke the lead. Changed: the waiting tasks,
	// the messages other than the lead's and the checks', or the team
	// instruction changed since.
	Woke, Changed bool
	// CantWake says why the lead cannot be woken now ("" when it can): no
	// room to post in, no runner online, no runs left today.
	CantWake string
	// At is when the check runs.
	At time.Time
	// Instruction is the team's instruction in force (0048), by
	// InstructionBy (@handle); Paused: it pauses new work now, so the lead
	// is not woken to hand out tasks.
	Instruction, InstructionBy string
	Paused                     bool
}

// LullFacts are what code works out about a lull.
type LullFacts struct {
	Waiting int
	// Hold: the latest person's message asks everyone to wait or hold off.
	Hold   bool
	HoldBy string
	// Asks: the latest turn asks a question (a question mark outside links
	// and code), so its writer is waiting for an answer. Asker wrote it.
	Asks  bool
	Asker string
	// InstructionHold: the team's instruction asks everyone to wait or
	// hold off (0048).
	InstructionHold bool
}

// LullSettings tune DecideLull. Zero values take the defaults.
type LullSettings struct {
	// Over is the least P(done) (the conversation is over) to wake the lead.
	Over float64
}

// DefaultLull are the tuned defaults (docs/system1-routing.md).
var DefaultLull = LullSettings{Over: 0.5}

func (s LullSettings) withDefaults() LullSettings {
	d := DefaultLull
	if s.Over > 0 {
		d.Over = s.Over
	}
	return d
}

// LullDecision is whether to wake the lead.
type LullDecision struct {
	Wake bool
	Why  string
	Over float64 // P(done), -1 when the model was not asked
}

// holdRE: someone asks everyone to wait ("hold off until I'm back",
// "don't start anything new", "pause the work").
var holdRE = regexp.MustCompile(`(?i)\b(hold off|hold on|stand by|standby|don'?t start|do not start|no new (work|tasks)|wait (for me|until|till)|until i'?m back|until i get back|pause (all|the|everything|work)|let'?s pause|stop (all|everything|work))\b`)

// AnalyzeLull works out the facts code can be sure of.
func AnalyzeLull(l Lull) LullFacts {
	f := LullFacts{Waiting: l.Open + l.Blocked + l.Review, InstructionHold: holdRE.MatchString(l.Instruction)}
	for i := len(l.Prev) - 1; i >= 0; i-- {
		if !l.Prev[i].Agent {
			if holdRE.MatchString(l.Prev[i].Body) {
				f.Hold, f.HoldBy = true, l.Prev[i].Author
			}
			break
		}
	}
	if last, body, ok := lastTurn(l); ok {
		text := codeRE.ReplaceAllString(linkRE.ReplaceAllString(body, " "), " ")
		f.Asks, f.Asker = strings.Contains(text, "?"), last.Author
	}
	return f
}

// lastTurn is the latest message and the text of the turn it ends: its
// writer's messages since anyone else wrote.
func lastTurn(l Lull) (Line, string, bool) {
	n := len(l.Prev)
	if n == 0 {
		return Line{}, "", false
	}
	last := l.Prev[n-1]
	body := last.Body
	for i := n - 2; i >= 0 && sameLine(l.Prev[i], last); i-- {
		body = l.Prev[i].Body + " " + body
	}
	return last, body, true
}

// RuleOutLull is code's verdict before asking: why not to wake the lead, or
// "" to ask the model.
func RuleOutLull(l Lull, f LullFacts) string {
	switch {
	case f.Waiting == 0:
		return "no tasks waiting"
	case l.Paused:
		return "new work is paused by the team instruction"
	case l.Quiet < time.Duration(l.Minutes)*time.Minute:
		return fmt.Sprintf("quiet for %s, less than %d minutes", minutes(l.Quiet), l.Minutes)
	case l.Working > 0:
		return "an agent is still working"
	case l.Woke && !l.Changed:
		return "nothing changed since the lead was last woken"
	case l.CantWake != "":
		return l.CantWake
	case f.InstructionHold:
		return "the team instruction asks to hold off"
	case f.Hold:
		return firstName(f.HoldBy) + " asked to wait"
	case f.Asks && !Stalled(l):
		return firstName(f.Asker) + " asked a question that has no answer yet"
	}
	return ""
}

// LullPrompt asks whether the latest turn (the last writer's messages
// since anyone else wrote) leaves its writer busy or waiting. Only the turn
// is quoted: with the counts and older messages in the state, Laya could
// not tell a finished conversation from one in progress (AUC 0.64 against
// 0.98 for the turn alone; docs/system1-routing.md).
func LullPrompt(l Lull, f LullFacts) Prompt {
	state := "Nobody has written yet."
	if last, body, ok := lastTurn(l); ok {
		state = fmt.Sprintf("%s: %s", who(last.Agent, last.Author), short(body))
	}
	return Prompt{
		State: state,
		Questions: map[string]Question{"done": {Type: "choice", Instructions: "Is the writer still busy or waiting for something?",
			Criteria: map[string]string{"busy": "still busy, working on something, or waiting for an answer", "done": "done: finished, thanked, or reported finished work"}}},
	}
}

func sameLine(a, b Line) bool {
	if a.AuthorID != "" && b.AuthorID != "" {
		return a.AuthorID == b.AuthorID
	}
	return a.Author == b.Author
}

// StallAfter is how many lull periods of quiet mean that whatever someone
// said they were doing has stalled: the model is no longer asked, and the
// Lead is woken (unless code rules it out). Without it a "back in an hour"
// that never came back would keep the tasks waiting for ever, since the
// same turn always gets the same answer.
const StallAfter = 4

// Stalled reports whether the lull has lasted StallAfter lull periods.
func Stalled(l Lull) bool { return l.Quiet >= time.Duration(StallAfter*l.Minutes)*time.Minute }

// LullPrompts is everything to ask about a lull that code did not rule
// out; nothing once it has stalled.
func LullPrompts(l Lull, f LullFacts) map[string]Prompt {
	if Stalled(l) {
		return map[string]Prompt{}
	}
	return map[string]Prompt{"lull": LullPrompt(l, f)}
}

// DecideLull decides from the facts and the model's answers. Without
// answers (no model configured), a lull code did not rule out wakes the lead.
func DecideLull(l Lull, f LullFacts, ans Answers, set LullSettings) LullDecision {
	set = set.withDefaults()
	if why := RuleOutLull(l, f); why != "" {
		return LullDecision{Why: why, Over: -1}
	}
	if Stalled(l) {
		return LullDecision{Wake: true, Why: fmt.Sprintf("quiet for %s: whatever was in progress has stalled", minutes(l.Quiet)), Over: -1}
	}
	a, ok := ans["lull.done"]
	if !ok {
		return LullDecision{Wake: true, Why: "a lull with tasks waiting (no model asked)", Over: -1}
	}
	p := a.P("done")
	if p < set.Over {
		return LullDecision{Why: fmt.Sprintf("someone may still be busy or waiting (P(done)=%.2f, needs %.2f)", p, set.Over), Over: p}
	}
	return LullDecision{Wake: true, Why: fmt.Sprintf("a lull with tasks waiting (P(done)=%.2f)", p), Over: p}
}

func minutes(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	switch {
	case m < 120:
		return count(m, "minute", "minutes")
	case m < 48*60:
		return count(m/60, "hour", "hours")
	default:
		return count(m/(24*60), "day", "days")
	}
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
