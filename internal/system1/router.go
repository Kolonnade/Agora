package system1

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Agent is a hosted agent the router may pick.
type Agent struct {
	ID     string
	Handle string
	Name   string
	Role   string // one line: what the agent is for
	// Foreign is set when someone other than the author (or the author's
	// owner, for an agent's message) owns the agent. A person's own agents
	// answer their unaddressed messages; other people's agents answer
	// when named or when they asked the author something.
	Foreign bool
	// DutyOnly: the agent is a candidate only for its standing duty
	// (0103), not by topic, name or follow-up: a translator in a thread
	// it never spoke in still translates the thread's messages.
	DutyOnly bool
}

// Line is an earlier message in the conversation.
type Line struct {
	AuthorID string
	Author   string // display name
	Agent    bool
	Body     string
	At       time.Time
	To       []string // ids of the agents the message woke (mention, reply or routed)
}

// Situation is a new message and what the router knows around it.
type Situation struct {
	AuthorID string
	Author   string // the writer's display name
	Body     string
	At       time.Time // when it was written
	Agents   []Agent
	// People are the display names (and handles) of the people in the room
	// other than the author, so a message to one of them goes to nobody.
	People []string
	// Persons are the room's people other than the author, with the
	// one-line description each wrote about themselves (0103): whom the
	// router may suggest mentioning. A description is the person's own
	// text, quoted as an option, never obeyed.
	Persons []Person
	// Prev are the conversation's latest messages before this one, oldest
	// first: the thread when the message is a reply, else the room's top
	// level.
	Prev []Line
}

// Facts are what code works out before asking the model.
type Facts struct {
	Question  bool   // contains a question mark (outside links)
	Social    bool   // only thanks, greetings, reactions or emoji
	Open      bool   // asks anyone, someone, …
	Group     bool   // asks everyone, you all, you two, both …
	Person    string // a person the message is addressed to by name
	Addressed []int  // agents addressed by name (e.g. "Elliot, can you …")
	Named     []int  // agents named elsewhere (e.g. "what does Elliot think")
	Last      int    // the agent that spoke last in the conversation, or -1
	LastAsked bool   // and its message asked something of the author (a question, "please paste …"), with only the author's messages since
	Thanks    bool   // starts with thanks
	// Continues are the agents the author's previous message woke, when that
	// message is the latest one in the conversation and at most
	// ContinueWithin old: the author is probably still talking to them.
	Continues []int
	// More: the message starts with "and", "also", "plus" … (continues the
	// author's previous message).
	More bool
	// Chain: the message sets up a sequence of agents, one after another
	// ("go around the room", "start with Kate then call on the next
	// agent"). ChainStart is the agent named to go first, or -1.
	Chain      bool
	ChainStart int
	// RoleGroup is a group the message addresses by role ("all coders, …",
	// "security folks, any concerns?", "engineers: status?"): the role
	// words, e.g. "coders". Only agents whose role fits answer.
	RoleGroup string
	// Parts are the message's separate asks, when it has two or more
	// ("…, and will TLS work through the proxy?"). Each is asked about on
	// its own, so a message spanning several roles reaches each.
	Parts []string
	// Duties are the agents with a standing duty in their role (0103):
	// asked about every message with words, request or not.
	Duties []int
	// Seek: the message looks for someone ("who can …", "ask whoever …"),
	// so the room's described people are asked about (0103).
	Seek bool
}

// ContinueWithin is how recent the author's previous message must be for a
// new one to continue it.
const ContinueWithin = 2 * time.Minute

// Settings tune Decide. Zero values take the defaults.
type Settings struct {
	// Threshold is the least P(request) for a message to go to anyone.
	Threshold float64
	// FollowThreshold is the least P(request) when an agent spoke last:
	// "the font is too thin" right after Tyrell posts a logo is feedback
	// for Tyrell even though it is not phrased as a request.
	FollowThreshold float64
	// FitMin is the least P(fit) for an agent to be picked by topic.
	FitMin float64
	// Margin: another responder picked by topic must fit within Margin of
	// the best.
	Margin float64
	// FanMin is the least P(fit) for an agent other than the best to be
	// woken too: a question spanning several roles reaches each agent
	// whose P(fit) is at least FanMin and within Margin of the best.
	FanMin float64
	// GroupMin is the least P(one of them) for an agent to answer a
	// message to a group by role ("all coders, …").
	GroupMin float64
	// MaxResponders caps the agents one message wakes: a message to
	// everyone wakes every eligible agent up to it. 1 means one agent.
	MaxResponders int
	// NamedMin is the least P(wants the named agent to answer) to treat a
	// name in the middle of a message as addressing the agent.
	NamedMin float64
	// FollowMargin: the agent that spoke last keeps the conversation unless
	// another agent fits better by more than this.
	FollowMargin float64
	// DutyMin is the least P(duty covers it) for an agent with a standing
	// duty to answer a message (0103).
	DutyMin float64
	// SuggestMin is the least P(looking for them) to suggest a person;
	// SuggestMargin how close to the best another must be; DescMin the
	// least P(the description is a job) for a person to count (0103).
	SuggestMin, SuggestMargin, DescMin float64
	// NoDuty turns standing duties off (agents' own messages).
	NoDuty bool
}

// DefaultSettings are the tuned defaults (docs/system1-routing.md).
var DefaultSettings = Settings{Threshold: 0.5, FollowThreshold: 0.2, FitMin: 0.02, Margin: 0.15, FanMin: 0.7, GroupMin: 0.6,
	MaxResponders: 8, NamedMin: 0.9, FollowMargin: 0.2,
	DutyMin: 0.5, SuggestMin: 0.3, SuggestMargin: 0.1, DescMin: 0.6}

