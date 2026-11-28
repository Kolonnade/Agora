package system1

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/mention"
	"github.com/Kolonnade/Agora/internal/store"
)

// Service routes new room messages to hosted agents in the background.
type Service struct {
	Store  *store.Store
	Router *Router
	Limits store.Limits
	Burst  int // most routed runs per agent per conversation per minute (0 = no limit)
	Log    *slog.Logger
	// Guard tunes the check on agents waking agents.
	Guard GuardSettings
	// HopLimit tunes the judgment at the hop limit, in rooms that turn it
	// on (0036).
	HopLimit LimitSettings
	// AgentRouting tunes routing agents' unmentioned messages, in rooms that
	// turn it on. Zero values take AgentRoutingSettings.
	AgentRouting Settings

	once sync.Once
	sem  chan struct{}
	wg   sync.WaitGroup
}

// MaxPending bounds messages being routed at once; more are not routed.
const MaxPending = 32

// Eligible reports whether msg may be routed: typed by a person (not an
// agent, not through an API key), with no @mentions (mentions are
// authoritative), not held for a human, and with text.
func Eligible(msg store.Message) bool {
	return msg.Author.Kind == "person" && msg.Via == nil && !msg.NeedsHuman && len(msg.Mentions) == 0 &&
		strings.TrimSpace(msg.Body) != "" && !msg.Deleted
}

// EligibleAgent reports whether an agent's message may be routed (only in
// rooms with route_agent_messages on): no @mentions, not held, with text.
func EligibleAgent(msg store.Message) bool {
	return msg.Author.Kind == "agent" && !msg.NeedsHuman && len(msg.Mentions) == 0 &&
		strings.TrimSpace(msg.Body) != "" && !msg.Deleted
}

// AgentRoutingSettings are stricter than people's: an agent's unmentioned
// message must be clearly a request.
var AgentRoutingSettings = Settings{Threshold: 0.8, FollowThreshold: 0.8, MaxResponders: 1}

// Posted is called after a message is stored. It returns at once; routing
// runs in the background.
func (s *Service) Posted(msg store.Message) {
	if s == nil || !(Eligible(msg) || EligibleAgent(msg)) {
		return
	}
	s.once.Do(func() { s.sem = make(chan struct{}, MaxPending) })
	select {
	case s.sem <- struct{}{}:
	default:
		s.log().Warn("system1: too many messages waiting; not routing", "message", msg.ID)
		return
	}
	s.wg.Add(1)
	go func() {
		defer func() { <-s.sem; s.wg.Done() }()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := s.Route(ctx, msg); err != nil {
			s.log().Warn("system1: routing failed; mentions only", "room", msg.Room, "message", msg.ID, "err", err)
		}
	}()
}

// Routes reports whether Posted will route p once it is stored: a
// person's unmentioned reply in a thread, typed on the web, with text
// (what Eligible routes). The store then leaves the thread's agents asleep
// (store.Post.Routed, 0104), and Laya decides who answers, falling back to
// the thread's starter or the task's assignee when it is down or unsure.
func (s *Service) Routes(ctx context.Context, p store.Post) bool {
	if s == nil || p.ThreadID == "" || p.KeyID != "" || p.KeyLabel != "" || p.Check || p.Notice ||
		strings.TrimSpace(p.Body) == "" || len(mention.Parse(p.Body)) > 0 {
		return false
	}
	kind, _, err := s.Store.MemberKind(ctx, p.AuthorID)
	return err == nil && kind == "person"
}

