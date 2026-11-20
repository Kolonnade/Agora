package system1

import (
	"fmt"
	"regexp"
	"strings"
)

// The guard on agents waking agents. When an agent's message (or a message
// posted with an API key) would wake other agents, by @mention or by a
// reply in an agent's thread, the guard decides, before the message is
// stored, whether each wake goes ahead:
//
//   - wake: a real handoff, or a question that needs an answer;
//   - quiet: a wrap-up (thanks, agreement, a status report): the message is
//     posted and the wake is dropped;
//   - stop: the agents are going in circles: the message is posted, the
//     wake is dropped, and the message is flagged needs_human.
//
// Code works out the facts (who wrote each earlier message, how many agent
// messages in a row, repeats, new artifacts) and states them; Laya judges the
// handoff and the circularity; code decides.

// Turn is an earlier message in an exchange.
type Turn struct {
	AuthorID string
	Author   string // display name
	Agent    bool   // written by an agent (else a person)
	Body     string
	Artifact bool // carried a file, a task, code or a link
}

// Exchange is a message that would wake agents, and what came before it.
type Exchange struct {
	AuthorID string
	Author   string
	Agent    bool // the author is an agent
	Body     string
	Artifact bool
	Targets  []Agent // the agents it would wake
	Prev     []Turn  // the conversation's latest messages, oldest first
}

// ExchangeFacts are what code works out about an exchange.
type ExchangeFacts struct {
	// AgentRun is how many agent turns in a row end with this one since a
	// person last wrote (this one included). Consecutive messages by one
	// author are one turn.
	AgentRun int
	// Person is the last person who wrote, if any.
	Person string
	// Handoffs[i] is how many times the author and target i have passed
	// the conversation back and forth in the run (this message included).
	Handoffs []int
	// Repeat says this message repeats an earlier agent turn in the run:
	// whose, and how many turns ago. RepeatSim is the overlap (0–1).
	RepeatOf  string
	RepeatAgo int
	RepeatSim float64
	// NewArtifact: a file, task, code or link appeared since the person
	// last wrote (this message included).
	NewArtifact bool
	// Social: the message is only thanks, agreement or a reaction.
	Social bool
}

// GuardSettings tune DecideGuard. Zero values take the defaults.
type GuardSettings struct {
	// Handoff is the least P(handoff) to wake a target on a fresh exchange.
	Handoff float64
	// HandoffStep raises it for every agent message in the run past two.
	HandoffStep float64
	// Circles is the least P(circles) to stop, from the second agent
	// message in a row.
	Circles float64
	// Repeat is the least overlap with an earlier agent message to count as
	// a repeat.
	Repeat float64
}

// DefaultGuard are the tuned defaults (docs/system1-routing.md).
var DefaultGuard = GuardSettings{Handoff: 0.56, HandoffStep: 0.01, Circles: 0.6, Repeat: 0.5}

func (g GuardSettings) withDefaults() GuardSettings {
	d := DefaultGuard
	if g.Handoff > 0 {
		d.Handoff = g.Handoff
	}
	if g.HandoffStep > 0 {
		d.HandoffStep = g.HandoffStep
	}
	if g.Circles > 0 {
		d.Circles = g.Circles
	}
	if g.Repeat > 0 {
		d.Repeat = g.Repeat
	}
	return d
}

// Guard verdicts.
const (
	Wake  = "wake"
	Quiet = "quiet"
	Stop  = "stop"
)

// GuardDecision is what to do with an exchange.
type GuardDecision struct {
	Verdict string          // wake, quiet or stop: the overall verdict
	Hold    map[string]bool // target ids not to wake
	Why     string
	Handoff map[string]float64 // P(handoff) by target handle
	Circles float64            // P(circles), -1 when not asked
}

var (
	artifactRE = regexp.MustCompile("```|https?://|\\b[0-9a-f]{7,40}\\b|\\bPR ?#?\\d+|\\bcommit\\b|\\battached\\b|\\.(md|png|svg|go|json|log|pdf)\\b")
	mentionRE  = regexp.MustCompile(`@[a-z0-9][a-z0-9_-]*(/[a-z0-9_-]+)?`)
)

// HasArtifact reports whether a message body points at new work: code, a
// link, a commit, a PR, an attached file.
func HasArtifact(body string) bool { return artifactRE.MatchString(strings.ToLower(body)) }