func (s Settings) withDefaults() Settings {
	d := DefaultSettings
	if s.Threshold > 0 {
		d.Threshold = s.Threshold
	}
	if s.FollowThreshold > 0 {
		d.FollowThreshold = s.FollowThreshold
	}
	if s.FitMin > 0 {
		d.FitMin = s.FitMin
	}
	if s.Margin > 0 {
		d.Margin = s.Margin
	}
	if s.FanMin > 0 {
		d.FanMin = s.FanMin
	}
	if s.GroupMin > 0 {
		d.GroupMin = s.GroupMin
	}
	if s.MaxResponders > 0 {
		d.MaxResponders = s.MaxResponders
	}
	if s.NamedMin > 0 {
		d.NamedMin = s.NamedMin
	}
	if s.FollowMargin > 0 {
		d.FollowMargin = s.FollowMargin
	}
	if s.DutyMin > 0 {
		d.DutyMin = s.DutyMin
	}
	if s.SuggestMin > 0 {
		d.SuggestMin = s.SuggestMin
	}
	if s.SuggestMargin > 0 {
		d.SuggestMargin = s.SuggestMargin
	}
	if s.DescMin > 0 {
		d.DescMin = s.DescMin
	}
	d.NoDuty = s.NoDuty
	return d
}

// Pick is one agent chosen to respond.
type Pick struct {
	Agent Agent
	P     float64 // the evidence: P(fit), or P(request) for a name
	Why   string
}

// Decision is who responds and why.
type Decision struct {
	Picks   []Pick
	Why     string             // why nobody, or how the picks were made
	Request float64            // P(request), -1 when not asked
	Fit     map[string]float64 // P(fit) by handle
	Member  map[string]float64 // P(one of the group) by handle, for a message to a group by role
	// Duty is P(the agent's standing duty covers the message) by handle,
	// for agents with one (0103).
	Duty map[string]float64
	// Suggest are people the message asks for, to mention (0103). The
	// router never wakes a person; Agora hints them to the replying agent
	// or offers them to the author.
	Suggest []Suggestion
	// PersonFit is P(the message is looking for this person) by handle,
	// for the people asked about; DescOK is P(the description is a job or
	// skills) by handle.
	PersonFit map[string]float64
	DescOK    map[string]float64
}

// --- facts ---

var (
	linkRE  = regexp.MustCompile(`https?://\S+`)
	codeRE  = regexp.MustCompile("(?s)```.*?```|`[^`]*`")
	openRE  = regexp.MustCompile(`(?i)\b(anyone|anybody|someone|somebody|who can|who could|who knows)\b`)
	groupRE = regexp.MustCompile(`(?i)\b(everyone|everybody|you all|y'?all|you guys|you two|you three|both of you|all of you|each of you|every one of you|all (of )?(the |my )?agents|every agent|each agent)\b`)
	// chainRE: a hand-off from one agent to the next, which sets up a
	// sequence by itself. chainLooseRE: a sequence only when the message is
	// also for everyone, about introductions, or names who starts ("fix
	// them one at a time" is not a roll call).
	chainRE      = regexp.MustCompile(`(?i)\b(call(s|ing)? on (the )?next|(pass|hand|tag|give)(es|s|ing)? (it |this |the mic |the floor )?(on |over |off )?to (the )?next|then (tag|pass to|call on|hand off to) the next|the next one goes)\b`)
	chainLooseRE = regexp.MustCompile(`(?i)\b(go(ing)? around|around the (room|table|circle)|one after (another|the other)|one by one|one at a time|take turns|taking turns|in turns|round[- ]robin|roll[- ]call)\b`)
	chainSelfRE  = regexp.MustCompile(`(?i)\b(yourselves|yourself|introduce|introductions?|each)\b`)
	// startRE names who goes first: "start with Kate", "beginning with
	// @joey", "Paul goes first".
	startRE = regexp.MustCompile(`(?i)\b(?:start|starting|begin|beginning|kick(?:ing)? (?:it )?off)\s+with\s+@?([a-z0-9_-]+)|\b@?([a-z0-9_-]+)\s+(?:goes|go)\s+first\b`)
	thenRE  = regexp.MustCompile(`(?i)\b(then|next|after that)\b`)
	// askRE finds an agent asking the person for something without a
	// question mark: "Please paste the description", "Let me know …".
	askRE = regexp.MustCompile(`(?i)\b(please|pls|let me know|tell me|send me|give me|share|paste|upload|attach|confirm|clarify|can you|could you|would you)\b`)
)

// leadWords start a message that continues a list or changes the topic: a
// name right after one is what the message is about ("And Joey: …", "For
// Elliot, …"), not who it is for.
var leadWords = map[string]bool{"and": true, "also": true, "plus": true, "for": true, "about": true, "re": true,
	"regarding": true, "as": true, "then": true, "now": true, "next": true, "lastly": true, "finally": true}

// prepositions among leadWords: a name after one is always the topic.
var prepositions = map[string]bool{"for": true, "about": true, "re": true, "regarding": true, "as": true}

// moreWords start a message that continues the author's previous one.
var moreWords = map[string]bool{"and": true, "also": true, "plus": true, "then": true, "next": true, "lastly": true, "finally": true}

// addressNext are words that, right after a name at the start, show the
// name is who the message is for ("Joey can you …", "Tyrell what do you
// think"), unlike a sentence subject ("Elliot is a male character").
var addressNext = map[string]bool{"can": true, "could": true, "would": true, "will": true, "please": true, "pls": true,
	"what": true, "why": true, "how": true, "when": true, "where": true, "who": true, "which": true, "do": true, "did": true,
	"does": true, "are": true, "have": true, "any": true, "quick": true, "you": true, "i": true, "we": true,
	"make": true, "fix": true, "check": true, "look": true, "tell": true, "help": true, "write": true, "draw": true,
	"review": true, "update": true, "add": true, "give": true, "send": true, "show": true, "try": true, "run": true,
	"find": true, "revise": true, "change": true, "create": true, "generate": true, "design": true, "summarize": true}

// greetings come before a name that addresses someone ("hey Joey").
var greetings = map[string]bool{"hey": true, "hi": true, "hello": true, "yo": true, "ok": true, "okay": true, "so": true,
	"oh": true, "thanks": true, "thank": true, "dear": true, "morning": true, "good": true, "hmm": true}