// Wait blocks until background routing finishes (tests).
func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Route decides who responds to msg and starts their runs. It returns the
// ids of the agents that got a run.
func (s *Service) Route(ctx context.Context, msg store.Message) ([]string, error) {
	start := time.Now()
	rc, err := s.Store.RoutingContext(ctx, msg)
	if err != nil {
		return nil, err
	}
	if rc.Woke {
		return nil, nil
	}
	fromAgent := msg.Author.Kind == "agent"
	if fromAgent && !rc.RouteAgentMessages {
		return nil, nil
	}
	// A person's reply in a thread: Laya picks from the thread's agents
	// (0104), or the room's when none has spoken there yet. An agent with
	// a standing duty (a translator, 0103) stays, for its duty only.
	dutyOnly := map[string]bool{}
	if !fromAgent && msg.ThreadID != nil && len(rc.ThreadAgents) > 0 {
		in := rc.Agents[:0:0]
		for _, a := range rc.Agents {
			if rc.ThreadAgents[a.ID] {
				in = append(in, a)
			} else if StandingDuty(a.Role) {
				in = append(in, a)
				dutyOnly[a.ID] = true
			}
		}
		rc.Agents = in
	}
	if len(rc.Agents) == 0 {
		started, err := s.fallback(ctx, msg, rc, "no agent of the thread can answer")
		if err == nil && !fromAgent {
			s.suggestOnly(ctx, msg, rc, started)
		}
		return started, err
	}
	sit := Situation{AuthorID: msg.Author.ID, Author: msg.Author.Name, Body: msg.Body, People: rc.People, At: msg.CreatedAt}
	if sit.Author == "" {
		sit.Author = msg.Author.Handle
	}
	for _, a := range rc.Agents {
		sit.Agents = append(sit.Agents, Agent{ID: a.ID, Handle: a.Handle, Name: a.Name, Role: a.Role, Foreign: !a.Own, DutyOnly: dutyOnly[a.ID]})
	}
	if !fromAgent {
		for _, p := range rc.Persons {
			sit.Persons = append(sit.Persons, Person{ID: p.ID, Handle: p.Handle, Name: p.Name, Description: p.Description})
		}
	}
	for _, m := range rc.Prev {
		sit.Prev = append(sit.Prev, Line{AuthorID: m.Author.ID, Author: m.Author.Name, Agent: m.Author.Kind == "agent", Body: m.Body,
			At: m.CreatedAt, To: rc.Woken[m.ID]})
	}
	router := s.Router
	if fromAgent {
		set := s.AgentRouting
		if set == (Settings{}) {
			set = AgentRoutingSettings
		}
		set.NoDuty = true // a translator doesn't translate the agents (0103)
		router = &Router{Ask: s.Router.Ask, Settings: set}
	}
	d, f, err := router.Route(ctx, sit)
	if err != nil {
		return s.routeDown(ctx, msg, rc, sit, f, router.Settings, fromAgent, err)
	}
	if !fromAgent && unsure(d) && rc.Fallback != "" {
		started, err := s.fallback(ctx, msg, rc, d.Why)
		if err == nil {
			s.suggest(ctx, msg, rc, d, started)
		}
		return started, err
	}
	var ids []string
	for _, p := range d.Picks {
		ids = append(ids, p.Agent.ID)
	}
	// An agent's message also passes the guard: no wrap-ups, no circles.
	if fromAgent && len(ids) > 0 {
		x := exchangeFor(msg.Author.ID, sit.Author, true, msg.Body, len(msg.Attachments) > 0 || msg.Task != nil, rc.Prev)
		x.RoomAgents = len(rc.Agents) + 1
		for _, p := range d.Picks {
			x.Targets = append(x.Targets, p.Agent)
		}
		if msg.Via != nil {
			if x.Siblings, err = s.Store.RunSiblings(ctx, msg.Via.KeyID); err != nil {
				return nil, err
			}
		}
		g, _, err := s.guard(ctx, x, nil)
		if err != nil {
			return nil, err
		}
		ids = ids[:0]
		for _, p := range d.Picks {
			if !g.Hold[p.Agent.ID] {
				ids = append(ids, p.Agent.ID)
			}
		}
		if len(ids) == 0 {
			d.Picks = nil
			d.Why += "; guard: " + g.Why
		}
	}
	var started []string
	if len(ids) > 0 {
		if started, err = s.Store.RouteRuns(ctx, msg, ids, s.Limits, s.Burst); err != nil {
			return nil, err
		}
	}
	s.suggest(ctx, msg, rc, d, started)
	s.log().Info("system1 route", "room", msg.Room, "message", msg.ID, "picks", describePicks(d.Picks, started),
		"why", d.Why, "request", round2(d.Request), "fit", fits(sit, d), "member", members(sit, d), "duty", duties1(sit, d),
		"suggest", describeSuggest(d), "facts", describeFacts(sit, f), "ms", time.Since(start).Milliseconds())
	return started, nil
}

