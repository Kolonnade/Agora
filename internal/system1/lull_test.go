package system1

import (
	"strings"
	"testing"
	"time"
)

func lullBase() Lull {
	return Lull{Team: "Core", Lead: Agent{ID: "lead", Handle: "paige", Name: "Paige"}, Minutes: 30, Quiet: 45 * time.Minute,
		Open: 2, Blocked: 1, Woke: false, Changed: true,
		Prev: []Line{
			{AuthorID: "b", Author: "Brennan", Body: "@elliot please fix the upload retry"},
			{AuthorID: "e", Author: "Elliot", Agent: true, Body: "Fixed in commit 3f2a9c1, task moved to done."},
		}}
}

func TestAnalyzeLull(t *testing.T) {
	l := lullBase()
	f := AnalyzeLull(l)
	if f.Waiting != 3 || f.Hold {
		t.Fatalf("facts %+v", f)
	}
	// The latest person's message asks to wait, even with an agent after it.
	l.Prev = []Line{{Author: "Mina", Body: "Hold off on new work until I'm back from lunch"}, {Author: "Elliot", Agent: true, AuthorID: "e", Body: "OK"}}
	if f := AnalyzeLull(l); !f.Hold || f.HoldBy != "Mina" {
		t.Fatalf("hold %+v", f)
	}
	// An older person's hold, overtaken by a later person's message, does not count.
	l.Prev = []Line{{Author: "Mina", Body: "wait for me before starting"}, {Author: "Brennan", Body: "Mina's back, carry on"}}
	if f := AnalyzeLull(l); f.Hold {
		t.Fatalf("stale hold %+v", f)
	}
	for _, body := range []string{"hold off please", "Don't start anything new", "let's pause here", "stand by", "please wait until Monday"} {
		if !holdRE.MatchString(body) {
			t.Errorf("not a hold: %q", body)
		}
	}
	for _, body := range []string{"The pause button is broken", "start the build", "I'll wait and see", "stop button colour"} {
		if holdRE.MatchString(body) {
			t.Errorf("hold: %q", body)
		}
	}
}

// The no-loop guards: code rules out a wake before the model is asked.
func TestRuleOutLull(t *testing.T) {
	cases := []struct {
		name string
		edit func(*Lull)
		want string
	}{
		{"ok", func(*Lull) {}, ""},
		{"no tasks", func(l *Lull) { l.Open, l.Blocked, l.Review = 0, 0, 0 }, "no tasks waiting"},
		{"review only counts", func(l *Lull) { l.Open, l.Blocked, l.Review = 0, 0, 1 }, ""},
		{"not quiet yet", func(l *Lull) { l.Quiet = 29 * time.Minute }, "less than 30 minutes"},
		{"working", func(l *Lull) { l.Working = 1 }, "still working"},
		{"woke, nothing changed", func(l *Lull) { l.Woke, l.Changed = true, false }, "nothing changed"},
		{"woke, something changed", func(l *Lull) { l.Woke, l.Changed = true, true }, ""},
		{"cannot wake", func(l *Lull) { l.CantWake = "the lead's runner is offline" }, "runner is offline"},
		{"hold", func(l *Lull) { l.Prev = append(l.Prev, Line{Author: "Mina Ray", Body: "hold off until I'm back"}) }, "Mina asked to wait"},
		{"question", func(l *Lull) { l.Prev = append(l.Prev, Line{Author: "Brennan", Body: "Kit, did the backup run?"}) }, "Brennan asked a question"},
		{"question in a link", func(l *Lull) { l.Prev = append(l.Prev, Line{Author: "Brennan", Body: "Done: https://x.test/a?b=1"}) }, ""},
		{"question, stalled", func(l *Lull) {
			l.Prev = append(l.Prev, Line{Author: "Brennan", Body: "Kit, did the backup run?"})
			l.Quiet = StallAfter * 30 * time.Minute
		}, ""},
	}
	for _, c := range cases {
		l := lullBase()
		c.edit(&l)
		got := RuleOutLull(l, AnalyzeLull(l))
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		// A ruled-out lull never wakes, whatever the model says.
		if c.want != "" {
			d := DecideLull(l, AnalyzeLull(l), Answers{"lull.over": {Type: "choice", Probabilities: map[string]float64{"over": 1}}}, LullSettings{})
			if d.Wake || d.Over != -1 {
				t.Errorf("%s: woke %+v", c.name, d)
			}
		}
	}
}

