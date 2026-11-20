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
	// Margin: a second responder must be within Margin of the best fit.
	Margin float64
	// MaxResponders caps responders picked by topic for a message to
	// everyone ("you all"); other messages get one.
	MaxResponders int
	// NamedMin is the least P(wants the named agent to answer) to treat a
	// name in the middle of a message as addressing the agent.
	NamedMin float64
	// FollowMargin: the agent that spoke last keeps the conversation unless
	// another agent fits better by more than this.
	FollowMargin float64
}

// DefaultSettings are the tuned defaults (docs/system1-routing.md).
var DefaultSettings = Settings{Threshold: 0.5, FollowThreshold: 0.2, FitMin: 0.02, Margin: 0.1, MaxResponders: 2, NamedMin: 0.9, FollowMargin: 0.2}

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
	if s.MaxResponders > 0 {
		d.MaxResponders = s.MaxResponders
	}
	if s.NamedMin > 0 {
		d.NamedMin = s.NamedMin
	}
	if s.FollowMargin > 0 {
		d.FollowMargin = s.FollowMargin
	}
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
}

// --- facts ---

var (
	linkRE  = regexp.MustCompile(`https?://\S+`)
	codeRE  = regexp.MustCompile("(?s)```.*?```|`[^`]*`")
	openRE  = regexp.MustCompile(`(?i)\b(anyone|anybody|someone|somebody|who can|who could|who knows)\b`)
	groupRE = regexp.MustCompile(`(?i)\b(everyone|everybody|you all|y'?all|you guys|you two|you three|both of you|all of you|each of you)\b`)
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
	f := Facts{Last: -1}
	text := codeRE.ReplaceAllString(linkRE.ReplaceAllString(s.Body, " "), " ")
	f.Question = strings.Contains(text, "?")
	f.Open = openRE.MatchString(text)
	f.Group = groupRE.MatchString(text)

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
	if f.Last < 0 || !f.LastAsked || f.Social || f.Person != "" {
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
	return f.More && len(f.Continues) > 0 && len(f.Addressed) == 0 && !f.Social && f.Person == ""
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

// Prompts is everything to ask about s: keys "msg", "fit<i>", "named<i>".
func Prompts(s Situation, f Facts) map[string]Prompt {
	b := map[string]Prompt{"msg": RequestPrompt(s, f)}
	for i, a := range s.Agents {
		b[fmt.Sprintf("fit%d", i)] = FitPrompt(s, a)
	}
	for _, i := range f.Named {
		b[fmt.Sprintf("named%d", i)] = NamedPrompt(s, s.Agents[i])
	}
	return b
}

// --- deciding ---

// Decide picks responders from the facts and the model's answers.
func Decide(s Situation, f Facts, ans Answers, set Settings) Decision {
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
	skip := func(i int) bool { return own && s.Agents[i].Foreign }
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
	if follow >= 0 && !f.Thanks {
		threshold = min(threshold, set.FollowThreshold)
	}
	if d.Request < threshold {
		d.Why = fmt.Sprintf("not a request (P=%.2f)", d.Request)
		return d
	}
	if len(f.Addressed) > 0 {
		for _, i := range f.Addressed {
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
	fit := func(i int) float64 { return d.Fit[s.Agents[i].Handle] }
	sort.SliceStable(order, func(x, y int) bool { return fit(order[x]) > fit(order[y]) })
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
	limit := 1
	if f.Group {
		limit = set.MaxResponders
	}
	for _, i := range order {
		if len(d.Picks) >= limit {
			break
		}
		if i == best {
			continue
		}
		if fit(i) >= set.FitMin && fit(best)-fit(i) <= set.Margin {
			d.Picks = append(d.Picks, Pick{Agent: s.Agents[i], P: fit(i), Why: "close fit, asked everyone"})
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
	if len(s.Agents) == 0 {
		return Decision{Why: "no agents", Request: -1}, f, nil
	}
	// Short answers to an agent's question, small talk and messages to a
	// person need no model.
	if (f.Last >= 0 && f.LastAsked && isYes(s.Body)) || f.Social || (f.Person != "" && len(f.Addressed) == 0) ||
		answersLast(f) || continuesPrev(f) {
		return Decide(s, f, Answers{}, r.Settings), f, nil
	}
	ans, err := r.Ask.Ask(ctx, Prompts(s, f))
	if err != nil {
		return Decision{}, f, err
	}
	return Decide(s, f, ans, r.Settings), f, nil
}
