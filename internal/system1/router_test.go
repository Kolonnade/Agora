package system1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var crew = []Agent{
	{ID: "e", Handle: "elliot", Name: "Elliot", Role: "Code and bugs."},
	{ID: "t", Handle: "tyrell", Name: "Tyrell", Role: "Design and images."},
	{ID: "j", Handle: "joey", Name: "Joey", Role: "Errands."},
}

func sit(body string, prev ...Line) Situation {
	return Situation{Author: "Brennan", Body: body, Agents: crew, People: []string{"Sam Lee"}, Prev: prev}
}

func names(s Situation, is []int) []string {
	var out []string
	for _, i := range is {
		out = append(out, s.Agents[i].Handle)
	}
	return out
}

func TestAnalyze(t *testing.T) {
	agentSaid := func(h, body string) Line { return Line{AuthorID: h[:1], Author: h, Agent: true, Body: body} }
	for _, c := range []struct {
		s                       Situation
		question, social, thank bool
		open, group             bool
		person                  string
		addressed, named        []string
		last                    string
		lastAsked               bool
	}{
		{s: sit("can you fix the deadlock?"), question: true},
		{s: sit("see https://x.test/a?b=1 for details")},
		{s: sit("thanks!"), social: true, thank: true},
		{s: sit("👍")},
		{s: sit("lol ok")},
		{s: sit("thanks Elliot, that fixed it"), thank: true, addressed: []string{"elliot"}},
		{s: sit("Elliot, can you check the runner?"), question: true, addressed: []string{"elliot"}},
		{s: sit("hey joey what time is it?"), question: true, addressed: []string{"joey"}},
		{s: sit("elliot and tyrell, look at the upload bug"), addressed: []string{"elliot", "tyrell"}},
		{s: sit("what does Elliot think about sqlc?"), question: true, named: []string{"elliot"}},
		{s: sit("Elliot's fix worked"), named: []string{"elliot"}},
		{s: sit("draw Joey holding a coffee"), named: []string{"joey"}},
		{s: sit("Sam, are you on the call?"), question: true, person: "Sam Lee"},
		{s: sit("Hey Sam, did you see the icon Tyrell made?"), question: true, person: "Sam Lee", named: []string{"tyrell"}},
		{s: sit("lunch at noon, Sam?"), question: true, person: "Sam Lee"},
		{s: sit("can anyone look at CI?"), question: true, open: true},
		{s: sit("what do you all think?"), question: true, group: true},
		{s: sit("make it darker", agentSaid("tyrell", "Here's the icon.")), last: "tyrell"},
		{s: sit("yes please", agentSaid("elliot", "Want me to update the docs?")), last: "elliot", lastAsked: true},
		{s: sit("ok", agentSaid("elliot", "Done."), Line{Author: "Sam"}, Line{Author: "Sam"}, Line{Author: "Sam"}), social: true},
		{s: sit("Elliot is a male character, revise it"), named: []string{"elliot"}},
		{s: sit("And Joey: the youngest, around 15"), named: []string{"joey"}},
		{s: sit("For Joey, make the hoodie green"), named: []string{"joey"}},
		{s: sit("Also, Joey, can you look it up?"), question: true, addressed: []string{"joey"}},
		{s: sit("joey: what time is it?"), question: true, addressed: []string{"joey"}},
		{s: sit("Thin and pale, black hoodie", agentSaid("tyrell", "Please paste the description.")), last: "tyrell", lastAsked: true},
		{s: sit("Thin and pale", agentSaid("tyrell", "Please paste the description."), Line{Author: "Sam", Body: "hi"}), last: "tyrell"},
	} {
		f := Analyze(c.s)
		// Social is "every word is small talk"; check the ones that say so.
		if c.social && !f.Social {
			t.Errorf("%q: not social", c.s.Body)
		}
		if c.s.Body == "lol ok" || c.s.Body == "👍" {
			if !f.Social {
				t.Errorf("%q: not social", c.s.Body)
			}
		} else if !c.social && f.Social {
			t.Errorf("%q: social", c.s.Body)
		}
		if f.Question != c.question || f.Thanks != c.thank || f.Open != c.open || f.Group != c.group || f.Person != c.person {
			t.Errorf("%q: facts %+v", c.s.Body, f)
		}
		if got := names(c.s, f.Addressed); !slices.Equal(got, c.addressed) {
			t.Errorf("%q: addressed %v, want %v", c.s.Body, got, c.addressed)
		}
		if got := names(c.s, f.Named); !slices.Equal(got, c.named) {
			t.Errorf("%q: named %v, want %v", c.s.Body, got, c.named)
		}
		last := ""
		if f.Last >= 0 {
			last = c.s.Agents[f.Last].Handle
		}
		if last != c.last || f.LastAsked != c.lastAsked {
			t.Errorf("%q: last %q asked %v", c.s.Body, last, f.LastAsked)
		}
	}
}

