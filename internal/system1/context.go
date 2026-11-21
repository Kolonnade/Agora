package system1

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Context selection: which of the messages before a run's trigger the agent
// needs. A long room fills an agent's context with other conversations; the
// selector keeps what code can be sure of (the trigger, what came after it,
// the last few messages, a thread's root, files the trigger names, the
// request an agent hand-off started from) and asks Laya, one short state per
// earlier message, whether that message helps with the trigger. See
// docs/system1-routing.md ("Choosing an agent's context") for the
// measurements.

// CtxMsg is a message as the selector reads it.
type CtxMsg struct {
	ID     string
	Author string // display name
	Handle string
	Agent  bool // written by an agent (or through an API key)
	Body   string
	Files  []string // attachment file names
	Task   string   // when the message announces a task: its status
}

// ContextCase is one selection: the trigger and the messages before it,
// oldest first. In a thread, Before[0] is the thread's root.
type ContextCase struct {
	Trigger CtxMsg
	Before  []CtxMsg
	Thread  bool
}

// ContextSettings tune the selection. Zero values take the defaults.
type ContextSettings struct {
	// KeepLast messages right before the trigger are always kept.
	KeepLast int
	// Threshold is the least score for a message Laya was asked about to be
	// kept: P(needed) + LexWeight × the share of the trigger's rarer words
	// it uses.
	Threshold float64
	LexWeight float64
	// MaxKeep bounds the messages Laya keeps (the most likely first).
	MaxKeep int
}

// DefaultContextSettings were tuned on testdata/context.json.
var DefaultContextSettings = ContextSettings{KeepLast: 5, Threshold: 0.4, LexWeight: 2, MaxKeep: 30}

func (s ContextSettings) withDefaults() ContextSettings {
	d := DefaultContextSettings
	if s.KeepLast > 0 {
		d.KeepLast = s.KeepLast
	}
	if s.Threshold > 0 {
		d.Threshold = s.Threshold
	}
	if s.MaxKeep > 0 {
		d.MaxKeep = s.MaxKeep
	}
	if s.LexWeight > 0 {
		d.LexWeight = s.LexWeight
	}
	return d
}

// Why code keeps or drops a message without asking Laya.
const (
	KeepRecent   = "recent"   // among the last KeepLast before the trigger
	KeepRoot     = "root"     // a thread's root
	KeepFile     = "file"     // has a file, or names one, that the trigger names
	KeepHandoff  = "handoff"  // a message in the agent hand-off chain that led to the trigger
	KeepExchange = "exchange" // a vague trigger's earlier exchange with the same agent
	DropSocial   = "social"   // only thanks, a greeting or a reaction
	DropEmpty    = "empty"    // no text and no files (deleted)
)

// ContextFacts are code's conclusions about each earlier message: a keep
// or drop reason, or "" when Laya is asked, and how much of the trigger's
// rarer words it shares (Lex, 0–1).
type ContextFacts struct {
	Reason []string
	Lex    []float64
	// Vague: the trigger says almost nothing itself ("do what I asked
	// above", "ok go for it"), so the exchange it continues is kept.
	// Social: it is only a greeting or thanks. Either way Laya, which
	// compares each message with the trigger's words, is not asked.
	Vague, Social bool
}

var fileRE = regexp.MustCompile(`(?i)\b[\w][\w.-]*\.(csv|tsv|json|md|txt|pdf|png|jpe?g|gif|svg|webp|go|py|js|ts|tsx|swift|rs|rb|java|kt|sql|yaml|yml|toml|log|zip|xlsx?|docx?|pptx?|html|css|sh)\b`)

// fileNames are the file names a text names, lowercased.
func fileNames(s string) map[string]bool {
	out := map[string]bool{}
	for _, m := range fileRE.FindAllString(s, -1) {
		out[strings.ToLower(m)] = true
	}
	return out
}

// isSocial: every word is thanks, a greeting or a reaction ("👍", "lol ok").
func isSocial(body string) bool {
	ws := words(stripCode(body))
	for _, w := range ws {
		if !socialWords[w.w] && !agreeWords[w.w] {
			return false
		}
	}
	return true
}

