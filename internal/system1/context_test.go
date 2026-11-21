package system1

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Kolonnade/Agora/internal/store"
)

func msgs(lines ...string) []CtxMsg {
	var out []CtxMsg
	for i, l := range lines {
		who, body, _ := strings.Cut(l, ": ")
		out = append(out, CtxMsg{ID: fmt.Sprint(i), Author: who, Handle: strings.ToLower(who), Agent: who == "Elliot" || who == "Tyrell" || who == "Joey", Body: body})
	}
	return out
}

func TestAnalyzeContext(t *testing.T) {
	before := msgs(
		"Brennan: Thread root: plan for onboarding",    // 0 root
		"Sam: here's the export",                       // 1 file (attachment)
		"Mina: lol",                                    // 2 social
		"Sam: the totals are in q3-revenue.csv too",    // 3 file (named)
		"Brennan: @elliot please add rate limiting",    // 4 hand-off start
		"Mina: unrelated chatter about lunch plans",    // 5 asked
		"Elliot: done in PR 9. @tyrell design the 429", // 6 hand-off
		"Sam: a", // 7 recent…
		"Sam: b", "Sam: c", "Sam: d", "Sam: e",
	)
	before[1].Files = []string{"Q3-Revenue.csv"}
	c := ContextCase{Trigger: CtxMsg{Author: "Tyrell", Handle: "tyrell", Agent: true, Body: "@joey chart q3-revenue.csv please"}, Before: before, Thread: true}
	f := AnalyzeContext(c, ContextSettings{})
	want := []string{KeepRoot, KeepFile, DropSocial, KeepFile, KeepHandoff, "", KeepHandoff, KeepRecent, KeepRecent, KeepRecent, KeepRecent, KeepRecent}
	for i, w := range want {
		if f.Reason[i] != w {
			t.Errorf("message %d %q: reason %q, want %q", i, before[i].Body, f.Reason[i], w)
		}
	}
	if f.Vague || f.Social {
		t.Errorf("facts %+v", f)
	}
	p := ContextPrompts(c, f)
	if len(p) != 1 || !strings.Contains(p["c5"].State, `Request: Tyrell: "joey chart q3-revenue.csv please"`) ||
		!strings.Contains(p["c5"].State, `Earlier message: Mina: "unrelated chatter about lunch plans"`) {
		t.Errorf("prompts %+v", p)
	}
	// Not in a thread, the first message is just a message.
	c.Thread = false
	if f := AnalyzeContext(c, ContextSettings{}); f.Reason[0] != "" {
		t.Errorf("root outside a thread: %q", f.Reason[0])
	}
}

func TestVagueAndSocialTriggers(t *testing.T) {
	before := msgs(
		"Brennan: @joey list the five cheapest hotels near Cascais", // 0 the request
		"Joey: Which budget?",           // 1 Joey answers
		"Brennan: under $200 a night",   // 2 Brennan again
		"Sam: are we not in the house?", // 3 someone else
		"Mina: x1", "Mina: x2", "Mina: x3", "Mina: x4", "Mina: x5", "Mina: x6",
	)
	c := ContextCase{Trigger: CtxMsg{Author: "Brennan", Handle: "brennan", Body: "@joey please do what I asked above"}, Before: before}
	f := AnalyzeContext(c, ContextSettings{})
	if !f.Vague || f.Reason[0] != KeepExchange || f.Reason[1] != KeepExchange || f.Reason[2] != KeepExchange || f.Reason[3] != "" {
		t.Errorf("vague: %+v", f)
	}
	if p := ContextPrompts(c, f); len(p) != 0 {
		t.Errorf("a vague trigger asks Laya: %v", p)
	}
	c.Trigger.Body = "morning @joey 👋"
	f = AnalyzeContext(c, ContextSettings{})
	if !f.Social || f.Vague || len(ContextPrompts(c, f)) != 0 {
		t.Errorf("greeting: %+v", f)
	}
	for _, s := range []string{"ok go for it", "@tyrell yes please, go ahead", "do what we said above"} {
		if !vague(s) {
			t.Errorf("%q should be vague", s)
		}
	}
	for _, s := range []string{"which database did we pick?", "chart q3-revenue.csv by month", "thanks!"} {
		if vague(s) {
			t.Errorf("%q should not be vague", s)
		}
	}
}

