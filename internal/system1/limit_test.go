package system1

import (
	"fmt"
	"strings"
	"testing"
)

var (
	rexA   = Agent{ID: "r", Handle: "rex", Name: "Rex", Role: "Reviewer"}
	brenda = Turn{Author: "Brennan", Body: "@elliot build the retry button, then get rex to review it"}
)

// reviewLoop is a productive lead → worker → reviewer loop past the limit:
// every round brings a new commit or a concrete finding.
func reviewLoop(body string) Exchange {
	return Exchange{AuthorID: "e", Author: "Elliot", Agent: true, Body: body, Targets: []Agent{rexA}, Prev: []Turn{brenda,
		agentTurn("e", "Elliot", "@rex retry button is in commit 1a2b3c4, please review"),
		agentTurn("r", "Rex", "@elliot two problems: the timer isn't reset after a retry, and retry.go ignores the context. Please fix"),
		agentTurn("e", "Elliot", "@rex fixed both in 5d6e7f8, please review again"),
		agentTurn("r", "Rex", "@elliot the timer is fixed but TestRetryCancel now fails in retry_test.go. Please look"),
	}}
}

func limitAns(next float64) Answers {
	return Answers{"limit.next": {Type: "choice", Probabilities: map[string]float64{"yes": next, "no": 1 - next}}}
}

func wakeGuard() GuardDecision {
	return GuardDecision{Verdict: Wake, Why: "a handoff", Circles: 0.2, Hold: map[string]bool{}}
}

func TestAnalyzeLimit(t *testing.T) {
	x := reviewLoop("@rex TestRetryCancel fixed in 9a8b7c6, please review once more")
	f := AnalyzeLimit(x, 7, 6, 12, LimitSettings{})
	if len(f.Turns) != 6 || f.Turns[0].Agent || !f.Turns[5].Work || !f.NewWorkRecent || f.NearRepeat != "" || RuleOutLimit(f) != "" {
		t.Fatalf("productive loop: %+v, ruled %q", f, RuleOutLimit(f))
	}
	// Same words, but a new commit: not a repeat.
	x = reviewLoop("@rex fixed both in 0f0e0d0, please review again")
	if f := AnalyzeLimit(x, 7, 6, 12, LimitSettings{}); f.NearRepeat != "" {
		t.Fatalf("a new commit counted as a repeat: %+v", f)
	}
	// Same words and the same commit: a near-identical repeat.
	x = reviewLoop("@rex fixed both in 5d6e7f8, please review again")
	f = AnalyzeLimit(x, 7, 6, 12, LimitSettings{})
	if f.NearRepeat != "Elliot" || f.NearAgo != 2 || !strings.Contains(RuleOutLimit(f), "repeats what Elliot said") {
		t.Fatalf("repeat: %+v %q", f, RuleOutLimit(f))
	}
}

func TestRuleOutLimit(t *testing.T) {
	plan := agentTurn("e", "Elliot", "@rex can you look at the plan?")
	for _, c := range []struct {
		name string
		x    Exchange
		hop  int
		want string
	}{
		{"past the ceiling", reviewLoop("@rex TestRetryCancel fixed in 9a8b7c6, please review once more"), 13, "past the ceiling"},
		{"thanks", reviewLoop("Thanks @rex!"), 7, "only thanks"},
		{"nothing new since the person", Exchange{AuthorID: "e", Author: "Elliot", Agent: true, Body: "@rex what do you think?", Targets: []Agent{rexA},
			Prev: []Turn{brenda, plan, agentTurn("r", "Rex", "@elliot what do you think?")}}, 7, "no new file, code or commit since Brennan spoke"},
		{"nothing new lately", Exchange{AuthorID: "e", Author: "Elliot", Agent: true, Body: "@rex shall we sync on it?", Targets: []Agent{rexA},
			Prev: []Turn{brenda, agentTurn("e", "Elliot", "@rex plan in plan.md, please review"), agentTurn("r", "Rex", "@elliot let's discuss the approach first"),
				agentTurn("e", "Elliot", "@rex sure, which part worries you?"), agentTurn("r", "Rex", "@elliot the approach in general")}}, 7, "nothing new in the last three agent turns"},
	} {
		f := AnalyzeLimit(c.x, c.hop, 6, 12, LimitSettings{})
		if got := RuleOutLimit(f); !strings.Contains(got, c.want) {
			t.Errorf("%s: ruled out %q, want %q", c.name, got, c.want)
		}
		// Ruled out holds whatever the model and the guard say.
		if d := DecideLimit(f, wakeGuard(), limitAns(0.99), LimitSettings{}); d.Extend || d.P != -1 {
			t.Errorf("%s: extended %+v", c.name, d)
		}
	}
}

