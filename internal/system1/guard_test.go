package system1

import (
	"strings"
	"testing"
)

var tyrellA = Agent{ID: "t", Handle: "tyrell", Name: "Tyrell", Role: "Design"}

func exch(body string, prev ...Turn) Exchange {
	return Exchange{AuthorID: "e", Author: "Elliot", Agent: true, Body: body, Targets: []Agent{tyrellA}, Prev: prev}
}

func agentTurn(id, name, body string) Turn {
	return Turn{AuthorID: id, Author: name, Agent: true, Body: body}
}

func TestAnalyzeExchange(t *testing.T) {
	person := Turn{Author: "Brennan", Body: "@elliot pick a color with tyrell"}
	x := exch("@tyrell which color should the button be?", person,
		agentTurn("e", "Elliot", "@tyrell which color should the button be?"),
		agentTurn("t", "Tyrell", "@elliot what color do you prefer?"))
	f := AnalyzeExchange(x, GuardSettings{})
	if f.AgentRun != 3 || f.Person != "Brennan" || f.RepeatOf != "Elliot" || f.RepeatAgo != 2 || f.NewArtifact || f.Social || f.Handoffs[0] != 2 {
		t.Fatalf("facts %+v", f)
	}
	p := CirclesPrompt(x, f)
	for _, want := range []string{"3 agent messages in a row since Person Brennan spoke.", "passed it back and forth 2 times", "This repeats what Elliot said two messages ago.",
		"No new file, code or commit since Brennan spoke.", "Agent Elliot: @tyrell which color", "| Agent Tyrell: @elliot what color", "| Person Brennan:"} {
		if !strings.Contains(p.State, want) {
			t.Errorf("circles state lacks %q:\n%s", want, p.State)
		}
	}
	if h := HandoffPrompt(x, tyrellA).State; h != "Agent Elliot asks Agent Tyrell: which color should the button be?" {
		t.Errorf("handoff state %q", h)
	}
	if f := AnalyzeExchange(exch("Thanks again @tyrell, great working with you!"), GuardSettings{}); !f.Social {
		t.Error("thanks is not social")
	}
	if f := AnalyzeExchange(exch("@tyrell PR 42 is up: https://x.test/pr/42"), GuardSettings{}); !f.NewArtifact {
		t.Error("a link is not an artifact")
	}
}

func guardAns(handoff, circles float64) Answers {
	return Answers{
		"h0.handoff":   {Type: "choice", Probabilities: map[string]float64{"handoff": handoff, "close": 1 - handoff}},
		"loop.circles": {Type: "choice", Probabilities: map[string]float64{"circles": circles, "progress": 1 - circles}},
	}
}

func TestDecideGuard(t *testing.T) {
	person := Turn{Author: "Brennan", Body: "@elliot go"}
	for _, c := range []struct {
		name string
		x    Exchange
		ans  Answers
		want string
	}{
		{"handoff", exch("@tyrell can you design the button?", person), guardAns(0.9, 0.1), Wake},
		{"not a handoff", exch("@tyrell the build is green", person), guardAns(0.2, 0.1), Quiet},
		{"thanks", exch("Thanks @tyrell!", person), Answers{}, Quiet},
		{"thanks ping-pong", exch("Thanks again @tyrell!", person, agentTurn("e", "Elliot", "Thanks @tyrell"), agentTurn("t", "Tyrell", "Thank you @elliot")), Answers{}, Stop},
		{"model says circles", exch("@tyrell let's sync on it", person, agentTurn("t", "Tyrell", "@elliot shall we sync?")), guardAns(0.9, 0.8), Stop},
		{"circles, but new work", exch("@tyrell new build at https://x.test/b/2", person, agentTurn("t", "Tyrell", "@elliot shall we sync?")), guardAns(0.9, 0.8), Wake},
		{"repeat with nothing new", exch("@tyrell which color should it be?", person, agentTurn("e", "Elliot", "@tyrell which color should it be?"), agentTurn("t", "Tyrell", "@elliot you pick")), guardAns(0.9, 0.1), Stop},
		{"long chains need clearer handoffs", exch("@tyrell maybe look at it", person, agentTurn("t", "Tyrell", "a"), agentTurn("e", "Elliot", "b"), agentTurn("t", "Tyrell", "c"), agentTurn("e", "Elliot", "d"), agentTurn("t", "Tyrell", "e")), guardAns(0.58, 0.1), Quiet},
	} {
		f := AnalyzeExchange(c.x, GuardSettings{})
		d := DecideGuard(c.x, f, c.ans, GuardSettings{})
		if d.Verdict != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, d.Verdict, d.Why, c.want)
		}
		if (d.Verdict == Wake) == d.Hold["t"] {
			t.Errorf("%s: hold %v for verdict %s", c.name, d.Hold, d.Verdict)
		}
	}
}