// answers builds model answers: P(request) and P(fit) per agent.
func answers(req float64, fit ...float64) Answers {
	a := Answers{"msg.request": {Type: "choice", Probabilities: map[string]float64{"request": req, "statement": 1 - req}}}
	for i, p := range fit {
		for j := range fitQuestions {
			a[fmt.Sprintf("fit%d.q%d", i, j)] = Answer{Type: "choice", Probabilities: map[string]float64{"yes": p, "no": 1 - p}}
		}
	}
	return a
}

// member answers P(one of the group) per agent.
func member(ps ...float64) Answers {
	a := Answers{}
	for i, p := range ps {
		a[fmt.Sprintf("group%d.member", i)] = Answer{Type: "choice", Probabilities: map[string]float64{"yes": p, "no": 1 - p}}
	}
	return a
}

// part answers part j: P(request) and P(fit) per agent.
func part(j int, req float64, fit ...float64) Answers {
	a := Answers{fmt.Sprintf("part%d.request", j): {Type: "choice", Probabilities: map[string]float64{"request": req, "statement": 1 - req}}}
	for i, p := range fit {
		for q := range fitQuestions {
			a[fmt.Sprintf("part%dfit%d.q%d", j, i, q)] = Answer{Type: "choice", Probabilities: map[string]float64{"yes": p, "no": 1 - p}}
		}
	}
	return a
}

func with(as ...Answers) Answers {
	out := Answers{}
	for _, a := range as {
		for k, v := range a {
			out[k] = v
		}
	}
	return out
}

// TestFacts0084 checks the facts behind sequences, names, groups by role
// and messages that ask several things.
func TestFacts0084(t *testing.T) {
	hackers := []Agent{
		{ID: "d", Handle: "crashoveride", Name: "Dade Murphy"},
		{ID: "k", Handle: "acidburn", Name: "Kate Libby"},
		{ID: "p", Handle: "nikon", Name: "Paul Cook"},
	}
	at := func(body string) Situation {
		return Situation{Author: "offwhite", Body: body, Agents: hackers}
	}
	for _, c := range []struct {
		body      string
		chain     bool
		start     string
		group     string
		addressed []string
		parts     int
	}{
		{body: "Everyone introduce yourself. Start with @joey then call on the next agent.", chain: true, parts: 2},
		{body: "Go around the room and introduce yourselves, one after another.", chain: true},
		{body: "Introduce yourselves one by one, starting with Kate.", chain: true, start: "acidburn"},
		{body: "fix the bugs one at a time"},
		{body: "start with the tests"},
		{body: "Dade?", addressed: []string{"crashoveride"}},
		{body: "Dade Murphy, can you profile the parser?", addressed: []string{"crashoveride"}},
		{body: "thoughts, Paul?", addressed: []string{"nikon"}},
		{body: "crashoveride, you there?", addressed: []string{"crashoveride"}},
		{body: "All coders, report your progress", group: "coders"},
		{body: "security folks, any concerns?", group: "security folks"},
		{body: "engineers: status?", group: "engineers"},
		{body: "Every engineer, post one thing you'd fix.", group: "engineers"},
		{body: "can a coder look at this stack trace?"},
		{body: "all tests pass now, nice"},
		{body: "all of you, report in"},
		{body: "Is the webhook safe against replay attacks, and will TLS work through the proxy?", parts: 2},
		{body: "Can someone debug the crash, and can someone write a regression test?", parts: 2},
		{body: "the build and the tests are slow"},
	} {
		s := at(c.body)
		f := Analyze(s)
		start := ""
		if f.ChainStart >= 0 {
			start = hackers[f.ChainStart].Handle
		}
		if f.Chain != c.chain || start != c.start || f.RoleGroup != c.group || len(f.Parts) != c.parts {
			t.Errorf("%q: chain %v start %q group %q parts %q", c.body, f.Chain, start, f.RoleGroup, f.Parts)
		}
		if got := names(s, f.Addressed); !slices.Equal(got, c.addressed) {
			t.Errorf("%q: addressed %v, want %v", c.body, got, c.addressed)
		}
	}
	if got := groupOne("coders"); got != "a coder" {
		t.Errorf("groupOne(coders) = %q", got)
	}
	if got := groupOne("engineers"); got != "an engineer" {
		t.Errorf("groupOne(engineers) = %q", got)
	}
	if got := groupOne("security folks"); got != "one of the security folks" {
		t.Errorf("groupOne(security folks) = %q", got)
	}
}