func TestDecideLimit(t *testing.T) {
	x := reviewLoop("@rex TestRetryCancel fixed in 9a8b7c6, please review once more")
	f := AnalyzeLimit(x, 7, 6, 12, LimitSettings{})
	quiet := GuardDecision{Verdict: Quiet, Why: "not a handoff", Circles: 0.1}
	stop := GuardDecision{Verdict: Stop, Why: "going in circles", Circles: 0.7}
	circling := wakeGuard()
	circling.Circles = 0.58
	for _, c := range []struct {
		name   string
		g      GuardDecision
		ans    Answers
		extend bool
		why    string
	}{
		{"approve", wakeGuard(), limitAns(0.9), true, "the next step of real work"},
		{"just at the bar", wakeGuard(), limitAns(0.8), true, "next step"},
		{"unsure", wakeGuard(), limitAns(0.7), false, "not sure"},
		{"model says circles", wakeGuard(), limitAns(0.1), false, "not sure"},
		{"guard: quiet", quiet, limitAns(0.95), false, "guard: not a handoff"},
		{"guard: stop", stop, limitAns(0.95), false, "guard: going in circles"},
		{"guard's circles too high", circling, limitAns(0.95), false, "may be going in circles"},
		{"no answer (fail closed)", wakeGuard(), Answers{}, false, "did not answer"},
		{"nil answers (fail closed)", wakeGuard(), nil, false, "did not answer"},
	} {
		d := DecideLimit(f, c.g, c.ans, LimitSettings{})
		if d.Extend != c.extend || !strings.Contains(d.Why, c.why) {
			t.Errorf("%s: %+v, want extend %v (%s)", c.name, d, c.extend, c.why)
		}
	}
	// The ceiling: even a certain model can't extend past it.
	f.Hop = 13
	if d := DecideLimit(f, wakeGuard(), limitAns(1), LimitSettings{}); d.Extend {
		t.Fatalf("extended past the ceiling: %+v", d)
	}
}

func TestLimitPrompt(t *testing.T) {
	x := reviewLoop("@rex TestRetryCancel fixed in 9a8b7c6, please review once more")
	f := AnalyzeLimit(x, 7, 6, 12, LimitSettings{})
	p, how := LimitPrompt(x, f, LimitSettings{})
	if how != "whole" || len(p.State) > maxState {
		t.Fatalf("short chain %s (%d): %s", how, len(p.State), p.State)
	}
	for _, want := range []string{"Agent Elliot hands off to Agent Rex at agent turn 7 in a row; this room allows 6.", "5 of 5 agent turns brought new work",
		"passed it back and forth 4 times", "Latest first: Agent Elliot: @rex TestRetryCancel fixed", "| Person Brennan: @elliot build the retry button"} {
		if !strings.Contains(p.State, want) {
			t.Errorf("state lacks %q:\n%s", want, p.State)
		}
	}
	if q := p.Questions["next"]; q.Criteria["yes"] == "" || q.Criteria["no"] == "" {
		t.Fatalf("question %+v", q)
	}
}

// A chain too long for Laya's state is summarised turn by turn, and as a
// last resort its oldest agent turns are left out; the person's request is
// always kept.
func TestChainStateSummarisesLongChains(t *testing.T) {
	long := strings.Repeat("The retry path now records each attempt and its error in the upload log so support can see it. ", 4)
	x := reviewLoop("@rex fixed the cancel test in 9a8b7c6. " + long + "Please review once more.")
	for i := range x.Prev[1:] {
		x.Prev[i+1].Body += " " + long
	}
	f := AnalyzeLimit(x, 7, 6, 12, LimitSettings{})
	state, how := ChainState(x, f, maxState)
	if how != "summarised" || len(state) > maxState {
		t.Fatalf("%s (%d chars): %s", how, len(state), state)
	}
	// One line per turn, each its first sentence; new work is marked.
	if n := strings.Count(state, " | "); n != len(f.Turns)-1 {
		t.Errorf("%d separators for %d turns: %s", n, len(f.Turns), state)
	}
	for _, want := range []string{"Agent Elliot: fixed the cancel test in 9a8b7c6. [new work]", "Agent Rex: two problems", "Person Brennan: build the retry button"} {
		if !strings.Contains(state, want) {
			t.Errorf("summary lacks %q:\n%s", want, state)
		}
	}
	if strings.Contains(state, "support can see it") {
		t.Errorf("not summarised: %s", state)
	}
	// Much longer: the oldest agent turns go, the person's request stays.
	for i := 0; i < 30; i++ {
		who, id := "Rex", "r"
		if i%2 == 1 {
			who, id = "Elliot", "e"
		}
		x.Prev = append(x.Prev, agentTurn(id, who, fmt.Sprintf("@someone round %d: see commit %07x for the change in retry.go.", i, 0xabc000+i)))
	}
	f = AnalyzeLimit(x, 12, 6, 12, LimitSettings{})
	state, how = ChainState(x, f, maxState)
	if !strings.Contains(how, "turns left out") || len(state) > maxState || !strings.Contains(state, "earlier turns left out") ||
		!strings.HasSuffix(state, "Person Brennan: build the retry button, then get rex to review it") {
		t.Fatalf("%s (%d chars): %s", how, len(state), state)
	}
}