func TestAnalyzeExchangeCountsTurns(t *testing.T) {
	person := Turn{Author: "Brennan", Body: "@elliot break it into tasks, then hand off"}
	// Elliot posts several tasks and notes in one run, then hands off.
	x := exch("@tyrell please design the icon", person,
		agentTurn("e", "Elliot", "**Task:** Design the icon"),
		agentTurn("e", "Elliot", "**Task:** Write the API"),
		agentTurn("e", "Elliot", "Planned: design the icon"))
	f := AnalyzeExchange(x, GuardSettings{})
	if f.AgentRun != 1 || f.RepeatOf != "" {
		t.Fatalf("one turn, no repeat of his own turn: %+v", f)
	}
	// Two turns each of two messages: Tyrell then Elliot.
	x = exch("@tyrell which color should it be?", person,
		agentTurn("t", "Tyrell", "@elliot which color should it be?"), agentTurn("t", "Tyrell", "thinking"),
		agentTurn("e", "Elliot", "hmm"))
	if f := AnalyzeExchange(x, GuardSettings{}); f.AgentRun != 2 || f.RepeatOf != "Tyrell" || f.RepeatAgo != 1 {
		t.Fatalf("turns: %+v", f)
	}
}

// A long message is read from the paragraph that mentions the target, so a
// request at the end of a report is seen; a short one is read whole.
func TestHandoffText(t *testing.T) {
	tyrell := Agent{ID: "t", Handle: "tyrell", Name: "Tyrell"}
	report := strings.Repeat("The adapters are written and all 31 tests pass. ", 30)
	long := report + "\n\nOne more thing.\n\n@Tyrell please review #0014 next.\n\nThanks."
	if got := handoffText(long, tyrell); got != "@Tyrell please review #0014 next." {
		t.Errorf("long: %q", got)
	}
	if !strings.Contains(HandoffPrompt(Exchange{Author: "Elliot", Agent: true, Body: long}, tyrell).State, "please review #0014") {
		t.Error("the prompt lacks the request")
	}
	short := "Done.\n\n@tyrell please review."
	if got := handoffText(short, tyrell); got != short {
		t.Errorf("short: %q", got)
	}
	// Named without an @: the paragraph that names it.
	if got := handoffText(report+"\n\nIt's ready for Tyrell to review again.\n\nNotes are on main.", tyrell); got != "It's ready for Tyrell to review again." {
		t.Errorf("named: %q", got)
	}
	// No mention (a thread reply): the end of the message.
	if got := handoffText(report+"\n\nCan you review it?", tyrell); !strings.HasSuffix(got, "Can you review it?") || len(got) > maxState {
		t.Errorf("no mention: %q", got)
	}
}

func TestNoAction(t *testing.T) {
	for text, want := range map[string]bool{
		"@joey FYI the fix is merged and deployed.":                         true,
		"@elliot it's merged. Nothing else is needed from you on this one.": true,
		"no need to reply, just closing the loop":                           true,
		"FYI the build is red. Can you take a look?":                        false,
		"FYI, please rerun the suite":                                       false,
		"@tyrell please review #0002 again":                                 false,
		"I've fixed #0002 and it's ready for Tyrell to review again.":       false,
	} {
		if got := NoAction(text); got != want {
			t.Errorf("NoAction(%q) = %v", text, got)
		}
	}
}