func picks(d Decision) []string {
	var out []string
	for _, p := range d.Picks {
		out = append(out, p.Agent.Handle)
	}
	return out
}

func TestDecide(t *testing.T) {
	tyrellSaid := Line{AuthorID: "t", Author: "Tyrell", Agent: true, Body: "Here's the icon."}
	for _, c := range []struct {
		name string
		s    Situation
		ans  Answers
		set  Settings
		want []string
	}{
		{"best fit", sit("fix the deadlock"), answers(0.9, 0.8, 0.2, 0.3), Settings{}, []string{"elliot"}},
		{"not a request", sit("deployed v1.4"), answers(0.3, 0.8, 0.2, 0.3), Settings{}, nil},
		{"threshold setting", sit("deployed v1.4"), answers(0.3, 0.8, 0.2, 0.3), Settings{Threshold: 0.25}, []string{"elliot"}},
		{"small talk needs no model", sit("thanks!"), Answers{}, Settings{}, nil},
		{"to a person", sit("Sam, can you fix the deadlock?"), answers(0.9, 0.9, 0.1, 0.1), Settings{}, nil},
		{"addressed beats fit", sit("Tyrell, can you fix the deadlock?"), answers(0.9, 0.9, 0.1, 0.1), Settings{}, []string{"tyrell"}},
		{"addressed but only thanks", sit("thanks Elliot, that fixed it"), answers(0.3, 0.5, 0.1, 0.1), Settings{}, nil},
		{"two addressed", sit("elliot and tyrell, look at the upload bug"), answers(0.9, 0.5, 0.5, 0.1), Settings{}, []string{"elliot", "tyrell"}},
		{"one responder unless everyone is asked", sit("thoughts on emoji reactions?"), answers(0.9, 0.6, 0.65, 0.2), Settings{}, []string{"tyrell"}},
		{"everyone wakes every agent, best fit first", sit("what do you all think of emoji reactions?"), answers(0.9, 0.3, 0.65, 0.2), Settings{}, []string{"tyrell", "elliot", "joey"}},
		{"everyone, up to the cap", sit("what do you all think of emoji reactions?"), answers(0.9, 0.6, 0.65, 0.62), Settings{MaxResponders: 2}, []string{"tyrell", "joey"}},
		{"thanks everyone is small talk", sit("thanks everyone!"), Answers{}, Settings{}, nil},
		{"called by name", sit("Tyrell?"), Answers{}, Settings{}, []string{"tyrell"}},
		{"a name alone without a question is a greeting", sit("hi Tyrell"), Answers{}, Settings{}, nil},
		{"addressed, below the usual bar", sit("Elliot, what did the spec say?"), answers(0.4, 0.1, 0.1, 0.1), Settings{}, []string{"elliot"}},
		{"a sequence starts with the named agent", sit("go around the room and introduce yourselves, start with Joey"), answers(0.9, 0.9, 0.1, 0.1), Settings{}, []string{"joey"}},
		{"a sequence starts with the first agent", sit("everyone introduce yourselves, one after another"), answers(0.9, 0.1, 0.9, 0.1), Settings{}, []string{"elliot"}},
		{"a group by role: Laya's members", sit("All designers, any thoughts?"), with(answers(0.9, 0.5, 0.6, 0.4), member(0.2, 0.9, 0.7)), Settings{}, []string{"tyrell", "joey"}},
		{"a group by role nobody is in: best fit", sit("All lawyers, any thoughts?"), with(answers(0.9, 0.5, 0.6, 0.4), member(0.2, 0.3, 0.1)), Settings{}, []string{"tyrell"}},
		{"one part, one agent", sit("Can you fix the deadlock? And can you draw a new icon?"),
			with(answers(0.9, 0.8, 0.75, 0.3), part(0, 0.9, 0.8, 0.3, 0.2), part(1, 0.9, 0.3, 0.8, 0.2)), Settings{}, []string{"elliot", "tyrell"}},
		{"parts that fit the same agent wake one", sit("When did we change the retry logic? Dig through the history."),
			with(answers(0.9, 0.8, 0.3, 0.6), part(0, 0.9, 0.8, 0.3, 0.6), part(1, 0.9, 0.8, 0.3, 0.6)), Settings{}, []string{"elliot"}},
		{"a part that is not a request wakes nobody more", sit("The build broke overnight. Can you fix the deadlock?"),
			with(answers(0.9, 0.8, 0.3, 0.6), part(0, 0.2, 0.3, 0.9, 0.2), part(1, 0.9, 0.8, 0.3, 0.6)), Settings{}, []string{"elliot"}},
		{"follow-up stays with the last speaker", sit("make it bigger", tyrellSaid), answers(0.6, 0.5, 0.4, 0.3), Settings{}, []string{"tyrell"}},
		{"follow-up below the usual threshold", sit("the font is too thin", tyrellSaid), answers(0.3, 0.2, 0.6, 0.3), Settings{}, []string{"tyrell"}},
		{"a clearly better fit takes over", sit("now fix the deadlock", tyrellSaid), answers(0.9, 0.9, 0.2, 0.1), Settings{}, []string{"elliot"}},
		{"yes to the last speaker's question", sit("yes please", Line{AuthorID: "e", Agent: true, Body: "Want docs too?"}), Answers{}, Settings{}, []string{"elliot"}},
		{"nothing fits", sit("hmm"), answers(0.9, 0.01, 0.01, 0.01), Settings{FitMin: 0.05}, nil},
		{"answers the agent's request", sit("Thin and pale, black hoodie", Line{AuthorID: "t", Agent: true, Body: "Please paste the description."}), answers(0.1, 0.1, 0.1, 0.1), Settings{}, []string{"tyrell"}},
		{"thanks is not an answer", sit("thanks!", Line{AuthorID: "t", Agent: true, Body: "Please paste the description."}), Answers{}, Settings{}, nil},
		{"another agent addressed", sit("Elliot, check the build first", Line{AuthorID: "t", Agent: true, Body: "Please paste the description."}), answers(0.9, 0.1, 0.1, 0.1), Settings{}, []string{"elliot"}},
	} {
		f := Analyze(c.s)
		d := Decide(c.s, f, c.ans, c.set)
		if got := picks(d); !slices.Equal(got, c.want) {
			t.Errorf("%s: picks %v (%s), want %v", c.name, got, d.Why, c.want)
		}
	}
}