// greeting: every word, mentions aside, is a greeting, thanks or a
// reaction ("morning @joey 👋", "thanks!"), not a go-ahead ("ok go for it").
func greeting(body string) bool {
	for _, w := range words(mentionRE.ReplaceAllString(strings.ToLower(stripCode(body)), " ")) {
		if !socialWords[w.w] {
			return false
		}
	}
	return true
}

func stripCode(s string) string { return codeRE.ReplaceAllString(linkRE.ReplaceAllString(s, " "), " ") }

// AnalyzeContext works out what code can decide about each earlier message.
func AnalyzeContext(c ContextCase, set ContextSettings) ContextFacts {
	set = set.withDefaults()
	f := ContextFacts{Reason: make([]string, len(c.Before)), Lex: lexical(c)}
	n := len(c.Before)
	files := fileNames(c.Trigger.Body)
	chain := handoffChain(c)
	var exchange map[int]bool
	if f.Vague = vague(c.Trigger.Body); f.Vague {
		exchange = lastExchange(c)
	}
	f.Social = greeting(c.Trigger.Body) && len(c.Trigger.Files) == 0
	for i, m := range c.Before {
		switch {
		case c.Thread && i == 0:
			f.Reason[i] = KeepRoot
		case i >= n-set.KeepLast:
			f.Reason[i] = KeepRecent
		case chain[i]:
			f.Reason[i] = KeepHandoff
		case exchange[i]:
			f.Reason[i] = KeepExchange
		case len(files) > 0 && namesFile(m, files):
			f.Reason[i] = KeepFile
		case strings.TrimSpace(m.Body) == "" && len(m.Files) == 0:
			f.Reason[i] = DropEmpty
		case m.Task == "" && len(m.Files) == 0 && isSocial(m.Body):
			f.Reason[i] = DropSocial
		}
	}
	return f
}

func namesFile(m CtxMsg, files map[string]bool) bool {
	for _, a := range m.Files {
		if files[strings.ToLower(a)] {
			return true
		}
	}
	for x := range fileNames(m.Body) {
		if files[x] {
			return true
		}
	}
	return false
}

// handoffChain follows an agent hand-off back to the person who started
// it: when the trigger is an agent's, the latest earlier message that
// @mentions its author woke it; if that one is an agent's too, the message
// that woke that agent, and so on, up to a person's message (at most 8
// steps). Those messages carry the original request.
func handoffChain(c ContextCase) map[int]bool {
	out := map[int]bool{}
	if !c.Trigger.Agent {
		return out
	}
	cur, end := c.Trigger, len(c.Before)
	for step := 0; step < 8 && cur.Agent && cur.Handle != ""; step++ {
		re := regexp.MustCompile(`(?i)@` + regexp.QuoteMeta(cur.Handle) + `\b`)
		found := -1
		for i := end - 1; i >= 0; i-- {
			if re.MatchString(c.Before[i].Body) {
				found = i
				break
			}
		}
		if found < 0 {
			break
		}
		out[found] = true
		cur, end = c.Before[found], found
	}
	return out
}

// ctxStop are words left out when comparing a message with the trigger:
// function words, question words and the verbs every request uses.
var ctxStop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the and or but if then so of to in on at by for from with about into over after before
		is are was were be been being am do does did done doing have has had having can could will would shall should may might must
		i me my mine we us our you your he him his she her it its they them their this that these those there here what which who whom
		whose when where why how all any some no not just also too very really still yet again now up down out off more most other
		ok okay please pls thanks thank let lets let's get got go going make made want need needs know think see look looks like
		one two new next last first same well yes yeah yep sure hey hi hello maybe much many lot bit way thing things something
		anything everything nothing anyone someone everyone each every via per as than i'm i've i'll i'd it's that's what's we're
		we've don't can't isn't won't didn't doesn't asked ask said say tell above earlier remind remember again start started`) {
		ctxStop[w] = true
	}
}