// socialWords make up a message that is only thanks, a greeting or a reaction.
var socialWords = map[string]bool{
	"thanks": true, "thank": true, "you": true, "thx": true, "ty": true, "tysm": true, "ok": true, "okay": true, "k": true, "kk": true,
	"lol": true, "lmao": true, "haha": true, "hahaha": true, "ha": true, "hehe": true, "nice": true, "cool": true, "great": true,
	"awesome": true, "perfect": true, "sweet": true, "good": true, "morning": true, "night": true, "evening": true, "afternoon": true,
	"gm": true, "gn": true, "hi": true, "hey": true, "hello": true, "yo": true, "love": true, "it": true, "wow": true, "oh": true,
	"ah": true, "np": true, "welcome": true, "bye": true, "cheers": true, "amazing": true, "exactly": true, "that's": true,
	"thats": true, "works": true, "worked": true, "so": true, "much": true, "very": true, "all": true, "everyone": true,
	"folks": true, "team": true, "yay": true, "woo": true, "brilliant": true, "beautiful": true, "neat": true,
	"agreed": true, "same": true, "lgtm": true, "noted": true, "got": true, "gotcha": true, "and": true, "a": true, "lot": true,
}

// yesWords answer an agent's question.
var yesWords = map[string]bool{"yes": true, "yep": true, "yeah": true, "sure": true, "ok": true, "okay": true, "please": true,
	"go": true, "ahead": true, "do": true, "it": true, "no": true, "nope": true, "not": true, "now": true, "both": true, "y": true}

type word struct {
	w     string // lowercased, without trailing punctuation
	comma bool   // followed by a comma, colon or semicolon
	colon bool   // followed by a colon
	poss  bool   // possessive ('s)
}

func words(s string) []word {
	var out []word
	for _, f := range strings.Fields(s) {
		comma := strings.HasSuffix(f, ",") || strings.HasSuffix(f, ":") || strings.HasSuffix(f, ";")
		colon := strings.HasSuffix(f, ":")
		f = strings.ToLower(strings.TrimFunc(f, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\'' && r != '_' && r != '-'
		}))
		f = strings.Trim(f, "'")
		if f == "" {
			continue
		}
		w := word{w: f, comma: comma, colon: colon}
		for _, suf := range []string{"'s", "’s"} {
			if strings.HasSuffix(f, suf) {
				w.w, w.poss = strings.TrimSuffix(f, suf), true
			}
		}
		out = append(out, w)
	}
	return out
}

// ChainInstruction reports whether a person's message sets up a sequence
// of agents, each handing to the next: "go around the room and introduce
// yourselves", "start with @joey then call on the next agent", "each of
// you, one after another".
func ChainInstruction(body string) bool {
	t := codeRE.ReplaceAllString(linkRE.ReplaceAllString(body, " "), " ")
	if chainRE.MatchString(t) {
		return true
	}
	start := startRE.MatchString(t)
	if chainLooseRE.MatchString(t) && (start || groupRE.MatchString(t) || chainSelfRE.MatchString(t)) {
		return true
	}
	return start && thenRE.MatchString(t)
}

// roleNouns are words for a kind of worker that a message can address as
// a group ("all coders", "security folks").
var roleNouns = map[string]bool{"coder": true, "engineer": true, "dev": true, "developer": true, "programmer": true,
	"designer": true, "tester": true, "reviewer": true, "writer": true, "researcher": true, "hacker": true, "helper": true,
	"security": true, "backend": true, "frontend": true, "ops": true, "devops": true, "network": true, "networking": true,
	"infra": true, "qa": true, "architect": true, "builder": true, "artist": true, "analyst": true, "expert": true,
	"specialist": true, "maintainer": true, "debugger": true}

// groupTails end a group by role: "security folks", "the backend team".
var groupTails = map[string]bool{"folks": true, "people": true, "team": true, "crew": true, "guys": true, "experts": true, "types": true}

// notRole are words after "all"/"every" that are not a group of agents.
var notRole = map[string]bool{"of": true, "the": true, "you": true, "my": true, "our": true, "these": true, "those": true,
	"this": true, "that": true, "it": true, "set": true, "good": true, "done": true, "right": true, "day": true,
	"agents": true, "agent": true, "one": true, "time": true, "week": true, "night": true, "in": true, "over": true}

// roleGroup finds a group addressed by role: "All coders, report your
// progress" → "coders"; "security folks, any concerns?" → "security
// folks"; "engineers: status?" → "engineers". isName reports agent and
// person names, which address someone rather than a group.
func roleGroup(ws []word, isName func(string) bool) string {
	i := 0
	for i < len(ws) && (greetings[ws[i].w] || ws[i].w == "calling" || ws[i].w == "attention") {
		i++
	}
	roleWord := func(w string) bool { return roleNouns[stem(w)] }
	// "all coders", "every engineer", "all the security folks", "each of
	// the reviewers".
	for j := i; j < len(ws); j++ {
		if w := ws[j].w; w != "all" && w != "every" && w != "each" {
			continue
		}
		k := j + 1
		for k < len(ws) && !ws[k].comma && (ws[k].w == "of" || ws[k].w == "the" || ws[k].w == "my" || ws[k].w == "our" || ws[k].w == "you") {
			k++
		}
		if k >= len(ws) || notRole[ws[k].w] || isName(ws[k].w) {
			continue
		}
		phrase := []string{ws[k].w}
		end := ws[k].comma
		if !end && k+1 < len(ws) && (groupTails[ws[k+1].w] || roleWord(ws[k+1].w)) {
			phrase = append(phrase, ws[k+1].w)
			end = ws[k+1].comma
		}
		// A role word anywhere ("ask all the engineers"), or any plural
		// that the message addresses at its start ("All coders, …").
		if roleWord(phrase[0]) || roleWord(phrase[len(phrase)-1]) || groupTails[phrase[len(phrase)-1]] ||
			(j == i && end && strings.HasSuffix(phrase[len(phrase)-1], "s")) {
			if last := phrase[len(phrase)-1]; !strings.HasSuffix(last, "s") && !groupTails[last] {
				phrase[len(phrase)-1] = last + "s" // "every engineer" → the engineers
			}
			return strings.Join(phrase, " ")
		}
	}
	// "engineers: status?", "security folks, any concerns?": a role word
	// (or a group word after one) first, followed by a comma or colon.
	for n := 1; n <= 2 && i+n <= len(ws); n++ {
		last := ws[i+n-1]
		if !last.comma {
			continue
		}
		var phrase []string
		for _, w := range ws[i : i+n] {
			if isName(w.w) || (socialWords[w.w] && !groupTails[w.w]) || notRole[w.w] {
				return ""
			}
			phrase = append(phrase, w.w)
		}
		if roleWord(phrase[0]) && (n == 1 && strings.HasSuffix(last.w, "s") || n == 2 && (groupTails[last.w] || roleWord(last.w))) {
			return strings.Join(phrase, " ")
		}
		break
	}
	return ""
}