func TestDecideLull(t *testing.T) {
	l := lullBase()
	f := AnalyzeLull(l)
	ans := func(p float64) Answers {
		return Answers{"lull.done": {Type: "choice", Probabilities: map[string]float64{"done": p, "busy": 1 - p}}}
	}
	if d := DecideLull(l, f, ans(0.8), LullSettings{}); !d.Wake || d.Over != 0.8 {
		t.Fatalf("done: %+v", d)
	}
	if d := DecideLull(l, f, ans(0.3), LullSettings{}); d.Wake || !strings.Contains(d.Why, "busy or waiting") {
		t.Fatalf("busy: %+v", d)
	}
	if d := DecideLull(l, f, ans(0.6), LullSettings{Over: 0.7}); d.Wake {
		t.Fatalf("threshold: %+v", d)
	}
	// No model (System 1 off): code's rules alone.
	if d := DecideLull(l, f, nil, LullSettings{}); !d.Wake || d.Over != -1 {
		t.Fatalf("no model: %+v", d)
	}
	// Quiet for StallAfter lull periods: whatever was in progress stalled,
	// so the model is not asked and its "busy" no longer holds the lead back.
	l.Quiet = StallAfter * 30 * time.Minute
	if len(LullPrompts(l, f)) != 0 {
		t.Fatal("asked about a stalled lull")
	}
	if d := DecideLull(l, f, ans(0.1), LullSettings{}); !d.Wake || !strings.Contains(d.Why, "stalled") {
		t.Fatalf("stalled: %+v", d)
	}
	// ... but code's rules still hold.
	l.Woke, l.Changed = true, false
	if d := DecideLull(l, f, nil, LullSettings{}); d.Wake {
		t.Fatalf("stalled, unchanged: %+v", d)
	}
}

func TestLullPrompt(t *testing.T) {
	l := lullBase()
	p := LullPrompt(l, AnalyzeLull(l))
	if p.State != "Agent Elliot: Fixed in commit 3f2a9c1, task moved to done." {
		t.Fatalf("state %q", p.State)
	}
	if q := p.Questions["done"]; q.Criteria["done"] == "" || q.Criteria["busy"] == "" {
		t.Fatalf("question %+v", p.Questions)
	}
	if ps := LullPrompts(l, AnalyzeLull(l)); ps["lull"].State != p.State {
		t.Fatalf("prompts %+v", ps)
	}
	// The whole last turn: consecutive messages by its writer.
	l.Prev = append(l.Prev, Line{Author: "Brennan", Body: "Mina, which design do you prefer?"}, Line{Author: "Brennan", Body: "I need it before Elliot starts."})
	if p := LullPrompt(l, AnalyzeLull(l)); p.State != "Person Brennan: Mina, which design do you prefer? I need it before Elliot starts." {
		t.Fatalf("turn %q", p.State)
	}
	l.Prev = append(l.Prev, Line{Author: "Brennan", Body: strings.Repeat("long words here ", 40)})
	if p := LullPrompt(l, AnalyzeLull(l)); len(p.State) > 200 {
		t.Fatalf("long state (%d): %s", len(p.State), p.State)
	}
}

func TestLullBody(t *testing.T) {
	l := lullBase()
	b := LullBody(l, "core")
	if !strings.HasPrefix(b, "@paige ") || !strings.Contains(b, "quiet for 45 minutes") || !strings.Contains(b, "3 tasks waiting (2 open, 1 blocked)") ||
		!strings.Contains(b, `list_tasks with team "core"`) {
		t.Fatalf("body %q", b)
	}
}

func TestMinutes(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Minute: "1 minute", 90 * time.Minute: "90 minutes", 3 * time.Hour: "3 hours", 72 * time.Hour: "3 days"} {
		if got := minutes(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
