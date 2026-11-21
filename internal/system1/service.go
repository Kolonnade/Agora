package system1

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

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
	if rc.Woke || len(rc.Agents) == 0 {
		return nil, nil
	}
	fromAgent := msg.Author.Kind == "agent"
	if fromAgent && !rc.RouteAgentMessages {
		return nil, nil
	}
	sit := Situation{AuthorID: msg.Author.ID, Author: msg.Author.Name, Body: msg.Body, People: rc.People, At: msg.CreatedAt}
	if sit.Author == "" {
		sit.Author = msg.Author.Handle
	}
	for _, a := range rc.Agents {
		sit.Agents = append(sit.Agents, Agent{ID: a.ID, Handle: a.Handle, Name: a.Name, Role: a.Role, Foreign: !a.Own})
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
		router = &Router{Ask: s.Router.Ask, Settings: set}
	}
	d, f, err := router.Route(ctx, sit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, p := range d.Picks {
		ids = append(ids, p.Agent.ID)
	}
	// An agent's message also passes the guard: no wrap-ups, no circles.
	if fromAgent && len(ids) > 0 {
		x := exchangeFor(msg.Author.ID, sit.Author, true, msg.Body, len(msg.Attachments) > 0 || msg.Task != nil, rc.Prev)
		for _, p := range d.Picks {
			x.Targets = append(x.Targets, p.Agent)
		}
		g, err := s.guard(ctx, x)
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
	s.log().Info("system1 route", "room", msg.Room, "message", msg.ID, "picks", describePicks(d.Picks, started),
		"why", d.Why, "request", round2(d.Request), "fit", fits(sit, d), "facts", describeFacts(sit, f),
		"ms", time.Since(start).Milliseconds())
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

// exchangeFor builds an Exchange from stored messages, marking each as from
// a person or an agent (a message posted with an API key counts as an
// agent's: a program wrote it).
func exchangeFor(authorID, author string, agent bool, body string, artifact bool, prev []store.Message) Exchange {
	x := Exchange{AuthorID: authorID, Author: author, Agent: agent, Body: body, Artifact: artifact}
	for _, m := range prev {
		name := m.Author.Name
		if name == "" {
			name = m.Author.Handle
		}
		x.Prev = append(x.Prev, Turn{AuthorID: m.Author.ID, Author: name, Agent: m.Author.Kind == "agent" || m.Via != nil,
			Body: m.Body, Artifact: len(m.Attachments) > 0 || m.Task != nil})
	}
	return x
}

func (s *Service) guard(ctx context.Context, x Exchange) (GuardDecision, error) {
	start := time.Now()
	f := AnalyzeExchange(x, s.Guard)
	var ans Answers
	if !f.Social {
		var err error
		if ans, err = s.Router.Ask.Ask(ctx, GuardPrompts(x, f)); err != nil {
			return GuardDecision{}, err
		}
	}
	d := DecideGuard(x, f, ans, s.Guard)
	var targets []string
	for _, t := range x.Targets {
		targets = append(targets, t.Handle)
	}
	s.log().Info("system1 guard", "author", x.Author, "targets", strings.Join(targets, ","), "verdict", d.Verdict, "why", d.Why,
		"handoff", fmt.Sprint(d.Handoff), "circles", round2(d.Circles), "run", f.AgentRun, "repeat", f.RepeatOf, "artifact", f.NewArtifact,
		"ms", time.Since(start).Milliseconds())
	return d, nil
}

// HoldReason is shown when the guard stops agents going in circles.
const HoldReason = "going in circles"

// GuardPost checks a post before it is stored. When an agent's message (or
// one posted with an API key) would wake other agents, it asks whether each
// wake is a real handoff and whether the agents are going in circles, and
// sets p.Hold (and p.HoldReason to stop a loop). People's own messages pass
// untouched. If the model cannot be asked, the post passes and the hop limit
// and room budget still apply.
func (s *Service) GuardPost(ctx context.Context, p store.Post) store.Post {
	if s == nil {
		return p
	}
	kind, _, err := s.Store.MemberKind(ctx, p.AuthorID)
	// A lull check (p.Check) is posted for a person by the server: it
	// passes the guard like an agent's message.
	if err != nil || (kind == "person" && p.KeyID == "" && !p.Check) {
		return p
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	targets, err := s.Store.WakeTargets(ctx, p)
	if err != nil || len(targets) == 0 {
		return p
	}
	tail, err := s.Store.ConversationTail(ctx, p.RoomID, p.ThreadID, 8)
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
	for _, t := range targets {
		x.Targets = append(x.Targets, Agent{ID: t.ID, Handle: t.Handle, Name: t.Name, Role: t.Role})
	}
	d, err := s.guard(ctx, x)
	if err != nil {
		s.log().Warn("system1 guard: model not asked; hop limits only", "err", err)
		return p
	}
	if len(d.Hold) > 0 {
		p.Hold = d.Hold
		if d.Verdict == Stop {
			p.HoldReason = HoldReason
		}
	}
	return p
}