// agreeWords make up a message that only thanks, agrees or reacts.
var agreeWords = map[string]bool{"agreed": true, "agree": true, "sounds": true, "looks": true, "great": true, "good": true,
	"perfect": true, "yes": true, "yep": true, "fully": true, "aligned": true, "same": true, "here": true, "too": true,
	"again": true, "for": true, "the": true, "help": true, "happy": true, "to": true, "anytime": true, "welcome": true,
	"you're": true, "youre": true, "kind": true, "work": true, "working": true, "with": true, "you": true, "glad": true,
	"no": true, "problem": true, "let's": true, "lets": true, "go": true, "that": true, "of": true, "course": true,
	"absolutely": true, "nice": true, "one": true, "done": true, "got": true, "it": true, "will": true, "do": true, "me": true}

// stopWords are left out of the repeat overlap.
var stopWords = map[string]bool{"the": true, "a": true, "an": true, "to": true, "of": true, "and": true, "or": true, "is": true,
	"it": true, "i": true, "you": true, "we": true, "this": true, "that": true, "for": true, "on": true, "in": true, "be": true,
	"me": true, "my": true, "your": true, "are": true, "so": true, "do": true, "just": true, "one": true}

func contentWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range words(mentionRE.ReplaceAllString(strings.ToLower(s), " ")) {
		if !stopWords[w.w] {
			out[strings.TrimSuffix(w.w, "s")] = true
		}
	}
	return out
}

// overlap is |A∩B| / min(|A|,|B|): how much of the shorter message the
// longer one repeats.
func overlap(a, b map[string]bool) float64 {
	n := min(len(a), len(b))
	if n == 0 {
		return 0
	}
	k := 0
	for w := range a {
		if b[w] {
			k++
		}
	}
	return float64(k) / float64(n)
}

// AnalyzeExchange works out the facts code can be sure of.
func AnalyzeExchange(x Exchange, set GuardSettings) ExchangeFacts {
	set = set.withDefaults()
	f := ExchangeFacts{AgentRun: 1, NewArtifact: x.Artifact || HasArtifact(x.Body)}
	// The run: agent messages since the last person spoke.
	start := 0
	for i := len(x.Prev) - 1; i >= 0; i-- {
		if !x.Prev[i].Agent {
			f.Person = x.Prev[i].Author
			start = i + 1
			break
		}
	}
	run := x.Prev[start:]
	// Count turns, not messages: consecutive messages by one author (an
	// agent posting several messages, or tasks, in one run) are one turn.
	turnOf := make([]int, len(run))
	turn := 0
	for i, t := range run {
		if i == 0 || !same(t, run[i-1].AuthorID, run[i-1].Author) {
			turn++
		}
		turnOf[i] = turn
	}
	cur := turn
	if len(run) == 0 || !same(run[len(run)-1], x.AuthorID, x.Author) {
		cur++
	}
	if x.Agent {
		f.AgentRun = cur
	} else {
		f.AgentRun = 0
	}
	for _, t := range run {
		if t.Artifact || HasArtifact(t.Body) {
			f.NewArtifact = true
		}
	}
	// Handoffs between the author and each target: alternations in the run.
	for _, tg := range x.Targets {
		n, last := 0, ""
		seq := append(append([]Turn{}, run...), Turn{AuthorID: x.AuthorID, Author: x.Author})
		for _, t := range seq {
			who := ""
			switch {
			case same(t, x.AuthorID, x.Author):
				who = "a"
			case same(t, tg.ID, tg.Name):
				who = "t"
			}
			if who != "" && last != "" && who != last {
				n++
			}
			if who != "" {
				last = who
			}
		}
		f.Handoffs = append(f.Handoffs, n)
	}
	// Repeats: this message against the agent messages of earlier turns in
	// the run (not the author's own messages in this same turn).
	cw := contentWords(x.Body)
	for i := len(run) - 1; i >= 0; i-- {
		if !run[i].Agent || turnOf[i] == cur {
			continue
		}
		if o := overlap(cw, contentWords(run[i].Body)); o >= set.Repeat && o > f.RepeatSim {
			f.RepeatSim, f.RepeatOf, f.RepeatAgo = o, run[i].Author, cur-turnOf[i]
		}
	}
	// Social: only thanks, agreement or reactions (and names).
	f.Social = true
	for _, w := range words(mentionRE.ReplaceAllString(x.Body, " ")) {
		if socialWords[w.w] || agreeWords[w.w] {
			continue
		}
		isName := false
		for _, a := range x.Targets {
			for _, k := range nameKeys(a.Name, a.Handle) {
				isName = isName || k == w.w
			}
		}
		if !isName {
			f.Social = false
			break
		}
	}
	return f
}

func same(t Turn, id, name string) bool {
	if id != "" && t.AuthorID != "" {
		return t.AuthorID == id
	}
	return strings.EqualFold(firstName(t.Author), firstName(name))
}