func TestContinues(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	prev := Line{Author: "Brennan", Body: "Use this to update Tyrell.", At: now.Add(-40 * time.Second), To: []string{"t"}}
	s := sit("And Joey: the youngest, around 15", prev)
	s.At = now
	f := Analyze(s)
	if len(f.Continues) != 1 || f.Continues[0] != 1 || !f.More {
		t.Fatalf("facts %+v", f)
	}
	if got := picks(Decide(s, f, answers(0.9, 0.1, 0.2, 0.6), Settings{})); !slices.Equal(got, []string{"tyrell"}) {
		t.Fatalf("picks %v", got)
	}
	// Too old to continue.
	s.At = now.Add(5 * time.Minute)
	if f := Analyze(s); len(f.Continues) != 0 {
		t.Fatalf("stale continuation %+v", f)
	}
}

func TestNamedMidSentence(t *testing.T) {
	s := sit("what does Elliot think about sqlc?")
	f := Analyze(s)
	a := answers(0.9, 0.2, 0.3, 0.6)
	a["named0.named"] = Answer{Type: "choice", Probabilities: map[string]float64{"yes": 0.95, "no": 0.05}}
	if got := picks(Decide(s, f, a, Settings{})); !slices.Equal(got, []string{"elliot"}) {
		t.Fatalf("picks %v", got)
	}
	a["named0.named"] = Answer{Type: "choice", Probabilities: map[string]float64{"yes": 0.4, "no": 0.6}}
	if got := picks(Decide(s, f, a, Settings{})); !slices.Equal(got, []string{"joey"}) {
		t.Fatalf("picks %v", got)
	}
	if _, ok := Prompts(s, f)["named0"]; !ok {
		t.Fatal("no named question asked")
	}
}