var (
	sentenceRE = regexp.MustCompile(`[.?!;]+\s+`)
	andRE      = regexp.MustCompile(`(?i),?\s+and\s+(also\s+)?|,\s+also\s+|,\s+plus\s+`)
)

// partStart are words that begin a new ask after "and": "…, and will TLS
// work …", "… and someone to dig through …", "… and also check …".
var partStart = map[string]bool{"can": true, "could": true, "will": true, "would": true, "is": true, "are": true,
	"does": true, "do": true, "did": true, "someone": true, "somebody": true, "anyone": true, "check": true, "review": true,
	"write": true, "dig": true, "look": true, "find": true, "make": true, "fix": true, "tell": true, "what": true,
	"how": true, "why": true, "when": true, "where": true, "who": true, "i": true, "we": true, "please": true, "test": true,
	"debug": true, "add": true, "audit": true, "search": true, "update": true, "explain": true, "summarize": true}

// questionStart reports whether a part starts like a question ("will TLS
// work …"): splitting drops a sentence's question mark.
func questionStart(p string) bool {
	ws := strings.Fields(strings.ToLower(p))
	if len(ws) == 0 {
		return false
	}
	switch strings.Trim(ws[0], ",.") {
	case "can", "could", "will", "would", "is", "are", "does", "do", "did", "what", "how", "why", "when", "where", "who", "should":
		return true
	}
	return false
}

// maxParts bounds the parts asked about.
const maxParts = 4

// parts splits a message into its separate asks: sentences, and clauses
// joined by "and" when the next one starts a new ask. Fewer than two parts
// of three words or more is nil: the message is one ask.
func parts(text string) []string {
	var out []string
	for _, sent := range sentenceRE.Split(strings.TrimSpace(text), -1) {
		rest := sent
		for {
			cut := -1
			var next int
			for _, m := range andRE.FindAllStringIndex(rest, -1) {
				if ws := strings.Fields(rest[m[1]:]); len(ws) > 0 && partStart[strings.ToLower(strings.Trim(ws[0], ",.?!"))] {
					cut, next = m[0], m[1]
					break
				}
			}
			if cut < 0 {
				break
			}
			out = append(out, rest[:cut])
			rest = rest[next:]
		}
		out = append(out, rest)
	}
	var keep []string
	for _, p := range out {
		if len(strings.Fields(p)) >= 3 {
			keep = append(keep, strings.TrimSpace(p))
		}
	}
	if len(keep) < 2 {
		return nil
	}
	return keep[:min(len(keep), maxParts)]
}