func who(agent bool, name string) string {
	if agent {
		return "Agent " + firstName(name)
	}
	return "Person " + firstName(name)
}

// handoffAskRE: the message asks for something even without a question
// mark ("Please rerun …", "Can you add …", "Review PR 43").
var handoffAskRE = regexp.MustCompile(`(?i)\b(please|pls|can you|could you|would you|let me know|tell me|send me|review|check|run|make|add|fix|implement|design|wire|point)\b`)

// HandoffPrompt asks whether the message asks the target for something.
// Code's conclusion leads, as for people's messages: "Agent Elliot asks
// Agent Tyrell: …" when there is a question mark or a request word, else
// "writes to". @mentions are dropped from the quoted text.
func HandoffPrompt(x Exchange, t Agent) Prompt {
	body := strings.TrimSpace(mentionRE.ReplaceAllString(handoffText(x.Body, t), ""))
	verb := "writes to"
	if strings.Contains(body, "?") || handoffAskRE.MatchString(body) {
		verb = "asks"
	}
	return Prompt{
		State: fmt.Sprintf("%s %s Agent %s: %s", who(x.Agent, x.Author), verb, firstName(t.Name), clip(body)),
		Questions: map[string]Question{"handoff": {Type: "choice", Instructions: "Is this a request?",
			Criteria: map[string]string{"handoff": "a request or question", "close": "a statement, reaction or thanks"}}},
	}
}

// handoffText is the part of a message the handoff question reads. Laya
// reads about 480 tokens of state, and a message is clipped to maxState, so
// a message longer than that is searched in full for the target: the
// paragraph that @mentions it, else the one that names it, else the
// message's end, where a request usually is. Agents often end a long report
// with "@tyrell please review …", and the clipped start of the report reads
// as a statement. Reading more than maxState doesn't help: the report then
// drowns out the request (agents_hackathon.json: 9/14 at 1,500 characters
// or more, 12/14 this way).
func handoffText(body string, t Agent) string {
	if len(strings.Join(strings.Fields(body), " ")) <= maxState {
		return body
	}
	paras := paragraphRE.Split(strings.TrimSpace(body), -1)
	for _, p := range paras {
		for _, m := range mentionAnyCaseRE.FindAllString(p, -1) {
			h := strings.ToLower(strings.TrimPrefix(m, "@"))
			if h, _, _ = strings.Cut(h, "/"); h == strings.ToLower(t.Handle) {
				return p
			}
		}
	}
	// No @mention: the paragraph that names the target ("ready for Tyrell
	// to review").
	nameRE := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(firstName(t.Name)) + `\b`)
	for _, p := range paras {
		if nameRE.MatchString(p) {
			return p
		}
	}
	// Not named either: the last paragraphs that fit.
	n := 0
	i := len(paras)
	for i > 0 && n+len(paras[i-1]) <= maxState {
		i--
		n += len(paras[i]) + 2
	}
	if i == len(paras) {
		i--
	}
	return strings.Join(paras[i:], "\n\n")
}

// noActionRE: the writer says there is nothing to do ("FYI …", "nothing
// else is needed from you", "no need to reply"). politeAskRE: … but asks
// anyway.
var (
	noActionRE  = regexp.MustCompile(`(?i)\b(fyi|for your information|just so you know|no action (is )?needed|nothing (else )?(is )?needed|nothing (else )?(for you|you need) to do|no need to (reply|respond|answer|do anything))\b`)
	politeAskRE = regexp.MustCompile(`(?i)\b(please|pls|can you|could you|would you)\b`)
)

// NoAction reports whether the text tells its reader there is nothing to
// do, without asking for anything.
func NoAction(text string) bool {
	return noActionRE.MatchString(text) && !strings.Contains(text, "?") && !politeAskRE.MatchString(text)
}

var (
	paragraphRE      = regexp.MustCompile(`\n[ \t]*\n`)
	mentionAnyCaseRE = regexp.MustCompile(`(?i)@[a-z0-9][a-z0-9_-]*(/[a-z0-9_-]+)?`)
)