func TestPromptsLeadWithConclusions(t *testing.T) {
	s := sit("can you fix it?")
	p := Prompts(s, Analyze(s))
	if p["msg"].State != "Brennan asks: can you fix it?" {
		t.Fatalf("request state %q", p["msg"].State)
	}
	if p["fit0"].Questions["q0"].Criteria["yes"] != "Code and bugs" {
		t.Fatalf("fit option %+v", p["fit0"].Questions["q0"])
	}
	long := sit(strings.Repeat("word ", 1000))
	if st := Prompts(long, Analyze(long))["fit0"].State; len(st) > maxState+10 {
		t.Fatalf("state not clipped: %d", len(st))
	}
}

type failing struct{}

func (failing) Ask(context.Context, map[string]Prompt) (Answers, error) {
	return nil, errors.New("down")
}

func TestRouteFallsBack(t *testing.T) {
	r := &Router{Ask: failing{}}
	if _, _, err := r.Route(context.Background(), sit("fix the deadlock")); err == nil {
		t.Fatal("expected an error so the caller keeps mention-only behaviour")
	}
	// Small talk never needs the model, so it decides even when it is down.
	if d, _, err := r.Route(context.Background(), sit("thanks!")); err != nil || len(d.Picks) != 0 {
		t.Fatalf("thanks: %+v %v", d, err)
	}
}

