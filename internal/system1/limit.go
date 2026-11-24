package system1

import (
	"fmt"
	"regexp"
	"strings"
)

// The judgment at the hop limit (0036). When a room has it on
// (agent_hops_check, the default since 0104), an agent hand-off that the hop limit would hold is
// first judged with the whole chain as context. Code rules out what it can
// be sure of without asking the model (past the ceiling, thanks, nothing new,
// the same pair saying nearly the same thing again); Laya is asked only about
// the rest, and only a confident "the next step of real work" lets the
// hand-off through. Anything else, including System 1 being off, down, slow
// or unsure, keeps today's hold for a person. The store enforces the ceiling
// (store.HopCeiling, twice the room's limit) whatever is decided here.

// LimitSettings tune the judgment. Zero values take the defaults.
type LimitSettings struct {
	// Approve is the least P(next step) that lets a hand-off through.
	Approve float64
	// Circles holds a hand-off when the guard's P(circles) is at least this.
	Circles float64
	// Repeat is the least overlap with an earlier turn of the same pair
	// that counts as near-identical (when it brings no new file, link or
	// commit either).
	Repeat float64
	// MaxState is the most characters of state; a longer chain is
	// summarised turn by turn to fit.
	MaxState int
}

// DefaultLimit: a high bar to pass (holding is the safe side), a lower bar
// on circles than the guard's own stop, and near-identical repeats only.
var DefaultLimit = LimitSettings{Approve: 0.8, Circles: 0.55, Repeat: 0.8, MaxState: maxState}

func (s LimitSettings) withDefaults() LimitSettings {
	d := DefaultLimit
	if s.Approve > 0 {
		d.Approve = s.Approve
	}
	if s.Circles > 0 {
		d.Circles = s.Circles
	}
	if s.Repeat > 0 {
		d.Repeat = s.Repeat
	}
	if s.MaxState > 0 {
		d.MaxState = s.MaxState
	}
	return d
}

// LimitFacts are what code works out about a hand-off past the hop limit.
type LimitFacts struct {
	Hop, Limit, Ceiling int
	// Exchange are the guard's facts over the whole chain.
	Exchange ExchangeFacts
	// Turns are the chain's turns since the person last wrote (or all of
	// them when no person is in it), oldest first, this message last.
	Turns []ChainTurn
	// NearRepeat: this message says nearly what an earlier turn of the same
	// pair said, with no new file, link or commit: whose, how many turns
	// ago.
	NearRepeat string
	NearAgo    int
	// NewWorkRecent: one of the last three agent turns (this one included)
	// brought new work (an attachment, code, or a file, link, commit or PR
	// not seen earlier in the chain). Three, not two: a review round is two
	// turns, and a hand-off after an approval ("approved at 0c1d2e3, over
	// to testing") brings nothing new itself.
	NewWorkRecent bool
}

// ChainTurn is one turn of a chain: consecutive messages by one author.
type ChainTurn struct {
	Author string
	Agent  bool
	Body   string
	Work   bool // brought new work
}

// workTokenRE finds the pieces of work a message points at: links, commit
// hashes, PRs and file names.
var workTokenRE = regexp.MustCompile(`https?://\S+|\b[0-9a-f]{7,40}\b|\bpr ?#?\d+|[\w./-]+\.(md|png|svg|go|json|log|pdf|swift|ts|js|py)\b`)

// codeBlockRE finds fenced code blocks: each distinct one is a piece of work.
var codeBlockRE = regexp.MustCompile("(?s)```.*?```")

func workTokens(body string) map[string]bool {
	out := map[string]bool{}
	for _, m := range codeBlockRE.FindAllString(body, -1) {
		out["code:"+strings.Join(strings.Fields(m), " ")] = true
	}
	for _, m := range workTokenRE.FindAllString(strings.ToLower(body), -1) {
		out[strings.TrimRight(m, ".,;:)")] = true
	}
	return out
}

// newTokens reports whether a has a work token not in seen.
func newTokens(a, seen map[string]bool) bool {
	for k := range a {
		if !seen[k] {
			return true
		}
	}
	return false
}