// ctxWords are a text's content words: lowercased, without mentions,
// links, code, stop words and words under 3 letters; a plural "s" dropped.
func ctxWords(s string) map[string]bool {
	out := map[string]bool{}
	s = mentionRE.ReplaceAllString(strings.ToLower(stripCode(s)), " ")
	for _, w := range words(s) {
		x := strings.Trim(w.w, "-_'")
		if len(x) < 3 || ctxStop[x] || socialWords[x] {
			continue
		}
		out[stem(x)] = true
	}
	return out
}

// stem drops a plural or third-person ending: crashes → crash, stories →
// story, files → file (not "ss": access, class).
func stem(w string) string {
	switch {
	case len(w) > 4 && strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case len(w) > 4 && (strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes") || strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "sses")):
		return w[:len(w)-2]
	case len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
		return w[:len(w)-1]
	}
	return w
}

// vague reports whether a trigger says almost nothing itself: at most one
// content word, and not only a greeting or thanks.
func vague(body string) bool {
	return len(ctxWords(body)) <= 1 && !greeting(body)
}

// lexical scores each earlier message by the share of the trigger's
// content words it uses, each word weighted by how rare it is in the
// window (a word every message uses says nothing).
func lexical(c ContextCase) []float64 {
	out := make([]float64, len(c.Before))
	tw := ctxWords(c.Trigger.Body + " " + strings.Join(c.Trigger.Files, " "))
	if len(tw) == 0 {
		return out
	}
	docs := make([]map[string]bool, len(c.Before))
	df := map[string]int{}
	for i, m := range c.Before {
		docs[i] = ctxWords(m.Body + " " + strings.Join(m.Files, " "))
		for w := range docs[i] {
			if tw[w] {
				df[w]++
			}
		}
	}
	idf := map[string]float64{}
	total := 0.0
	for w := range tw {
		idf[w] = math.Log(float64(len(c.Before)+1) / float64(df[w]+1))
		total += idf[w]
	}
	if total == 0 {
		return out
	}
	for i, d := range docs {
		s := 0.0
		for w := range d {
			s += idf[w]
		}
		out[i] = s / total
	}
	return out
}

// lastExchange finds what a vague trigger continues: the author's latest
// earlier message to the same agent (by @mention), the author's messages
// just before it, and everything the author and that agent wrote between
// it and the trigger.
func lastExchange(c ContextCase) map[int]bool {
	out := map[int]bool{}
	targets := map[string]bool{}
	for _, m := range mentionRE.FindAllString(strings.ToLower(c.Trigger.Body), -1) {
		targets[strings.TrimPrefix(m, "@")] = true
	}
	if len(targets) == 0 {
		return out
	}
	anchor := -1
	for i := len(c.Before) - 1; i >= 0 && anchor < 0; i-- {
		m := c.Before[i]
		if !sameAuthor(m, c.Trigger) {
			continue
		}
		for _, x := range mentionRE.FindAllString(strings.ToLower(m.Body), -1) {
			if targets[strings.TrimPrefix(x, "@")] {
				anchor = i
				break
			}
		}
	}
	if anchor < 0 {
		return out
	}
	for i := anchor - 1; i >= max(anchor-2, 0) && sameAuthor(c.Before[i], c.Trigger); i-- {
		out[i] = true
	}
	for i := anchor; i < len(c.Before); i++ {
		m := c.Before[i]
		if sameAuthor(m, c.Trigger) || targets[strings.ToLower(m.Handle)] {
			out[i] = true
		}
	}
	return out
}

func sameAuthor(a, b CtxMsg) bool {
	if a.Handle != "" || b.Handle != "" {
		return strings.EqualFold(a.Handle, b.Handle)
	}
	return a.Author == b.Author
}

// Kept reports whether a reason keeps the message.
func Kept(reason string) bool {
	switch reason {
	case KeepRecent, KeepRoot, KeepFile, KeepHandoff, KeepExchange:
		return true
	}
	return false
}

// ctxClip bounds a text for a context state: Laya reads about 480 tokens,
// shared by the trigger and the earlier message.
func ctxClip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// Clip lengths for the trigger and the earlier message in a state.
const (
	ctxTriggerMax = 400
	ctxEarlierMax = 700
)

// ctxText is a message as the state quotes it: its text with @mentions
// turned into names, its files, and a task's status.
func ctxText(m CtxMsg, max int) string {
	body := strings.TrimSpace(m.Body)
	body = mentionRE.ReplaceAllStringFunc(body, func(s string) string { return strings.TrimPrefix(s, "@") })
	if m.Task != "" {
		body = "(task, " + m.Task + ") " + body
	}
	if len(m.Files) > 0 {
		body += " [attached: " + strings.Join(m.Files, ", ") + "]"
	}
	return ctxClip(body, max)
}

func ctxWho(m CtxMsg) string {
	a := firstName(m.Author)
	if a == "" {
		a = "someone"
	}
	return a
}

// ContextQuestion is asked about each earlier message. A variable so the
// eval can try other wordings.
var ContextQuestion = Question{Type: "choice", Instructions: "Does the earlier message help answer the request?",
	Criteria: map[string]string{"yes": "needed: the same topic, or facts the request depends on", "no": "not needed: a different topic or small talk"}}

// ContextState is the short state for one earlier message: the trigger
// first, then the earlier message.
var ContextState = func(t, m CtxMsg) string {
	return fmt.Sprintf("Request: %s: %q\nEarlier message: %s: %q", ctxWho(t), ctxText(t, ctxTriggerMax), ctxWho(m), ctxText(m, ctxEarlierMax))
}

// ContextPrompt asks whether earlier message m helps with the trigger.
func ContextPrompt(c ContextCase, m CtxMsg) Prompt {
	return Prompt{State: ContextState(c.Trigger, m), Questions: map[string]Question{"need": ContextQuestion}}
}

// ContextPrompts asks about every message code left open: keys "c<i>".
func ContextPrompts(c ContextCase, f ContextFacts) map[string]Prompt {
	b := map[string]Prompt{}
	if f.Vague || f.Social {
		return b
	}
	for i, m := range c.Before {
		if f.Reason[i] == "" {
			b[fmt.Sprintf("c%d", i)] = ContextPrompt(c, m)
		}
	}
	return b
}

// ContextDecision is which earlier messages to keep.
type ContextDecision struct {
	Keep  []bool
	P     []float64 // P(needed), -1 when not asked
	Score []float64 // P + LexWeight × Lex, -1 when not asked
	// Asked and KeptByModel count Laya's part.
	Asked, KeptByModel int
}

// DecideContext keeps code's picks and, of the messages Laya was asked
// about, those scoring at least Threshold, at most MaxKeep (the highest).
func DecideContext(c ContextCase, f ContextFacts, ans Answers, set ContextSettings) ContextDecision {
	set = set.withDefaults()
	d := ContextDecision{Keep: make([]bool, len(c.Before)), P: make([]float64, len(c.Before)), Score: make([]float64, len(c.Before))}
	var cand []int
	for i := range c.Before {
		d.P[i], d.Score[i] = -1, -1
		if Kept(f.Reason[i]) {
			d.Keep[i] = true
			continue
		}
		if f.Reason[i] != "" {
			continue
		}
		a, ok := ans[fmt.Sprintf("c%d.need", i)]
		if !ok {
			continue
		}
		d.Asked++
		d.P[i] = a.P("yes")
		d.Score[i] = d.P[i] + set.LexWeight*f.Lex[i]
		if d.Score[i] >= set.Threshold {
			cand = append(cand, i)
		}
	}
	sort.SliceStable(cand, func(a, b int) bool { return d.Score[cand[a]] > d.Score[cand[b]] })
	if len(cand) > set.MaxKeep {
		cand = cand[:set.MaxKeep]
	}
	for _, i := range cand {
		d.Keep[i] = true
	}
	d.KeptByModel = len(cand)
	return d
}