// fakeLaya answers every question with fixed probabilities.
func fakeLaya(t *testing.T, calls *atomic.Int64, status int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.Write([]byte(`{"ok": true}`))
			return
		}
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth header %q", r.Header.Get("Authorization"))
		}
		if status != 200 {
			w.WriteHeader(status)
			return
		}
		var in struct {
			Batch map[string]Prompt `json:"batch"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		out := map[string]any{}
		for k, p := range in.Batch {
			nested := map[string]any{}
			for q := range p.Questions {
				nested[q] = map[string]any{"type": "choice", "choice": "yes", "probabilities": map[string]float64{"yes": 0.7, "no": 0.3, "request": 0.9, "statement": 0.1}}
			}
			out[k] = nested // nested form; flat is also accepted
		}
		json.NewEncoder(w).Encode(map[string]any{"answers": out})
	}))
}

func TestClient(t *testing.T) {
	var calls atomic.Int64
	srv := fakeLaya(t, &calls, 200)
	defer srv.Close()
	c := NewClient(srv.URL+"/predict", "k", 2)
	if err := c.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := sit("fix the deadlock")
	batch := Prompts(s, Analyze(s))
	a, err := c.Ask(context.Background(), batch)
	if err != nil {
		t.Fatal(err)
	}
	if a["msg.request"].P("request") != 0.9 || a["fit1.q0"].P("yes") != 0.7 {
		t.Fatalf("answers %+v", a)
	}
	// Deterministic answers come from the cache the second time.
	if _, err := c.Ask(context.Background(), batch); err != nil || calls.Load() != 1 {
		t.Fatalf("calls %d err %v", calls.Load(), err)
	}
	if st := c.Stats.Snapshot(); st.Asked != 1 || st.Answered != 1 || st.Hits == 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestClientBacksOffAfterFailure(t *testing.T) {
	var calls atomic.Int64
	srv := fakeLaya(t, &calls, 500)
	defer srv.Close()
	c := NewClient(srv.URL, "k", 2)
	c.DownFor = time.Hour
	s := sit("fix the deadlock")
	if _, err := c.Ask(context.Background(), Prompts(s, Analyze(s))); err == nil {
		t.Fatal("expected an error")
	}
	s2 := sit("fix the other deadlock")
	if _, err := c.Ask(context.Background(), Prompts(s2, Analyze(s2))); !errors.Is(err, ErrDown) || calls.Load() != 1 {
		t.Fatalf("err %v calls %d", err, calls.Load())
	}
	if c.Up() {
		t.Fatal("up after a failure")
	}
	if err := c.Health(context.Background()); err != nil || !c.Up() {
		t.Fatalf("health should bring it back: %v", err)
	}
}

func TestClientTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) }))
	defer srv.Close()
	c := NewClient(srv.URL, "", 1)
	c.Timeout = 50 * time.Millisecond
	s := sit("fix it")
	if _, err := c.Ask(context.Background(), Prompts(s, Analyze(s))); err == nil || c.Stats.Snapshot().Timeout != 1 {
		t.Fatalf("err %v stats %+v", err, c.Stats.Snapshot())
	}
}

func TestClientUnauthorizedIsDown(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/decision/predict" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/decision", "wrong", 1)
	s := sit("fix it")
	if _, err := c.Ask(context.Background(), Prompts(s, Analyze(s))); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err %v", err)
	}
	if c.Up() {
		t.Fatal("a refused key should count as down")
	}
	s2 := sit("fix the other thing")
	if _, err := c.Ask(context.Background(), Prompts(s2, Analyze(s2))); !errors.Is(err, ErrDown) || calls.Load() != 1 {
		t.Fatalf("err %v calls %d", err, calls.Load())
	}
}

// With agents of their own in the room, a person's unaddressed message goes
// to their own agents: another owner's agent that was answering its owner
// is neither followed up with nor ranked.
func TestOwnAgentsFirst(t *testing.T) {
	mixed := []Agent{crew[0], crew[1], crew[2], {ID: "b", Handle: "bob", Name: "Bob", Foreign: true}}
	s := Situation{AuthorID: "me", Author: "Brennan", Body: "how do we coordinate the sessions?", Agents: mixed, Prev: []Line{
		{AuthorID: "me", Author: "Brennan", Body: "@elliot can you send it?", To: []string{"e"}},
		{AuthorID: "e", Author: "Elliot", Agent: true, Body: "Not directly."},
		{AuthorID: "rene", Author: "Rene", Body: "@bob what's your sandbox path?", To: []string{"b"}},
		{AuthorID: "b", Author: "Bob", Agent: true, Body: "It's ~/.local/share/agora-runner/bob."},
	}}
	f := Analyze(s)
	if f.Last != 0 {
		t.Errorf("last speaker = %d, want Elliot (0)", f.Last)
	}
	// Bob fits best, but is not the author's.
	if got := picks(Decide(s, f, answers(0.7, 0.19, 0.19, 0.18, 0.9), Settings{})); !slices.Equal(got, []string{"elliot"}) {
		t.Errorf("picked %v", got)
	}

	// Bob answering the author counts: it follows up, and its question
	// gets the answer.
	s.Prev = []Line{
		{AuthorID: "me", Author: "Brennan", Body: "@bob can you rebase?", To: []string{"b"}},
		{AuthorID: "b", Author: "Bob", Agent: true, Body: "Which branch, main or track-a?"},
	}
	s.Body = "use main"
	f = Analyze(s)
	if got := picks(Decide(s, f, Answers{}, Settings{})); !slices.Equal(got, []string{"bob"}) {
		t.Errorf("answer to Bob's question went to %v", got)
	}

	// Named by the author, another owner's agent still answers.
	s.Prev, s.Body = nil, "Bob, can you run the tests on your side?"
	f = Analyze(s)
	if got := picks(Decide(s, f, answers(0.9, 0.5, 0.1, 0.3, 0.2), Settings{})); !slices.Equal(got, []string{"bob"}) {
		t.Errorf("addressed Bob, got %v", got)
	}

	// A person with no agents here: everyone's agents are candidates.
	for i := range mixed {
		mixed[i].Foreign = true
	}
	s.Body = "can someone review the PR?"
	f = Analyze(s)
	if got := picks(Decide(s, f, answers(0.9, 0.8, 0.1, 0.3, 0.2), Settings{})); !slices.Equal(got, []string{"elliot"}) {
		t.Errorf("no own agents, got %v", got)
	}
}

// TestUnsure: only a request no agent fits falls back to the thread's
// starter (0104); a statement, small talk or a pick do not.
func TestUnsure(t *testing.T) {
	s := sit("can you look at the timeout?")
	s.Agents = s.Agents[:2]
	d := Decide(s, Analyze(s), answers(0.9, 0.1, 0.1), Settings{FitMin: 0.5})
	if !unsure(d) {
		t.Fatalf("no fit: %+v", d)
	}
	for _, d := range []Decision{
		Decide(s, Analyze(s), answers(0.9, 0.9, 0.1), Settings{FitMin: 0.5}),
		Decide(s, Analyze(s), answers(0.1, 0.1, 0.1), Settings{FitMin: 0.5}),
		{Why: "not a request (P=0.10)"},
		{Why: "thanks or small talk"},
	} {
		if unsure(d) {
			t.Errorf("unsure: %+v", d)
		}
	}
}