// AnalyzeLimit works out the facts for x at hop, against the room's limit
// and ceiling. x.Prev should hold the whole chain (store.ConversationTail
// with room for it).
func AnalyzeLimit(x Exchange, hop, limit, ceiling int, set LimitSettings) LimitFacts {
	set = set.withDefaults()
	f := LimitFacts{Hop: hop, Limit: limit, Ceiling: ceiling, Exchange: AnalyzeExchange(x, GuardSettings{})}
	// The chain since the last person (keeping the person's message: it
	// says what the work is).
	start := 0
	for i := len(x.Prev) - 1; i >= 0; i-- {
		if !x.Prev[i].Agent {
			start = i
			break
		}
	}
	msgs := append(append([]Turn{}, x.Prev[start:]...), Turn{AuthorID: x.AuthorID, Author: x.Author, Agent: x.Agent, Body: x.Body, Artifact: x.Artifact})
	// Merge consecutive messages by one author into turns, and mark the
	// turns that brought work not seen before in the chain.
	seen := map[string]bool{}
	var ids []string
	for i, m := range msgs {
		toks := workTokens(m.Body)
		work := m.Artifact || newTokens(toks, seen)
		for k := range toks {
			seen[k] = true
		}
		if i > 0 && same(m, msgs[i-1].AuthorID, msgs[i-1].Author) {
			t := &f.Turns[len(f.Turns)-1]
			t.Body += "\n\n" + m.Body
			t.Work = t.Work || work
			continue
		}
		f.Turns = append(f.Turns, ChainTurn{Author: m.Author, Agent: m.Agent, Body: m.Body, Work: work})
		ids = append(ids, m.AuthorID)
	}
	n := len(f.Turns)
	for i := n - 1; i >= max(n-3, 0); i-- {
		if f.Turns[i].Agent && f.Turns[i].Work {
			f.NewWorkRecent = true
		}
	}
	// Near-identical repeats within the pair: the author or a target said
	// nearly this before, and this brings no work token they didn't.
	pair := func(i int) bool {
		t := Turn{AuthorID: ids[i], Author: f.Turns[i].Author}
		if same(t, x.AuthorID, x.Author) {
			return true
		}
		for _, tg := range x.Targets {
			if same(t, tg.ID, tg.Name) {
				return true
			}
		}
		return false
	}
	cw, toks := contentWords(x.Body), workTokens(x.Body)
	best := 0.0
	for i := n - 2; i >= 0; i-- {
		if !f.Turns[i].Agent || !pair(i) {
			continue
		}
		o := overlap(cw, contentWords(f.Turns[i].Body))
		if o >= set.Repeat && o > best && !newTokens(toks, workTokens(f.Turns[i].Body)) {
			best, f.NearRepeat, f.NearAgo = o, f.Turns[i].Author, n-1-i
		}
	}
	return f
}

// RuleOutLimit is what code holds without asking the model: "" when the
// hand-off is worth asking about.
func RuleOutLimit(f LimitFacts) string {
	switch {
	case f.Hop > f.Ceiling:
		return fmt.Sprintf("past the ceiling: %d agent turns in a row (the most is %d, twice this room's limit)", f.Hop, f.Ceiling)
	case f.Exchange.Social:
		return "only thanks or agreement"
	case !f.Exchange.NewArtifact:
		if f.Exchange.Person != "" {
			return fmt.Sprintf("no new file, code or commit since %s spoke", firstName(f.Exchange.Person))
		}
		return "no new file, code or commit in the chain"
	case !f.NewWorkRecent:
		return "nothing new in the last three agent turns"
	case f.NearRepeat != "":
		return fmt.Sprintf("repeats what %s said %s, with nothing new", firstName(f.NearRepeat), ago(f.NearAgo))
	}
	return ""
}