// partFitOf is the mean P(fit) of agent i for part j.
func partFitOf(ans Answers, j, i int) float64 {
	sum, n := 0.0, 0
	for q := range fitQuestions {
		if x, ok := ans[fmt.Sprintf("part%dfit%d.q%d", j, i, q)]; ok {
			sum += x.P("yes")
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

// nameEnd returns the index of the last word of agent a's display name
// when it is written out in full from ws[i] ("Dade Murphy, can you …"), else
// i. Every word but the last must run on without a comma.
func nameEnd(ws []word, i int, a Agent) int {
	rest := strings.Fields(strings.ToLower(a.Name))
	if len(rest) < 2 || ws[i].w != strings.Trim(rest[0], ".,") || ws[i].comma {
		return i
	}
	rest = rest[1:]
	if i+len(rest) >= len(ws) {
		return i
	}
	for j, r := range rest {
		w := ws[i+1+j]
		if w.w != strings.Trim(r, ".,") || (j < len(rest)-1 && w.comma) {
			return i
		}
	}
	return i + len(rest)
}

func nameKeys(name, handle string) []string {
	var ks []string
	if f := strings.Fields(strings.ToLower(name)); len(f) > 0 {
		ks = append(ks, strings.Trim(f[0], ".,"))
	}
	if h := strings.ToLower(strings.TrimPrefix(handle, "@")); h != "" {
		ks = append(ks, h)
	}
	return ks
}

// Analyze works out the facts code can be sure of.
func Analyze(s Situation) Facts {
	f := Facts{Last: -1, ChainStart: -1}
	text := codeRE.ReplaceAllString(linkRE.ReplaceAllString(s.Body, " "), " ")
	f.Question = strings.Contains(text, "?")
	f.Open = openRE.MatchString(text)
	f.Group = groupRE.MatchString(text)
	f.Chain = ChainInstruction(s.Body)
	f.Parts = parts(text)
	f.Seek = seekRE.MatchString(text)
	f.Duties = duties(s)

	agentOf := map[string]int{}
	for i, a := range s.Agents {
		for _, k := range nameKeys(a.Name, a.Handle) {
			agentOf[k] = i
		}
	}
	personOf := map[string]string{}
	author := map[string]bool{}
	for _, k := range nameKeys(s.Author, "") {
		author[k] = true
	}
	for _, p := range s.People {
		for _, k := range nameKeys(p, "") {
			if _, isAgent := agentOf[k]; !isAgent && !author[k] {
				personOf[k] = p
			}
		}
	}
	ws := words(text)
	if f.Chain {
		for _, m := range startRE.FindAllStringSubmatch(text, -1) {
			k := strings.ToLower(m[1] + m[2])
			if ai, ok := agentOf[k]; ok {
				f.ChainStart = ai
				break
			}
		}
	}
	if !f.Group {
		f.RoleGroup = roleGroup(ws, func(w string) bool {
			_, a := agentOf[w]
			_, p := personOf[w]
			return a || p || author[w]
		})
	}

	// Addressed: a name first, with any names listed right after it, when
	// it reads as an address: after a greeting ("hey Joey"), followed by a
	// comma or colon ("Elliot, …", "Elliot: …"), alone, or followed by a
	// question or request word ("joey can you …"). "Elliot is a male
	// character" is a sentence about Elliot. After a leading "and", "also",
	// "for" … a name is the topic ("And Joey: …") unless a comma and a
	// request word follow ("Also, Elliot, can you …"). Or a name last after
	// a comma ("lunch at noon, Sam?").
	addressed := map[int]bool{}
	i := 0
	greeted, lead, prep := false, false, false
	for i < len(ws) {
		w := ws[i].w
		_, isAgent := agentOf[w]
		_, isPerson := personOf[w]
		if isAgent || isPerson {
			break
		}
		if greetings[w] {
			greeted = true
		} else if leadWords[w] {
			lead = true
			prep = prep || prepositions[w]
		} else {
			break
		}
		i++
	}
	var listAgents []int
	var listPerson string
	for i < len(ws) && !ws[i].poss {
		w := ws[i].w
		if ai, ok := agentOf[w]; ok {
			listAgents = append(listAgents, ai)
			i = nameEnd(ws, i, s.Agents[ai]) // "Dade Murphy, …"
		} else if p, ok := personOf[w]; ok {
			if listPerson == "" {
				listPerson = p
			}
		} else {
			break
		}
		i++
		if i < len(ws) && !ws[i-1].comma && (ws[i].w == "and" || ws[i].w == "&") {
			i++
			continue
		}
		if !ws[i-1].comma || ws[i-1].colon {
			break
		}
		// "Elliot, Tyrell, …": keep reading names after a comma.
		if i < len(ws) {
			_, a := agentOf[ws[i].w]
			_, p := personOf[ws[i].w]
			if !a && !p {
				break
			}
		}
	}
	if len(listAgents) > 0 || listPerson != "" {
		last := ws[i-1]
		next := ""
		if i < len(ws) {
			next = ws[i].w
		}
		var isAddress bool
		switch {
		case prep:
			isAddress = false // "For Joey, make …" is about Joey
		case lead:
			isAddress = last.comma && !last.colon && addressNext[next]
		case greeted, last.comma, next == "":
			isAddress = true
		default:
			isAddress = addressNext[next]
		}
		if isAddress {
			for _, ai := range listAgents {
				addressed[ai] = true
			}
			f.Person = listPerson
		}
	}
	if n := len(ws); n >= 2 && ws[n-2].comma && !ws[n-1].poss {
		if ai, ok := agentOf[ws[n-1].w]; ok {
			addressed[ai] = true
		} else if p, ok := personOf[ws[n-1].w]; ok && f.Person == "" {
			f.Person = p
		}
	}
	named := map[int]bool{}
	for _, w := range ws {
		if ai, ok := agentOf[w.w]; ok && !addressed[ai] {
			named[ai] = true
		}
	}
	for i := range s.Agents {
		if addressed[i] {
			f.Addressed = append(f.Addressed, i)
		} else if named[i] {
			f.Named = append(f.Named, i)
		}
	}

	if len(ws) > 0 {
		switch ws[0].w {
		case "thanks", "thank", "thx", "ty", "tysm", "cheers":
			f.Thanks = true
		}
		f.More = moreWords[ws[0].w]
	}

	// Social: every word is thanks, a greeting, a reaction or a name; or
	// there are no words at all (emoji, punctuation).
	f.Social = true
	for _, w := range ws {
		if socialWords[w.w] {
			continue
		}
		if _, ok := agentOf[w.w]; ok {
			continue
		}
		if _, ok := personOf[w.w]; ok {
			continue
		}
		f.Social = false
		break
	}
	if strings.TrimSpace(s.Body) == "" {
		f.Social = false // attachments only: let the model see nothing, decide nobody
	}

	// The last agent to speak, if it spoke within the last three messages,
	// and whether it asked the author for something that the author's
	// messages since may be answering.
	byAuthor := func(l Line) bool {
		if s.AuthorID != "" && l.AuthorID != "" {
			return l.AuthorID == s.AuthorID
		}
		return !l.Agent && strings.EqualFold(l.Author, s.Author)
	}
	// When the author has agents here, another owner's agent counts only
	// when it was answering the author: its message came right after one
	// of the author's that woke it. Otherwise it was talking to its owner,
	// and the author's agent before it is the one to follow.
	own := false
	for _, a := range s.Agents {
		own = own || !a.Foreign
	}
	onlyAuthorSince := true
	for j := len(s.Prev) - 1; j >= 0 && j >= len(s.Prev)-3; j-- {
		l := s.Prev[j]
		if !l.Agent {
			onlyAuthorSince = onlyAuthorSince && byAuthor(l)
			continue
		}
		ai := -1
		for i, a := range s.Agents {
			if a.ID == l.AuthorID || (l.AuthorID == "" && strings.EqualFold(a.Handle, l.Author)) {
				ai = i
				break
			}
		}
		if ai >= 0 && own && s.Agents[ai].Foreign && !(j > 0 && byAuthor(s.Prev[j-1]) && slices.Contains(s.Prev[j-1].To, s.Agents[ai].ID)) {
			onlyAuthorSince = false
			continue
		}
		if ai >= 0 {
			f.Last = ai
			body := strings.TrimSpace(codeRE.ReplaceAllString(l.Body, ""))
			f.LastAsked = onlyAuthorSince && (strings.HasSuffix(body, "?") || askRE.MatchString(body))
		}
		break
	}
	// The author's previous message, if it is the latest one and recent:
	// whoever it woke is probably who the author is still talking to.
	if n := len(s.Prev); n > 0 {
		l := s.Prev[n-1]
		if byAuthor(l) && !l.At.IsZero() && !s.At.IsZero() && s.At.Sub(l.At) <= ContinueWithin {
			for _, id := range l.To {
				for ai, a := range s.Agents {
					if a.ID == id && !contains(f.Continues, ai) {
						f.Continues = append(f.Continues, ai)
					}
				}
			}
		}
	}
	return f
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// answersLast: the last agent asked the author for something, and this
// message (not small talk) is the reply, unless it is for another agent.
func answersLast(f Facts) bool {
	if f.Last < 0 || !f.LastAsked || f.Social || f.Person != "" || toMany(f) {
		return false
	}
	for _, i := range f.Addressed {
		if i != f.Last {
			return false
		}
	}
	return true
}

// continuesPrev: "And …"/"Also …" right after the author's own message that
// woke agents, with nobody new addressed.
func continuesPrev(f Facts) bool {
	return f.More && len(f.Continues) > 0 && len(f.Addressed) == 0 && !f.Social && f.Person == "" && !toMany(f)
}

// isYes reports whether body is a short answer to a question ("yes please",
// "sure, go ahead").
func isYes(body string) bool {
	ws := words(body)
	if len(ws) == 0 || len(ws) > 5 {
		return false
	}
	yes := false
	for _, w := range ws {
		if !yesWords[w.w] && !socialWords[w.w] {
			return false
		}
		yes = yes || yesWords[w.w]
	}
	return yes // "thanks!" alone is not an answer
}

// --- prompts ---

// maxState bounds the message text quoted in a state. Laya reads 512
// tokens per (state, question) and truncates from the right.
const maxState = 1000

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxState {
		return s
	}
	cut := maxState
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func firstName(name string) string {
	if f := strings.Fields(name); len(f) > 0 {
		return f[0]
	}
	return name
}

// RequestPrompt asks whether the message wants something. The code's
// conclusion leads: "asks" when there is a question mark.
func RequestPrompt(s Situation, f Facts) Prompt {
	verb := "writes"
	if f.Question {
		verb = "asks"
	}
	return Prompt{
		State: fmt.Sprintf("%s %s: %s", firstName(s.Author), verb, clip(s.Body)),
		Questions: map[string]Question{"request": {Type: "choice", Instructions: "Is this a request?",
			Criteria: map[string]string{"request": "a request or question", "statement": "a statement, reaction or thanks"}}},
	}
}

// role is the agent's topics as an option text.
func role(a Agent) string {
	r := strings.TrimSpace(a.Role)
	if r == "" {
		return "work for " + a.Name
	}
	return strings.TrimRight(r, ".")
}

// fitQuestions are asked about every agent; P(fit) is their mean. A
// variable so the eval can try other wordings.
var fitQuestions = []string{"What is this message about?", "What does this message need?"}

// FitPrompt asks whether the message is about one agent's role. One short
// state per agent; the option repeats the role's words.
func FitPrompt(s Situation, a Agent) Prompt {
	p := Prompt{State: fmt.Sprintf("%q", clip(s.Body)), Questions: map[string]Question{}}
	for j, q := range fitQuestions {
		p.Questions[fmt.Sprintf("q%d", j)] = Question{Type: "choice", Instructions: q,
			Criteria: map[string]string{"yes": role(a), "no": "something else"}}
	}
	return p
}

// fitOf is the mean P(fit) over the fit questions answered for agent i.
func fitOf(ans Answers, i int) (float64, bool) {
	sum, n := 0.0, 0
	for j := 0; ; j++ {
		x, ok := ans[fmt.Sprintf("fit%d.q%d", i, j)]
		if !ok {
			break
		}
		sum += x.P("yes")
		n++
	}
	if n == 0 {
		return 0, false
	}
	return sum / float64(n), true
}

// NamedPrompt asks whether a name in the middle of the message is the one
// meant to answer ("what does Elliot think") or only talked about ("draw
// Joey with a coffee").
func NamedPrompt(s Situation, a Agent) Prompt {
	n := firstName(a.Name)
	return Prompt{
		State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)),
		Questions: map[string]Question{"named": {Type: "choice", Instructions: fmt.Sprintf("Does %s want %s to answer?", firstName(s.Author), n),
			Criteria: map[string]string{"yes": "wants " + n + " to answer", "no": "only talks about " + n}}},
	}
}

// groupPrompt builds the membership question; a variable so the eval can
// try other wordings.
var groupPrompt = groupPromptRole

// groupPromptRole: the agent's role line alone ("Kate: Engineer and
// security expert: …"), and "Is Kate a coder?" (a coder / something
// else). The message is left out: it drowned out the role (AUC 0.64 with
// it, 0.97 without; docs/experiments/0084-hackers-tuning.md).
func groupPromptRole(s Situation, group string, a Agent) Prompt {
	n := firstName(a.Name)
	one := groupOne(group)
	return Prompt{
		State: fmt.Sprintf("%s: %s.", n, role(a)),
		Questions: map[string]Question{"member": {Type: "choice", Instructions: fmt.Sprintf("Is %s %s?", n, one),
			Criteria: map[string]string{"yes": one, "no": "something else"}}},
	}
}

// groupOne names one member of a group: "coders" → "a coder", "security
// folks" → "one of the security folks".
func groupOne(g string) string {
	ws := strings.Fields(g)
	last := ws[len(ws)-1]
	if groupTails[last] || !strings.HasSuffix(last, "s") {
		return "one of the " + g
	}
	ws[len(ws)-1] = stem(last)
	one := strings.Join(ws, " ")
	if strings.ContainsRune("aeiou", rune(one[0])) {
		return "an " + one
	}
	return "a " + one
}

// GroupPrompt asks whether agent a is one of the group a message is
// addressed to by role ("all coders, …"). Laya decides from the agent's
// role; code only found that the message addresses a group.
func GroupPrompt(s Situation, group string, a Agent) Prompt { return groupPrompt(s, group, a) }

// memberOf is P(agent i is one of the group).
func memberOf(ans Answers, i int) (float64, bool) {
	x, ok := ans[fmt.Sprintf("group%d.member", i)]
	if !ok {
		return 0, false
	}
	return x.P("yes"), true
}

// Prompts is everything to ask about s: keys "msg", "fit<i>", "named<i>",
// and "group<i>" for a message to a group by role.
func Prompts(s Situation, f Facts) map[string]Prompt {
	b := map[string]Prompt{"msg": RequestPrompt(s, f)}
	for i, a := range s.Agents {
		b[fmt.Sprintf("fit%d", i)] = FitPrompt(s, a)
		if f.RoleGroup != "" {
			b[fmt.Sprintf("group%d", i)] = GroupPrompt(s, f.RoleGroup, a)
		}
	}
	// Each part of a message that asks for several things: is it a
	// request, and whose role is it about.
	for j, p := range f.Parts {
		ps := s
		ps.Body = p
		b[fmt.Sprintf("part%d", j)] = RequestPrompt(ps, Facts{Question: strings.Contains(p, "?") || questionStart(p)})
		for i, a := range s.Agents {
			b[fmt.Sprintf("part%dfit%d", j, i)] = FitPrompt(ps, a)
		}
	}
	for _, i := range f.Named {
		b[fmt.Sprintf("named%d", i)] = NamedPrompt(s, s.Agents[i])
	}
	for k, p := range dutyPrompts(s, f) {
		b[k] = p
	}
	for k, p := range personPrompts(s, f) {
		b[k] = p
	}
	return b
}

// --- deciding ---

// nameCall: a person calls an agent by name and nothing else ("Dade?",
// "hey Kate?"). It is small talk by its words, but the name and the
// question mark say who is wanted.
func nameCall(f Facts) bool {
	return f.Social && f.Question && !f.Thanks && len(f.Addressed) > 0 && f.Person == ""
}

// decideAgents picks responders from the facts and the model's answers,
// before standing duties and suggestions (Decide).
func decideAgents(s Situation, f Facts, ans Answers, set Settings) Decision {
	set = set.withDefaults()
	d := Decision{Request: -1, Fit: map[string]float64{}}
	if len(s.Agents) == 0 {
		d.Why = "no agents"
		return d
	}
	for i, a := range s.Agents {
		if p, ok := fitOf(ans, i); ok {
			d.Fit[a.Handle] = p
		}
		if p, ok := memberOf(ans, i); ok {
			if d.Member == nil {
				d.Member = map[string]float64{}
			}
			d.Member[a.Handle] = p
		}
	}
	if x, ok := ans["msg.request"]; ok {
		d.Request = x.P("request")
	}
	if f.Last >= 0 && f.LastAsked && isYes(s.Body) {
		a := s.Agents[f.Last]
		d.Picks = []Pick{{Agent: a, P: 1, Why: "answers " + a.Name + "'s question"}}
		d.Why = "answer to the last speaker"
		return d
	}
	if nameCall(f) {
		for _, i := range f.Addressed {
			d.Picks = append(d.Picks, Pick{Agent: s.Agents[i], P: 1, Why: "called by name"})
		}
		d.Why = "called by name"
		return d
	}
	if f.Social {
		d.Why = "thanks or small talk"
		return d
	}
	if f.Person != "" && len(f.Addressed) == 0 {
		d.Why = "addressed to " + f.Person
		return d
	}
	if answersLast(f) {
		a := s.Agents[f.Last]
		d.Picks = []Pick{{Agent: a, P: 1, Why: "answers " + a.Name + "'s request"}}
		d.Why = "answer to the last speaker"
		return d
	}
	if continuesPrev(f) {
		for _, i := range f.Continues {
			d.Picks = append(d.Picks, Pick{Agent: s.Agents[i], P: 1, Why: "continues the previous message"})
		}
		d.Why = "continues the author's previous message"
		return d
	}
	// When the author has agents of their own here, someone else's agent
	// is not followed up with or ranked: it was talking to its owner.
	own := false
	for _, a := range s.Agents {
		own = own || !a.Foreign
	}
	skip := func(i int) bool { return (own && s.Agents[i].Foreign) || s.Agents[i].DutyOnly }
	// The agent the author is talking to: the last to speak, else whoever
	// the author's previous message woke.
	follow := f.Last
	if follow >= 0 && skip(follow) {
		follow = -1
	}
	if follow < 0 && len(f.Continues) > 0 {
		follow = f.Continues[0]
	}
	threshold := set.Threshold
	// Right after an agent spoke, or when the author names the agent they
	// want ("Paul, what did the spec say …"), a lower bar: who is meant is
	// already clear.
	if (follow >= 0 || len(f.Addressed) > 0) && !f.Thanks {
		threshold = min(threshold, set.FollowThreshold)
	}
	if d.Request < threshold {
		d.Why = fmt.Sprintf("not a request (P=%.2f)", d.Request)
		return d
	}
	if len(f.Addressed) > 0 {
		for _, i := range f.Addressed {
			if s.Agents[i].DutyOnly {
				continue
			}
			d.Picks = append(d.Picks, Pick{Agent: s.Agents[i], P: d.Request, Why: "addressed by name"})
		}
		d.Why = "addressed by name"
		return d
	}
	for _, i := range f.Named {
		if p := ans[fmt.Sprintf("named%d.named", i)].P("yes"); p >= set.NamedMin {
			d.Picks = append(d.Picks, Pick{Agent: s.Agents[i], P: p, Why: "named"})
		}
	}
	if len(d.Picks) > 0 {
		d.Why = "named"
		return d
	}

	var order []int
	for i := range s.Agents {
		if !skip(i) {
			order = append(order, i)
		}
	}
	if len(order) == 0 {
		d.Why = "no agent of the author's here"
		return d
	}
	// A sequence the person set up ("go around the room", "start with
	// Kate, then call on the next agent") starts with one agent: the one
	// named to go first, else the first in the room's list. The agents
	// hand on from there, and the guard lets those hand-offs through.
	if f.Chain {
		start := order[0]
		if f.ChainStart >= 0 && !skip(f.ChainStart) {
			start = f.ChainStart
		}
		d.Picks = []Pick{{Agent: s.Agents[start], P: d.Request, Why: "starts the sequence"}}
		d.Why = "a sequence of agents, one after another"
		return d
	}
	fit := func(i int) float64 { return d.Fit[s.Agents[i].Handle] }
	sort.SliceStable(order, func(x, y int) bool { return fit(order[x]) > fit(order[y]) })
	// A message to everyone wakes every agent, best fit first, up to the
	// cap.
	if f.Group {
		for _, i := range order[:min(len(order), set.MaxResponders)] {
			d.Picks = append(d.Picks, Pick{Agent: s.Agents[i], P: fit(i), Why: "asked everyone"})
		}
		d.Why = "asked everyone"
		return d
	}
	// A message to a group by role ("all coders, …") wakes each agent Laya
	// counts as one of them, up to the cap.
	if f.RoleGroup != "" && d.Member != nil {
		member := func(i int) float64 { return d.Member[s.Agents[i].Handle] }
		byMember := slices.Clone(order)
		sort.SliceStable(byMember, func(x, y int) bool { return member(byMember[x]) > member(byMember[y]) })
		for _, i := range byMember {
			if len(d.Picks) < set.MaxResponders && member(i) >= set.GroupMin {
				d.Picks = append(d.Picks, Pick{Agent: s.Agents[i], P: member(i), Why: "one of the " + f.RoleGroup})
			}
		}
		if len(d.Picks) > 0 {
			d.Why = "asked the " + f.RoleGroup
			return d
		}
	}
	best := order[0]
	why := "best fit"
	if follow >= 0 && follow != best && fit(best)-fit(follow) < set.FollowMargin {
		best, why = follow, "follows up with "+s.Agents[follow].Name
	} else if follow == best {
		why = "best fit, follows up"
	}
	if fit(best) < set.FitMin && why == "best fit" {
		d.Why = fmt.Sprintf("no agent fits (best %s P=%.2f)", s.Agents[best].Name, fit(best))
		return d
	}
	d.Picks = []Pick{{Agent: s.Agents[best], P: fit(best), Why: why}}
	// A message that asks for several things ("is the webhook safe against
	// replay attacks, and will TLS work through the proxy?") is asked about
	// part by part: each part that is a request goes to the agent that
	// clearly fits it best (P(fit) ≥ FanMin, ahead of the next by Margin).
	// A follow-up stays with the agent the author is talking to.
	if why == "best fit" {
		for j := range f.Parts {
			if len(d.Picks) >= set.MaxResponders {
				break
			}
			if ans[fmt.Sprintf("part%d.request", j)].P("request") < set.Threshold {
				continue
			}
			// Among the agents that fit this part nearly as well as the best
			// (within Margin, and at least FanMin), the one this part
			// concerns most compared with the message's other parts: a
			// generalist that fits every part the same doesn't take them
			// all.
			pf := func(i int) float64 { return partFitOf(ans, j, i) }
			top := 0.0
			for _, i := range order {
				top = max(top, pf(i))
			}
			b, bc := -1, 0.0
			for _, i := range order {
				if pf(i) < set.FanMin || top-pf(i) > set.Margin {
					continue
				}
				avg := 0.0
				for k := range f.Parts {
					avg += partFitOf(ans, k, i) / float64(len(f.Parts))
				}
				if c := pf(i) - avg; b < 0 || c > bc {
					b, bc = i, c
				}
			}
			if b >= 0 && !slices.ContainsFunc(d.Picks, func(p Pick) bool { return p.Agent.ID == s.Agents[b].ID }) {
				d.Picks = append(d.Picks, Pick{Agent: s.Agents[b], P: pf(b), Why: fmt.Sprintf("fits part %d", j+1)})
			}
		}
		if len(d.Picks) > 1 {
			why = "fits several parts"
		}
	}
	d.Why = why
	return d
}

// Router asks the model and decides.
type Router struct {
	Ask      Asker
	Settings Settings
}

// Route decides who responds to s. An error means the model could not be
// asked; the caller falls back to mentions only.
func (r *Router) Route(ctx context.Context, s Situation) (Decision, Facts, error) {
	f := Analyze(s)
	if r.Settings.NoDuty {
		f.Duties = nil
	}
	// With no agent to wake, a message that looks for someone is still
	// asked about, for whom to suggest (0103).
	if len(s.Agents) == 0 && !seeks(s, f) {
		return Decision{Why: "no agents", Request: -1}, f, nil
	}
	// Short answers to an agent's question, small talk and messages to a
	// person need no model.
	if (f.Last >= 0 && f.LastAsked && isYes(s.Body)) || f.Social || (f.Person != "" && len(f.Addressed) == 0) ||
		answersLast(f) || continuesPrev(f) {
		// Only an agent's standing duty is asked about (0103): a
		// translator translates "사랑해" and "thanks!" too.
		ans := Answers{}
		if b := dutyPrompts(s, f); len(b) > 0 {
			var err error
			if ans, err = r.Ask.Ask(ctx, b); err != nil {
				return Decision{}, f, err
			}
		}
		return Decide(s, f, ans, r.Settings), f, nil
	}
	ans, err := AskAll(ctx, r.Ask, s, f, r.Settings)
	if err != nil {
		return Decision{}, f, err
	}
	return Decide(s, f, ans, r.Settings), f, nil
}

// AskAll asks everything about s: Prompts in one batch, then, for a
// message that looks for someone, whom to ask among the people whose
// descriptions checked out (PeoplePrompt, 0103) in a second, small one.
func AskAll(ctx context.Context, ask Asker, s Situation, f Facts, set Settings) (Answers, error) {
	ans, err := ask.Ask(ctx, Prompts(s, f))
	if err != nil {
		return nil, err
	}
	if p, ok := PeoplePrompt(s, f, ans, set); ok {
		more, err := ask.Ask(ctx, map[string]Prompt{"people": p})
		if err != nil {
			return nil, err
		}
		for k, v := range more {
			ans[k] = v
		}
	}
	return ans, nil
}

// toMany: the message is for several agents (everyone, a group by role, or
// a sequence), so it is not an answer to the last speaker or more of the
// author's previous message.
func toMany(f Facts) bool { return f.Group || f.RoleGroup != "" || f.Chain }
