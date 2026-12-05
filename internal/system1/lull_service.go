package system1

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// Lulls runs lull checks (lull.go) for every team due one, and idle checks
// (idle.go) for claimed tasks whose agent has stopped.
type Lulls struct {
	Store *store.Store
	// Ask is the model; nil when System 1 is off, and then code's rules
	// alone decide.
	Ask Asker
	// Guard is System 1's guard on agents waking agents (Service.GuardPost);
	// the check's wake goes through it like any agent's. Nil skips it.
	Guard func(ctx context.Context, p store.Post) store.Post
	// Limits on agents waking agents; the room's own settings apply on top.
	Limits   store.Limits
	Settings LullSettings
	Log      *slog.Logger
	// Now is the clock (tests move it on); nil is time.Now.
	Now func() time.Time
	// JobWait is how long a pipeline job may wait before a job check
	// (jobs.go) wakes the lead; 0 is store.JobWaitLimit.
	JobWait time.Duration
}

// LullResult is one team's lull check.
type LullResult struct {
	Team     string
	Decision LullDecision
	// Message is the check posted in the room when the lead was woken; Runs
	// are the runs it started (none when a limit held the wake).
	Message *store.Message
	Runs    []store.Run
}

// LullRecent is how many of the team's latest messages a check reads.
const LullRecent = 6

func (s *Lulls) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Lulls) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Run runs lull checks, idle checks (idle.go), free checks (free.go) and
// job checks (jobs.go) every interval until ctx ends.
func (s *Lulls) Run(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if _, err := s.Tick(ctx); err != nil {
			s.log().Error("lull checks", "err", err)
		}
		if _, err := s.IdleTick(ctx); err != nil {
			s.log().Error("idle checks", "err", err)
		}
		if _, err := s.FreeTick(ctx); err != nil {
			s.log().Error("free checks", "err", err)
		}
		if _, err := s.JobTick(ctx); err != nil {
			s.log().Error("job checks", "err", err)
		}
		if _, err := s.DispatchTick(ctx); err != nil {
			s.log().Error("dispatch checks", "err", err)
		}
	}
}

// Tick runs one pass: a check for each team due one.
func (s *Lulls) Tick(ctx context.Context) ([]LullResult, error) {
	now := s.now()
	teams, err := s.Store.LullTeams(ctx, now)
	if err != nil {
		return nil, err
	}
	var out []LullResult
	for _, t := range teams {
		r, err := s.check(ctx, t, now)
		if err != nil {
			s.log().Warn("lull check", "team", t.Slug, "err", err)
			continue
		}
		if r != nil {
			out = append(out, *r)
		}
	}
	return out, nil
}