// ChainState is the chain as Laya reads it: code's conclusions first, then
// the turns newest first. When it doesn't fit in max characters, each turn
// is summarised (its first sentence, shorter and shorter, marked when it
// brought new work), and as a last resort the oldest turns after the first
// are left out (the first, usually the person's request, is kept). how says which was needed: "whole",
// "summarised" or "summarised, N turns left out".
func ChainState(x Exchange, f LimitFacts, maxLen int) (state, how string) {
	var head strings.Builder
	fmt.Fprintf(&head, "%s hands off to %s at agent turn %d in a row; this room allows %d. ", who(x.Agent, x.Author), targetNames(x), f.Hop, f.Limit)
	work := 0
	for _, t := range f.Turns {
		if t.Agent && t.Work {
			work++
		}
	}
	fmt.Fprintf(&head, "%d of %d agent turns brought new work (a file, code, a commit or a link). ", work, agentTurns(f.Turns))
	for i, t := range x.Targets {
		if i < len(f.Exchange.Handoffs) && f.Exchange.Handoffs[i] >= 2 {
			fmt.Fprintf(&head, "%s and %s have passed it back and forth %d times. ", firstName(x.Author), firstName(t.Name), f.Exchange.Handoffs[i])
		}
	}
	head.WriteString("Latest first: ")
	line := func(t ChainTurn, n int) string {
		s := who(t.Agent, t.Author) + ": "
		if n == 0 {
			s += short(t.Body)
		} else {
			s += summarize(t.Body, n)
		}
		if n > 0 && t.Work {
			s += " [new work]"
		}
		return s
	}
	build := func(n, drop int) string {
		var parts []string
		for i := len(f.Turns) - 1; i > drop; i-- {
			parts = append(parts, line(f.Turns[i], n))
		}
		if drop > 0 {
			parts = append(parts, fmt.Sprintf("(%d earlier turns left out)", drop))
		}
		// The first turn (usually the person's request) says what the work
		// is: it keeps a fuller summary.
		first := n
		if n > 0 && !f.Turns[0].Agent {
			first = max(n, 100)
		}
		parts = append(parts, line(f.Turns[0], first))
		return head.String() + strings.Join(parts, " | ")
	}
	if s := build(0, 0); len(s) <= maxLen {
		return s, "whole"
	}
	for _, n := range []int{100, 60} {
		if s := build(n, 0); len(s) <= maxLen {
			return s, "summarised"
		}
	}
	for drop := 1; drop < len(f.Turns)-1; drop++ {
		if s := build(60, drop); len(s) <= maxLen {
			return s, fmt.Sprintf("summarised, %d turns left out", drop)
		}
	}
	s := build(60, max(len(f.Turns)-2, 0))
	return clipTo(s, maxLen), "summarised, clipped"
}

func agentTurns(ts []ChainTurn) int {
	n := 0
	for _, t := range ts {
		if t.Agent {
			n++
		}
	}
	return n
}

func targetNames(x Exchange) string {
	var names []string
	for _, t := range x.Targets {
		names = append(names, "Agent "+firstName(t.Name))
	}
	if len(names) == 0 {
		return "nobody"
	}
	return strings.Join(names, " and ")
}

var sentenceEndRE = regexp.MustCompile(`[.!?](\s|$)`)

// summarize is one turn in at most n characters: its first sentence, with
// @mentions dropped.
func summarize(body string, n int) string {
	s := strings.Join(strings.Fields(mentionRE.ReplaceAllString(body, "")), " ")
	if loc := sentenceEndRE.FindStringIndex(s); loc != nil {
		s = s[:loc[0]+1]
	}
	return clipTo(s, n)
}

func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - len("…")
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// LimitPrompt asks whether the hand-off past the limit is the next step of
// real work. It is asked in the guard's batch, under the key "limit".
func LimitPrompt(x Exchange, f LimitFacts, set LimitSettings) (Prompt, string) {
	set = set.withDefaults()
	state, how := ChainState(x, f, set.MaxState)
	return Prompt{
		State: state,
		Questions: map[string]Question{"next": {Type: "choice", Instructions: "Is the latest hand-off the next step of real work, or are the agents going in circles?",
			Criteria: map[string]string{"yes": "the next step of real work: new work to review, fix or test", "no": "going in circles: repeating, stalling or making things up"}}},
	}, how
}

// LimitDecision is whether a hand-off may go past the hop limit.
type LimitDecision struct {
	Extend bool
	Why    string
	P      float64 // P(next step), -1 when not asked
}

// DecideLimit decides from the facts, the guard's decision on the same
// message and the answers (the guard's batch, with "limit.next").
// Everything but a confident "next step" holds.
func DecideLimit(f LimitFacts, g GuardDecision, ans Answers, set LimitSettings) LimitDecision {
	set = set.withDefaults()
	d := LimitDecision{P: -1}
	if why := RuleOutLimit(f); why != "" {
		d.Why = why
		return d
	}
	if g.Verdict != Wake {
		d.Why = "guard: " + g.Why
		return d
	}
	if g.Circles >= set.Circles {
		d.Why = fmt.Sprintf("may be going in circles (P=%.2f)", g.Circles)
		return d
	}
	a, ok := ans["limit.next"]
	if !ok {
		d.Why = "System 1 did not answer"
		return d
	}
	d.P = a.P("yes")
	if d.P < set.Approve {
		d.Why = fmt.Sprintf("not sure it's the next step (P=%.2f, needs %.2f)", d.P, set.Approve)
		return d
	}
	d.Extend, d.Why = true, fmt.Sprintf("the next step of real work (P=%.2f)", d.P)
	return d
}