// routeDown is Route when the decision servers can't be asked: the
// thread's fallback wakes, and so does each agent whose standing duty code
// settles (CodeDuties), so a translator still translates. With neither,
// err is returned and only mentions wake anyone.
func (s *Service) routeDown(ctx context.Context, msg store.Message, rc store.RouteContext, sit Situation, f Facts, set Settings,
	fromAgent bool, err error) ([]string, error) {
	var started []string
	if !fromAgent && rc.Fallback != "" {
		s.log().Warn("system1: routing failed; waking the thread's fallback", "room", msg.Room, "message", msg.ID, "err", err)
		var ferr error
		if started, ferr = s.fallback(ctx, msg, rc, "System 1 not asked: "+err.Error()); ferr != nil {
			return started, ferr
		}
	}
	duty := CodeDuties(sit, f, set)
	if len(duty) == 0 {
		if !fromAgent && rc.Fallback != "" {
			return started, nil
		}
		return nil, err
	}
	var ids, names []string
	for _, a := range duty {
		ids = append(ids, a.ID)
		names = append(names, a.Handle)
	}
	more, rerr := s.Store.RouteRuns(ctx, msg, ids, s.Limits, s.Burst)
	if rerr != nil {
		return started, rerr
	}
	s.log().Warn("system1: routing failed; waking standing duties only", "room", msg.Room, "message", msg.ID,
		"duty", strings.Join(names, " "), "started", len(more), "err", err)
	return append(started, more...), nil
}

// suggestOnly asks System 1 only whom msg looks for, when no agent can be
// woken for it (a room of people, or every agent offline), and offers
// them to the author (0103).
func (s *Service) suggestOnly(ctx context.Context, msg store.Message, rc store.RouteContext, started []string) {
	sit := Situation{AuthorID: msg.Author.ID, Author: msg.Author.Name, Body: msg.Body, People: rc.People, At: msg.CreatedAt}
	if sit.Author == "" {
		sit.Author = msg.Author.Handle
	}
	for _, p := range rc.Persons {
		sit.Persons = append(sit.Persons, Person{ID: p.ID, Handle: p.Handle, Name: p.Name, Description: p.Description})
	}
	d, _, err := s.Router.Route(ctx, sit)
	if err != nil {
		return
	}
	s.suggest(ctx, msg, rc, d, started)
	if len(d.Suggest) > 0 {
		s.log().Info("system1 route: suggestion only", "room", msg.Room, "message", msg.ID, "suggest", describeSuggest(d))
	}
}

// suggest passes on the people System 1 suggests mentioning (0103): to
// the agents whose runs the message started, so a reply can mention them,
// or, when it started none, to the author as a mention to add. Nobody is
// woken or notified.
func (s *Service) suggest(ctx context.Context, msg store.Message, rc store.RouteContext, d Decision, started []string) {
	if len(d.Suggest) == 0 || msg.Author.Kind != "person" {
		return
	}
	var ids []string
	var people []store.RoomPerson
	for _, sg := range d.Suggest {
		for _, p := range rc.Persons {
			if p.ID == sg.Person.ID {
				ids = append(ids, p.ID)
				people = append(people, p)
			}
		}
	}
	var err error
	if len(started) > 0 {
		err = s.Store.SuggestForRuns(ctx, msg.ID, started, ids)
	} else {
		err = s.Store.SuggestMention(ctx, msg, people)
	}
	if err != nil {
		s.log().Warn("system1: suggestion not passed on", "room", msg.Room, "message", msg.ID, "err", err)
	}
}

// describeSuggest names the people suggested (handles only: descriptions
// are the people's own text and stay out of the logs).
func describeSuggest(d Decision) string {
	var b []string
	for _, sg := range d.Suggest {
		b = append(b, fmt.Sprintf("%s(%.2f)", sg.Person.Handle, sg.P))
	}
	return strings.Join(b, " ")
}

// duties1 is P(standing duty covers it) by agent, for agents with one.
func duties1(s Situation, d Decision) string {
	var b []string
	for _, a := range s.Agents {
		if p, ok := d.Duty[a.Handle]; ok {
			b = append(b, fmt.Sprintf("%s=%.2f", a.Handle, p))
		}
	}
	return strings.Join(b, " ")
}

// unsure reports whether Laya found the message a request but no agent
// that clearly fits it: a person's thread reply then falls back (0104).
// Not a request, small talk or a message to a person wake nobody.
func unsure(d Decision) bool {
	return len(d.Picks) == 0 && strings.HasPrefix(d.Why, "no agent fits")
}

