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

// Posted is called after a message is stored. It returns at once; routing
// runs in the background.
func (s *Service) Posted(msg store.Message) {
	if s == nil || !Eligible(msg) {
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
	sit := Situation{AuthorID: msg.Author.ID, Author: msg.Author.Name, Body: msg.Body, People: rc.People, At: msg.CreatedAt}
	if sit.Author == "" {
		sit.Author = msg.Author.Handle
	}
	for _, a := range rc.Agents {
		sit.Agents = append(sit.Agents, Agent{ID: a.ID, Handle: a.Handle, Name: a.Name, Role: a.Role})
	}
	for _, m := range rc.Prev {
		sit.Prev = append(sit.Prev, Line{AuthorID: m.Author.ID, Author: m.Author.Name, Agent: m.Author.Kind == "agent", Body: m.Body,
			At: m.CreatedAt, To: rc.Woken[m.ID]})
	}
	d, f, err := s.Router.Route(ctx, sit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, p := range d.Picks {
		ids = append(ids, p.Agent.ID)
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