func TestLexical(t *testing.T) {
	c := ContextCase{Trigger: CtxMsg{Body: "@elliot what was the root cause of the iPad crash?"}, Before: msgs(
		"Mina: the iOS app crashes when you open Settings on an iPad",
		"Sam: tacos at noon?",
		"Elliot: The root cause is the size class flip on iPad.",
	)}
	lx := lexical(c)
	if !(lx[2] > lx[0] && lx[0] > lx[1] && lx[1] == 0) {
		t.Errorf("lexical %v", lx)
	}
	for in, want := range map[string]string{"crashes": "crash", "stories": "story", "files": "file", "access": "access", "status": "status", "bus": "bus"} {
		if got := stem(in); got != want {
			t.Errorf("stem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecideContext(t *testing.T) {
	before := msgs("A: alpha", "A: bravo", "A: charlie", "A: delta", "A: echo", "A: foxtrot", "A: golf")
	c := ContextCase{Trigger: CtxMsg{Author: "B", Body: "something about delta and echo"}, Before: before}
	set := ContextSettings{KeepLast: 1, Threshold: 0.5, LexWeight: 0.001, MaxKeep: 2}
	f := AnalyzeContext(c, set)
	ans := Answers{}
	for i, p := range []float64{0.9, 0.1, 0.6, 0.7, 0.49, 0.8} {
		ans[fmt.Sprintf("c%d.need", i)] = Answer{Type: "choice", Probabilities: map[string]float64{"yes": p, "no": 1 - p}}
	}
	d := DecideContext(c, f, ans, set)
	// The last is kept by code; of 0.9, 0.6, 0.7, 0.8 over the bar, the two
	// highest.
	want := []bool{true, false, false, false, false, true, true}
	for i := range want {
		if d.Keep[i] != want[i] {
			t.Errorf("keep %v, want %v (P %v)", d.Keep, want, d.P)
			break
		}
	}
	if d.Asked != 6 || d.KeptByModel != 2 || d.P[6] != -1 {
		t.Errorf("decision %+v", d)
	}
	// The trigger's words lift a message over the bar.
	set.LexWeight, set.MaxKeep = 2, 30
	d = DecideContext(c, f, ans, set)
	if !d.Keep[4] {
		t.Errorf("lexical match not kept: %+v", d)
	}
}

type askerFunc func(ctx context.Context, b map[string]Prompt) (Answers, error)

func (f askerFunc) Ask(ctx context.Context, b map[string]Prompt) (Answers, error) { return f(ctx, b) }

func TestContextSelector(t *testing.T) {
	var asked map[string]Prompt
	sel := &ContextSelector{Ask: askerFunc(func(_ context.Context, b map[string]Prompt) (Answers, error) {
		asked = b
		out := Answers{}
		for k, p := range b {
			y := 0.0
			if strings.Contains(p.State, "Postgres") {
				y = 0.9
			}
			out[k+".need"] = Answer{Type: "choice", Probabilities: map[string]float64{"yes": y, "no": 1 - y}}
		}
		return out, nil
	})}
	m := func(handle, kind, body string) store.Message {
		return store.Message{ID: body, Author: store.Author{Handle: handle, Name: strings.ToUpper(handle[:1]) + handle[1:], Kind: kind}, Body: body}
	}
	var before []store.Message
	before = append(before, m("brennan", "person", "Decision: billing uses Postgres"))
	task := m("sam", "person", "**Task:** migrate")
	task.Task = &store.Task{Status: "claimed"}
	before = append(before, task)
	for i := range 10 {
		before = append(before, m("mina", "person", fmt.Sprintf("chatter %d", i)))
	}
	keep, err := sel.Select(context.Background(), m("sam", "person", "@elliot which database for billing?"), before, false)
	if err != nil {
		t.Fatal(err)
	}
	if !keep[0] || keep[1] || keep[2] || !keep[11] || len(asked) != 7 || !strings.Contains(asked["c1"].State, "(task, claimed)") {
		t.Errorf("keep %v, asked %d", keep, len(asked))
	}
	// Laya failing is an error: the API falls back to the plain window.
	sel.Ask = askerFunc(func(context.Context, map[string]Prompt) (Answers, error) { return nil, ErrDown })
	if _, err := sel.Select(context.Background(), m("sam", "person", "which database for billing?"), before, false); !errors.Is(err, ErrDown) {
		t.Errorf("err %v", err)
	}
	var none *ContextSelector
	if _, err := none.Select(context.Background(), m("sam", "person", "x"), before, false); err == nil {
		t.Error("a nil selector selected")
	}
}