func (s *Lulls) check(ctx context.Context, t store.LullTeam, now time.Time) (*LullResult, error) {
	start := time.Now()
	lc, err := s.Store.LullContext(ctx, t, LullRecent)
	if err != nil {
		return nil, err
	}
	l := Lull{Team: t.Name, Lead: Agent{ID: t.Lead.ID, Handle: t.Lead.Handle, Name: orHandle(t.Lead.Name, t.Lead.Handle), Role: t.Lead.Role},
		Minutes: t.Minutes, Quiet: now.Sub(t.LastAt), Working: lc.Working, Woke: t.WokeAt != nil, Changed: lc.State != t.State, At: now}
	// The team's instruction (0048): a pause rules the check out, and its
	// text is weighed like a request to wait and quoted in the wake.
	if in, err := s.Store.ActiveInstruction(ctx, t.ID, now); err != nil {
		return nil, err
	} else if in != nil {
		l.Instruction, l.InstructionBy, l.Paused = in.Text, in.Who(), in.PausedAt(now)
		// A new instruction since the lead was last woken is a change: it
		// isn't posted in the rooms (0082), so the room's state can't
		// show it.
		if t.WokeAt != nil && in.SetAt.After(*t.WokeAt) {
			l.Changed = true
		}
	}
	for _, k := range lc.Waiting {
		switch k.Status {
		case "open":
			l.Open++
		case "blocked":
			l.Blocked++
		case "needs_review", "in_review":
			l.Review++
		}
	}
	for _, m := range lc.Recent {
		l.Prev = append(l.Prev, Line{AuthorID: m.Author.ID, Author: orHandle(m.Author.Name, m.Author.Handle),
			Agent: m.Author.Kind == "agent" || m.Via != nil, Body: m.Body, At: m.CreatedAt})
	}
	switch {
	case len(lc.Rooms) == 0:
		l.CantWake = "no room of the team where the team's owner can wake the lead"
	case !lc.RunnerOnline:
		l.CantWake = "the lead's runner is offline"
	case !lc.RunsLeft:
		l.CantWake = "the lead has used its runs for today"
	}
	f := AnalyzeLull(l)
	// One decision per lull: a second server, or a tick that overlaps,
	// does not decide it again.
	if ok, err := s.Store.ClaimLullCheck(ctx, t.ID, t.CheckedAt, now); err != nil || !ok {
		return nil, err
	}
	var ans Answers
	if RuleOutLull(l, f) == "" && !Stalled(l) && s.Ask != nil {
		actx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ans, err = s.Ask.Ask(actx, LullPrompts(l, f))
		cancel()
		if err != nil {
			// A timer can wait: try again after another lull.
			s.log().Warn("lull check: model not asked; not waking the lead", "team", t.Slug, "err", err)
			return &LullResult{Team: t.Slug, Decision: LullDecision{Why: "model not available", Over: -1}}, nil
		}
	}
	d := DecideLull(l, f, ans, s.Settings)
	res := &LullResult{Team: t.Slug, Decision: d}
	if d.Wake {
		msg, err := s.wake(ctx, t, lc, l)
		if err != nil {
			return nil, err
		}
		res.Message = &msg
		if res.Runs, err = s.Store.RunsForMessage(ctx, msg.ID); err != nil {
			return nil, err
		}
		if err := s.Store.MarkLullWoke(ctx, t.ID, lc.State, now); err != nil {
			return nil, err
		}
	}
	s.log().Info("system1 lull", "team", t.Slug, "lead", t.Lead.Handle, "wake", d.Wake, "why", d.Why, "over", round2(d.Over),
		"quiet_min", int(l.Quiet.Minutes()), "open", l.Open, "blocked", l.Blocked, "review", l.Review,
		"runs", len(res.Runs), "ms", time.Since(start).Milliseconds())
	return res, nil
}

// wake posts the check in the room with the most waiting tasks, on the team
// owner's behalf, @mentioning the lead. The post goes through the guard and
// PostMessage's limits like an agent's; a held wake flags the message for
// a person and tells the lead's owner, who can let it continue.
func (s *Lulls) wake(ctx context.Context, t store.LullTeam, lc store.LullContext, l Lull) (store.Message, error) {
	rm := lc.Rooms[0]
	p := store.Post{RoomID: rm.ID, AuthorID: t.OwnerID, KeyLabel: store.LullLabel, Check: true, Body: LullBody(l, t.Slug)}
	if s.Guard != nil {
		p = s.Guard(ctx, p)
	}
	lim := s.Limits
	if lim == (store.Limits{}) {
		lim = store.DefaultLimits
	}
	return s.Store.PostMessage(ctx, p, lim)
}

// LullBody is the check's message: it wakes the lead and says why, so
// everyone in the room sees what woke it.
func LullBody(l Lull, team string) string {
	var parts []string
	if l.Open > 0 {
		parts = append(parts, fmt.Sprintf("%d open", l.Open))
	}
	if l.Blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked", l.Blocked))
	}
	if l.Review > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting for review", l.Review))
	}
	return fmt.Sprintf("@%s the team's rooms have been quiet for %s and team %s has %s waiting (%s). "+
		"As the team's lead, please hand them out: list_tasks with team %q, then @mention the right agent in each task's thread.",
		l.Lead.Handle, minutes(l.Quiet), team, count(l.Open+l.Blocked+l.Review, "task", "tasks"), strings.Join(parts, ", "), team) +
		instructionLine(l.Instruction, l.InstructionBy)
}

// instructionLine quotes the team's instruction (0048) in a check's
// message, so the lead weighs it before handing out work. It is made inert:
// the check is posted as the team's owner, and the instruction's text was
// written by someone else.
func instructionLine(text, by string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return "\n\nThe team instruction (set by " + inert(by) + ") is in force; follow it before handing out or starting work:\n\n> " +
		strings.ReplaceAll(inert(text), "\n", "\n> ")
}

func orHandle(name, handle string) string {
	if name != "" {
		return name
	}
	return handle
}