// fallback wakes the agent a person's unmentioned reply in a thread falls
// back to when Laya can't pick (0104): the task's assignee in a task's
// thread, else the thread's starter. Nobody at the top level, or for an
// agent's message.
func (s *Service) fallback(ctx context.Context, msg store.Message, rc store.RouteContext, why string) ([]string, error) {
	if msg.Author.Kind == "agent" || msg.ThreadID == nil || rc.Fallback == "" {
		return nil, nil
	}
	started, err := s.Store.RouteRuns(ctx, msg, []string{rc.Fallback}, s.Limits, s.Burst)
	if err != nil {
		return nil, err
	}
	s.log().Info("system1 route: fallback", "room", msg.Room, "message", msg.ID, "agent", rc.Fallback, "started", len(started) > 0, "why", why)
	return started, nil
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

func describePicks(ps []Pick, started []string) string {
	if len(ps) == 0 {
		return "nobody"
	}
	var b []string
	for _, p := range ps {
		s := fmt.Sprintf("%s(%.2f %s)", p.Agent.Handle, p.P, p.Why)
		ok := false
		for _, id := range started {
			ok = ok || id == p.Agent.ID
		}
		if !ok {
			s += "[skipped]"
		}
		b = append(b, s)
	}
	return strings.Join(b, " ")
}

func fits(s Situation, d Decision) string {
	var b []string
	for _, a := range s.Agents {
		if p, ok := d.Fit[a.Handle]; ok {
			b = append(b, fmt.Sprintf("%s=%.2f", a.Handle, p))
		}
	}
	return strings.Join(b, " ")
}

// members is P(one of the group) by agent, for a message to a group by
// role; "" otherwise.
func members(s Situation, d Decision) string {
	var b []string
	for _, a := range s.Agents {
		if p, ok := d.Member[a.Handle]; ok {
			b = append(b, fmt.Sprintf("%s=%.2f", a.Handle, p))
		}
	}
	return strings.Join(b, " ")
}

func describeFacts(s Situation, f Facts) string {
	var b []string
	if f.Question {
		b = append(b, "question")
	}
	if f.Social {
		b = append(b, "social")
	}
	if f.Thanks {
		b = append(b, "thanks")
	}
	if f.Open {
		b = append(b, "open")
	}
	if f.Group {
		b = append(b, "group")
	}
	if f.RoleGroup != "" {
		b = append(b, "group:"+strings.ReplaceAll(f.RoleGroup, " ", "_"))
	}
	if f.Chain {
		l := "sequence"
		if f.ChainStart >= 0 {
			l += ":" + s.Agents[f.ChainStart].Handle
		}
		b = append(b, l)
	}
	if len(f.Parts) > 0 {
		b = append(b, fmt.Sprintf("parts:%d", len(f.Parts)))
	}
	if f.Person != "" {
		b = append(b, "to:"+f.Person)
	}
	for _, i := range f.Addressed {
		b = append(b, "addressed:"+s.Agents[i].Handle)
	}
	for _, i := range f.Named {
		b = append(b, "named:"+s.Agents[i].Handle)
	}
	if f.Last >= 0 {
		l := "last:" + s.Agents[f.Last].Handle
		if f.LastAsked {
			l += "(asked)"
		}
		b = append(b, l)
	}
	if f.More {
		b = append(b, "more")
	}
	for _, i := range f.Continues {
		b = append(b, "continues:"+s.Agents[i].Handle)
	}
	return strings.Join(b, " ")
}

// keyTurn reports whether m counts as an agent's turn: an agent wrote it,
// or a program did through a key or on a person's behalf (a lull check, a
// run end's line). A person's own key's message (hop 0, 0105) is the
// person's.
func keyTurn(m store.Message) bool {
	if m.Author.Kind == "agent" {
		return true
	}
	return m.Via != nil && !(m.Via.KeyID != "" && m.Hop == 0)
}

// exchangeFor builds an Exchange from stored messages, marking each as from
// a person or an agent (keyTurn).
func exchangeFor(authorID, author string, agent bool, body string, artifact bool, prev []store.Message) Exchange {
	x := Exchange{AuthorID: authorID, Author: author, Agent: agent, Body: body, Artifact: artifact}
	for _, m := range prev {
		name := m.Author.Name
		if name == "" {
			name = m.Author.Handle
		}
		x.Prev = append(x.Prev, Turn{AuthorID: m.Author.ID, Author: name, Agent: keyTurn(m),
			Body: m.Body, Artifact: len(m.Attachments) > 0 || m.Task != nil})
	}
	return x
}

// guard decides on x, asking extra prompts (the hop-limit question) in the
// same batch as the guard's own.
func (s *Service) guard(ctx context.Context, x Exchange, extra map[string]Prompt) (GuardDecision, Answers, error) {
	start := time.Now()
	f := AnalyzeExchange(x, s.Guard)
	var ans Answers
	if !f.Social {
		batch := GuardPrompts(x, f)
		for k, p := range extra {
			batch[k] = p
		}
		var err error
		if ans, err = s.Router.Ask.Ask(ctx, batch); err != nil {
			return GuardDecision{}, nil, err
		}
	}
	d := DecideGuard(x, f, ans, s.Guard)
	var targets []string
	for _, t := range x.Targets {
		targets = append(targets, t.Handle)
	}
	s.log().Info("system1 guard", "author", x.Author, "targets", strings.Join(targets, ","), "verdict", d.Verdict, "why", d.Why,
		"handoff", fmt.Sprint(d.Handoff), "circles", round2(d.Circles), "run", f.AgentRun, "repeat", f.RepeatOf, "artifact", f.NewArtifact,
		"sequence", f.Chain, "revisit", f.Revisit, "fanout", len(x.Siblings),
		"ms", time.Since(start).Milliseconds())
	return d, ans, nil
}

// HoldReason is shown when the guard stops agents going in circles.
const HoldReason = "going in circles"

// GuardPost checks a post before it is stored. When an agent's message (or
// one posted with a key acting as an agent) would wake other agents, it
// asks whether each wake is a real handoff and whether the agents are going
// in circles, and sets p.Hold (and p.HoldReason to stop a loop). People's
// own messages, from the web or their own key (0105), pass untouched. If the model cannot be asked, the post passes and the hop limit
// and room budget still apply. Past the hop limit, in a room with
// agent_hops_check on, it also judges whether the hand-off is the next step
// of real work and, only when it confidently is, sets p.PastLimitHop.
func (s *Service) GuardPost(ctx context.Context, p store.Post) store.Post {
	if s == nil {
		return p
	}
	kind, _, err := s.Store.MemberKind(ctx, p.AuthorID)
	// A person's own message passes untouched: from the web, through their
	// own key (p.PersonKey, 0105) or their interactive session
	// (p.ViaSession, 0068); its mentions wake exactly whom they name. A
	// lull check (p.Check) is posted for a person by the server: it passes
	// the guard like an agent's message.
	if err != nil || (kind == "person" && (p.KeyID == "" || p.ViaSession != "" || p.PersonKey) && !p.Check) {
		return p
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	targets, err := s.Store.WakeTargets(ctx, p)
	if err != nil || len(targets) == 0 {
		return p
	}
	// Enough of the conversation to reach back to the person's message
	// in a sequence through every agent in the room (0084).
	roomAgents, err := s.Store.RoomAgentCount(ctx, p.RoomID)
	if err != nil {
		s.log().Warn("system1 guard: room agents", "err", err)
	}
	tail, err := s.Store.ConversationTail(ctx, p.RoomID, p.ThreadID, min(max(8, roomAgents+2), 24))
	if err != nil {
		s.log().Warn("system1 guard: conversation", "err", err)
		return p
	}
	author := ""
	if m, err := s.Store.MemberByID(ctx, p.AuthorID); err == nil {
		author = m.Name
		if author == "" {
			author = m.Handle
		}
	}
	x := exchangeFor(p.AuthorID, author, true, p.Body, len(p.AssetIDs) > 0, tail)
	x.RoomAgents = roomAgents
	for _, t := range targets {
		x.Targets = append(x.Targets, Agent{ID: t.ID, Handle: t.Handle, Name: t.Name, Role: t.Role})
	}
	if x.Siblings, err = s.Store.RunSiblings(ctx, p.KeyID); err != nil {
		s.log().Warn("system1 guard: fan-out", "err", err)
	}
	// Past the hop limit, in a room that asks for it: judge the hand-off
	// with the whole chain (0036), in the guard's batch.
	lj := s.pastLimit(ctx, p, x)
	var extra map[string]Prompt
	if lj != nil && lj.ruled == "" {
		extra = map[string]Prompt{"limit": lj.prompt}
	}
	d, ans, err := s.guard(ctx, x, extra)
	if err != nil {
		s.log().Warn("system1 guard: model not asked; hop limits only", "err", err)
		if lj != nil {
			s.logLimit(x, lj, LimitDecision{Why: "System 1 not asked: " + err.Error(), P: -1})
		}
		return p
	}
	if len(d.Hold) > 0 {
		p.Hold = d.Hold
		if d.Verdict == Stop {
			p.HoldReason = HoldReason
		}
	}
	// The next turn in a sequence the person asked for goes on past the
	// hop limit, up to the ceiling (the store checks both again).
	if d.Sequence && len(d.Hold) < len(x.Targets) {
		lim := s.Limits
		if lim == (store.Limits{}) {
			lim = store.DefaultLimits
		}
		if info, err := s.Store.NextHop(ctx, p, lim); err == nil && info.PastLimit() && info.Hop <= info.Ceiling {
			p.SequenceHop = info.Hop
		}
	}
	if lj != nil {
		ld := DecideLimit(lj.facts, d, ans, s.HopLimit)
		s.logLimit(x, lj, ld)
		if ld.Extend {
			p.PastLimitHop = lj.info.Hop
		}
	}
	return p
}

// limitJudgment is a hand-off past the hop limit being judged.
type limitJudgment struct {
	info   store.HopInfo
	x      Exchange // with the whole chain
	facts  LimitFacts
	ruled  string // why code holds it without asking, or ""
	prompt Prompt
	how    string // how the chain was put to Laya: whole or summarised
	start  time.Time
}

// pastLimit prepares the judgment when p would be held by its room's hop
// limit and the room turned the check on; nil otherwise (the store's limit
// then applies as before).
func (s *Service) pastLimit(ctx context.Context, p store.Post, x Exchange) *limitJudgment {
	lim := s.Limits
	if lim == (store.Limits{}) {
		lim = store.DefaultLimits
	}
	info, err := s.Store.NextHop(ctx, p, lim)
	if err != nil {
		s.log().Warn("system1 guard: hop limit", "err", err)
		return nil
	}
	if !info.Check || !info.PastLimit() {
		return nil
	}
	lj := &limitJudgment{info: info, start: time.Now()}
	// The whole chain: up to the ceiling's worth of turns (two messages a
	// turn), and the person's message before it.
	tail, err := s.Store.ConversationTail(ctx, p.RoomID, p.ThreadID, min(2*info.Ceiling+4, 48))
	if err != nil {
		lj.ruled = "could not read the chain"
		lj.x, lj.facts = x, AnalyzeLimit(x, info.Hop, info.Limit, info.Ceiling, s.HopLimit)
		return lj
	}
	lj.x = exchangeFor(x.AuthorID, x.Author, x.Agent, x.Body, x.Artifact, tail)
	lj.x.Targets = x.Targets
	lj.facts = AnalyzeLimit(lj.x, info.Hop, info.Limit, info.Ceiling, s.HopLimit)
	if lj.ruled = RuleOutLimit(lj.facts); lj.ruled == "" {
		lj.prompt, lj.how = LimitPrompt(lj.x, lj.facts, s.HopLimit)
	}
	return lj
}

// logLimit logs a decision at the hop limit, like the guard's.
func (s *Service) logLimit(x Exchange, lj *limitJudgment, d LimitDecision) {
	var targets []string
	for _, t := range x.Targets {
		targets = append(targets, t.Handle)
	}
	verdict := "hold"
	if d.Extend {
		verdict = "extend"
	}
	s.log().Info("system1 guard: hop limit", "author", x.Author, "targets", strings.Join(targets, ","), "verdict", verdict, "why", d.Why,
		"p", round2(d.P), "hop", lj.info.Hop, "limit", lj.info.Limit, "ceiling", lj.info.Ceiling, "turns", len(lj.facts.Turns),
		"chain", lj.how, "ms", time.Since(lj.start).Milliseconds())
}