// CirclesPrompt asks whether the agents are going in circles. The state
// leads with code's conclusions, then the exchange newest first, each line
// marked as from a person or an agent.
func CirclesPrompt(x Exchange, f ExchangeFacts) Prompt {
	var b strings.Builder
	if f.Person != "" {
		fmt.Fprintf(&b, "%d agent messages in a row since Person %s spoke. ", f.AgentRun, firstName(f.Person))
	} else {
		fmt.Fprintf(&b, "%d agent messages in a row, and no person has spoken. ", f.AgentRun)
	}
	for i, t := range x.Targets {
		if i < len(f.Handoffs) && f.Handoffs[i] >= 2 {
			fmt.Fprintf(&b, "%s and %s have passed it back and forth %d times. ", firstName(x.Author), firstName(t.Name), f.Handoffs[i])
		}
	}
	if f.RepeatOf != "" {
		fmt.Fprintf(&b, "This repeats what %s said %s. ", firstName(f.RepeatOf), ago(f.RepeatAgo))
	} else {
		b.WriteString("This says something new. ")
	}
	if f.NewArtifact {
		b.WriteString("New work was shared: a file, code, a commit or a link. ")
	} else if f.Person != "" {
		fmt.Fprintf(&b, "No new file, code or commit since %s spoke. ", firstName(f.Person))
	} else {
		b.WriteString("No new file, code or commit. ")
	}
	b.WriteString("Latest first: ")
	fmt.Fprintf(&b, "%s: %s", who(x.Agent, x.Author), short(x.Body))
	for i := len(x.Prev) - 1; i >= 0 && i >= len(x.Prev)-5; i-- {
		t := x.Prev[i]
		fmt.Fprintf(&b, " | %s: %s", who(t.Agent, t.Author), short(t.Body))
	}
	return Prompt{
		State: b.String(),
		Questions: map[string]Question{"circles": {Type: "choice", Instructions: "Is the conversation going in circles or making progress?",
			Criteria: map[string]string{"circles": "going in circles: repeating or bouncing the same thing", "progress": "making progress: new work or a new question"}}},
	}
}

func ago(n int) string {
	switch n {
	case 1:
		return "just before"
	case 2:
		return "two messages ago"
	default:
		return fmt.Sprintf("%d messages ago", n)
	}
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 160 {
		cut := 160
		for cut > 0 && !utf8Start(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

// GuardPrompts is everything to ask: "h<i>" per target, "loop" once the
// run has at least two agent messages.
func GuardPrompts(x Exchange, f ExchangeFacts) map[string]Prompt {
	b := map[string]Prompt{}
	for i, t := range x.Targets {
		b[fmt.Sprintf("h%d", i)] = HandoffPrompt(x, t)
	}
	if f.AgentRun >= 2 {
		b["loop"] = CirclesPrompt(x, f)
	}
	return b
}

// DecideGuard decides from the facts and the model's answers.
func DecideGuard(x Exchange, f ExchangeFacts, ans Answers, set GuardSettings) GuardDecision {
	set = set.withDefaults()
	d := GuardDecision{Hold: map[string]bool{}, Handoff: map[string]float64{}, Circles: -1}
	holdAll := func(verdict, why string) GuardDecision {
		for _, t := range x.Targets {
			d.Hold[t.ID] = true
		}
		d.Verdict, d.Why = verdict, why
		return d
	}
	if a, ok := ans["loop.circles"]; ok {
		d.Circles = a.P("circles")
	}
	for i, t := range x.Targets {
		if a, ok := ans[fmt.Sprintf("h%d.handoff", i)]; ok {
			d.Handoff[t.Handle] = a.P("handoff")
		}
	}
	if f.Social {
		if f.AgentRun >= 3 {
			return holdAll(Stop, "going in circles: thanks and agreement back and forth")
		}
		return holdAll(Quiet, "only thanks or agreement")
	}
	if f.RepeatOf != "" && f.AgentRun >= 3 && !f.NewArtifact {
		return holdAll(Stop, fmt.Sprintf("going in circles: repeats what %s said, with nothing new", firstName(f.RepeatOf)))
	}
	if d.Circles >= set.Circles && !f.NewArtifact {
		return holdAll(Stop, fmt.Sprintf("going in circles (P=%.2f)", d.Circles))
	}
	threshold := set.Handoff
	if f.AgentRun > 2 {
		threshold += set.HandoffStep * float64(f.AgentRun-2)
	}
	woke := 0
	for _, t := range x.Targets {
		if NoAction(handoffText(x.Body, t)) {
			d.Hold[t.ID] = true
			continue
		}
		if d.Handoff[t.Handle] < threshold {
			d.Hold[t.ID] = true
		} else {
			woke++
		}
	}
	switch {
	case woke == 0:
		d.Verdict, d.Why = Quiet, fmt.Sprintf("not a handoff (needs P≥%.2f)", threshold)
	case woke < len(x.Targets):
		d.Verdict, d.Why = Wake, "a handoff to some of them"
	default:
		d.Verdict, d.Why = Wake, "a handoff"
	}
	return d
}
