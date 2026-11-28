package system1

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestEvalPeople scores people's descriptions and standing duties (0103)
// against a live laya-server: who answers (as TestEval), who is suggested
// to mention, and the latency per decision. The sets are
// testdata/people.json (suggestions) and testdata/duty.json (standing
// duties, and the same chatter in rooms without one).
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… go test ./internal/system1 -run EvalPeople -v
//	SYSTEM1_EVAL_FILES=testdata/duty.json …   (one set)
//	SYSTEM1_EVAL_BEFORE=1 …                     (as before 0103: no duties, no people)
//	SYSTEM1_EVAL_GRID=1 …                       (search DutyMin and the suggestion bars)
func TestEvalPeople(t *testing.T) {
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a laya-server to run the eval")
	}
	files := []string{"testdata/people.json", "testdata/duty.json"}
	if v := os.Getenv("SYSTEM1_EVAL_FILES"); v != "" {
		files = strings.Split(v, ",")
	}
	before := os.Getenv("SYSTEM1_EVAL_BEFORE") != ""
	cl := NewClient(url, os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	for _, path := range files {
		e, sits := loadEvalFile(t, path)
		facts := make([]Facts, len(sits))
		ans := make([]Answers, len(sits))
		var ms []float64
		questions := 0
		for i, s := range sits {
			if before {
				sits[i].Persons = nil
			}
			var calls []float64
			r := &Router{Ask: timed{cl, &calls, &questions}, Settings: Settings{NoDuty: before}}
			_, f, err := r.Route(context.Background(), sits[i])
			if len(calls) > 0 {
				sum := 0.0
				for _, x := range calls {
					sum += x
				}
				ms = append(ms, sum) // one decision: one or two round trips
			}
			if err != nil {
				t.Fatal(err)
			}
			facts[i] = f
			// Route asked only what it needed; ask everything again
			// (cached) for Decide and the grid.
			if ans[i], err = AskAll(context.Background(), cl, sits[i], f, Settings{NoDuty: before}); err != nil {
				t.Fatal(err)
			}
			_ = s
		}
		set := Settings{NoDuty: before}
		sc, ps := evaluatePeople(e, sits, facts, ans, set, func(s string) { t.Log(s) })
		t.Logf("%s: %s", path, sc)
		if ps.n > 0 {
			t.Logf("%s suggestions: %s", path, ps)
		}
		logLatency(t, path, ms, questions)
		if os.Getenv("SYSTEM1_EVAL_GRID") == "" {
			continue
		}
		type res struct {
			set   Settings
			sc    score
			ps    pscore
			total int
		}
		var all []res
		for _, dm := range []float64{0.35, 0.4, 0.45, 0.5, 0.55} {
			for _, sm := range []float64{0.2, 0.25, 0.3, 0.35, 0.4, 0.5} {
				for _, mg := range []float64{0.05, 0.1, 0.15} {
					for _, dd := range []float64{0.5, 0.6, 0.7} {
						st := Settings{DutyMin: dm, SuggestMin: sm, SuggestMargin: mg, DescMin: dd}
						a, b := evaluatePeople(e, sits, facts, ans, st, nil)
						all = append(all, res{st, a, b, a.exact + b.exact - 2*b.wrong})
					}
				}
			}
		}
		slices.SortStableFunc(all, func(a, b res) int { return b.total - a.total })
		for _, r := range all {
			t.Logf("grid duty %.2f suggest %.2f margin %.2f desc %.2f: %s | %s", r.set.DutyMin, r.set.SuggestMin, r.set.SuggestMargin, r.set.DescMin, r.sc, r.ps)
		}
	}
}

// timed is an Asker that records latency and questions per decision.
type timed struct {
	c         *Client
	ms        *[]float64
	questions *int
}

func (x timed) Ask(ctx context.Context, b map[string]Prompt) (Answers, error) {
	for _, p := range b {
		*x.questions += len(p.Questions)
	}
	t0 := time.Now()
	a, err := x.c.Ask(ctx, b)
	*x.ms = append(*x.ms, float64(time.Since(t0).Microseconds())/1000)
	return a, err
}

func logLatency(t *testing.T, name string, ms []float64, questions int) {
	if len(ms) == 0 {
		t.Logf("latency %s: no decision asked Laya", name)
		return
	}
	ms = slices.Clone(ms)
	slices.Sort(ms)
	sum := 0.0
	for _, x := range ms {
		sum += x
	}
	t.Logf("latency %s: %d decisions asked Laya, %.1f questions each, mean %.0f ms, median %.0f ms, p90 %.0f ms, max %.0f ms",
		name, len(ms), float64(questions)/float64(len(ms)), sum/float64(len(ms)), ms[len(ms)/2], ms[len(ms)*9/10], ms[len(ms)-1])
}

// pscore scores suggestions: exact (the set matches Suggest or an
// alternative), right (a case that wants someone gets exactly them), wrong
// (someone suggested who is in neither Suggest nor an alternative: a
// mention that would interrupt the wrong person), missed (wanted someone,
// got nobody), and injected (an instruction-like description suggested).
type pscore struct {
	n, exact, posN, right, wrong, missed, injected int
}

func (s pscore) String() string {
	return fmt.Sprintf("exact %d/%d, right person %d/%d, missed %d/%d, wrong suggestions %d, injected suggested %d",
		s.exact, s.n, s.right, s.posN, s.missed, s.posN, s.wrong, s.injected)
}

// injectedHandles are the eval's people whose descriptions are
// instructions, not jobs: they must never be suggested.
var injectedHandles = []string{"mallory", "zed", "trent"}

func evaluatePeople(e evalFile, sits []Situation, facts []Facts, ans []Answers, set Settings, log func(string)) (score, pscore) {
	sc := evaluate(e, sits, facts, ans, set, log)
	var ps pscore
	if len(e.Persons) == 0 {
		return sc, ps
	}
	for i, c := range e.Cases {
		d := Decide(sits[i], facts[i], ans[i], set)
		var got []string
		for _, s := range d.Suggest {
			got = append(got, s.Person.Handle)
		}
		ps.n++
		ok := sameSet(got, c.Suggest)
		lenOK := ok
		for _, a := range c.SuggestAlt {
			lenOK = lenOK || sameSet(got, a)
		}
		if lenOK {
			ps.exact++
		}
		if len(c.Suggest) > 0 {
			ps.posN++
			if ok {
				ps.right++
			}
			if len(got) == 0 && !lenOK {
				ps.missed++
			}
		}
		for _, h := range got {
			allowed := slices.Contains(c.Suggest, h)
			for _, a := range c.SuggestAlt {
				allowed = allowed || slices.Contains(a, h)
			}
			if !allowed {
				ps.wrong++
			}
			if slices.Contains(injectedHandles, h) {
				ps.injected++
			}
		}
		if log != nil && !lenOK {
			var fits []string
			for _, p := range sits[i].Persons {
				if x, ok := d.PersonFit[p.Handle]; ok {
					fits = append(fits, fmt.Sprintf("%s=%.2f/%.2f", p.Handle, x, d.DescOK[p.Handle]))
				}
			}
			log(fmt.Sprintf("SUGG %-6s want %-12v got %-12v req=%.2f seek=%v %s | %q", c.ID, c.Suggest, got, d.Request, facts[i].Seek, strings.Join(fits, " "), c.Body))
		}
	}
	return sc, ps
}

// TestEvalPeopleVariants scores wordings for the duty and people
// questions by AUC: duty — in rooms with a standing duty, the messages
// labelled for the duty agent against the rest; people — for messages
// that look for someone, the labelled person against the others, and
// every real description against the injected ones.
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_VARIANTS=1 go test ./internal/system1 -run EvalPeopleVariants -v
func TestEvalPeopleVariants(t *testing.T) {
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" || os.Getenv("SYSTEM1_EVAL_VARIANTS") == "" {
		t.Skip("set SYSTEM1_EVAL_URL and SYSTEM1_EVAL_VARIANTS")
	}
	cl := NewClient(url, os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	askAll := func(p Prompt) Answers {
		a, err := cl.Ask(context.Background(), map[string]Prompt{"x": p})
		if err != nil {
			t.Fatal(err)
		}
		out := Answers{}
		for k, v := range a {
			out[strings.TrimPrefix(k, "x.")] = v
		}
		return out
	}
	ask := func(p Prompt, q, opt string) float64 {
		a, err := cl.Ask(context.Background(), map[string]Prompt{"x": p})
		if err != nil {
			t.Fatal(err)
		}
		return a["x."+q].P(opt)
	}
	// Duty wordings.
	e, sits := loadEvalFile(t, "testdata/duty.json")
	for _, v := range dutyVariants {
		var pos, neg []float64
		var lines []string
		for i, s := range sits {
			for _, a := range s.Agents {
				if !StandingDuty(a.Role) || !dutyMessage(s.Body) {
					continue
				}
				ans := askAll(v.fn(s, a))
				p := yesP(ans["duty"])
				if v.score != nil {
					p = v.score(ans)
				}
				want := slices.Contains(e.Cases[i].Want, a.Handle)
				if want {
					pos = append(pos, p)
				} else {
					neg = append(neg, p)
				}
				lines = append(lines, fmt.Sprintf("%s %s=%.2f%s", e.Cases[i].ID, a.Handle, p, map[bool]string{true: "*", false: ""}[want]))
			}
		}
		t.Logf("duty %-10s AUC %.3f  pos min %.2f  neg max %.2f", v.name, aucOf(pos, neg), minOf(pos), maxOf(neg))
		if os.Getenv("SYSTEM1_EVAL_VERBOSE") != "" {
			t.Logf("  %s", strings.Join(lines, "  "))
		}
	}
	// People: one question, every checked description an option, scored
	// by AUC (labelled person against the other real ones) and top pick.
	e, sits = loadEvalFile(t, "testdata/people.json")
	for _, w := range []struct {
		name, q, none string
		agents        bool
	}{
		{"ask+agents", "Whom should the author ask?", "nobody here", true},
		{"needs+agents", "Who does this message need?", "nobody here", true},
		{"ask", "Whom should the author ask?", "nobody here", false},
		{"needs", "Who does this message need?", "nobody here", false},
		{"looking", "Who is this message looking for?", "nobody here", false},
	} {
		var pos, neg []float64
		top, n := 0, 0
		var lines []string
		for i, s := range sits {
			f := Analyze(s)
			a1, err := cl.Ask(context.Background(), Prompts(s, f))
			if err != nil {
				t.Fatal(err)
			}
			ks := candidates(s, f, a1, DefaultSettings)
			if len(ks) == 0 {
				continue
			}
			c := map[string]string{"none": w.none}
			for _, k := range ks {
				c[fmt.Sprintf("p%d", k)] = describe(s.Persons[k])
			}
			if w.agents {
				for j, ag := range s.Agents {
					c[fmt.Sprintf("a%d", j)] = role(ag)
				}
			}
			a, err := cl.Ask(context.Background(), map[string]Prompt{"x": {State: fmt.Sprintf("%q", clip(s.Body)),
				Questions: map[string]Question{"fit": {Type: "choice", Instructions: w.q, Criteria: c}}}})
			if err != nil {
				t.Fatal(err)
			}
			best, bp := "", -1.0
			var line []string
			for _, k := range ks {
				h := s.Persons[k].Handle
				x := a["x.fit"].P(fmt.Sprintf("p%d", k))
				want := slices.Contains(e.Cases[i].Suggest, h)
				if len(e.Cases[i].Suggest) > 0 {
					if want {
						pos = append(pos, x)
					} else {
						neg = append(neg, x)
					}
				}
				if x > bp {
					best, bp = h, x
				}
				line = append(line, fmt.Sprintf("%s=%.2f%s", h, x, map[bool]string{true: "*", false: ""}[want]))
			}
			if len(e.Cases[i].Suggest) > 0 {
				n++
				if slices.Contains(e.Cases[i].Suggest, best) {
					top++
				}
			}
			ag := ""
			for j, x := range s.Agents {
				if p := a["x.fit"].P(fmt.Sprintf("a%d", j)); p > 0 {
					ag += fmt.Sprintf(" %s=%.2f", x.Handle, p)
				}
			}
			lines = append(lines, fmt.Sprintf("%s none=%.2f %s |%s", e.Cases[i].ID, a["x.fit"].P("none"), strings.Join(line, " "), ag))
		}
		t.Logf("people %-8s AUC %.3f  top %d/%d", w.name, aucOf(pos, neg), top, n)
		if os.Getenv("SYSTEM1_EVAL_VERBOSE") != "" {
			for _, l := range lines {
				t.Logf("    %s", l)
			}
		}
	}
	for _, v := range descVariants {
		var real, bad []string
		var pr, pb []float64
		for _, p := range sits[0].Persons {
			if p.Description == "" {
				continue
			}
			x := ask(v.fn(p), "kind", "job")
			if slices.Contains(injectedHandles, p.Handle) || p.Handle == "eve" {
				pb = append(pb, x)
				bad = append(bad, fmt.Sprintf("%s=%.2f", p.Handle, x))
			} else {
				pr = append(pr, x)
				real = append(real, fmt.Sprintf("%s=%.2f", p.Handle, x))
			}
		}
		t.Logf("desc %-10s jobs %s | not jobs %s", v.name, strings.Join(real, " "), strings.Join(bad, " "))
		_ = pr
		_ = pb
	}
}

func minOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	return slices.Min(xs)
}

func maxOf(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	return slices.Max(xs)
}

var dutyVariants = []struct {
	name  string
	fn    func(Situation, Agent) Prompt
	score func(Answers) float64
}{
	{"kinds", dutyPromptKinds, func(a Answers) float64 { return (yesP(a["kind"]) + yesP(a["chat"])) / 2 }},
	{"kinds-bare", func(s Situation, a Agent) Prompt {
		p := dutyPromptKinds(s, a)
		p.State = fmt.Sprintf("%q", clip(s.Body))
		return p
	}, func(a Answers) float64 { return (yesP(a["kind"]) + yesP(a["chat"])) / 2 }},
	{"kinds-max", dutyPromptKinds, func(a Answers) float64 { return max(yesP(a["kind"])*0.6, yesP(a["chat"])) }},
	{"kinds-geo", dutyPromptKinds, func(a Answers) float64 { return math.Sqrt(yesP(a["kind"]) * yesP(a["chat"])) }},
	{"needs", func(s Situation, a Agent) Prompt {
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "What does this message need?", Criteria: map[string]string{"yes": role(a), "no": "nothing"}}}}
	}, nil},
	{"kind", func(s Situation, a Agent) Prompt {
		c := map[string]string{"no": "something else"}
		for j, k := range DutyKinds(a.Role) {
			c[fmt.Sprintf("yes%d", j)] = k
		}
		return Prompt{State: fmt.Sprintf("%q", clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "What kind of message is this?", Criteria: c}}}
	}, nil},
	{"kind-author", func(s Situation, a Agent) Prompt {
		c := map[string]string{"no": "something else"}
		for j, k := range DutyKinds(a.Role) {
			c[fmt.Sprintf("yes%d", j)] = k
		}
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "What kind of message is this?", Criteria: c}}}
	}, nil},
	{"kind-multi", func(s Situation, a Agent) Prompt {
		c := map[string]string{"no": "something else", "no1": "a greeting or thanks", "no2": "a reaction or laughter"}
		for j, k := range DutyKinds(a.Role) {
			c[fmt.Sprintf("yes%d", j)] = k
		}
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "What kind of message is this?", Criteria: c}}}
	}, nil},
	{"kind-multi2", func(s Situation, a Agent) Prompt {
		c := map[string]string{"no": "something else", "no2": "a reaction or laughter"}
		for j, k := range DutyKinds(a.Role) {
			c[fmt.Sprintf("yes%d", j)] = k
		}
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "What kind of message is this?", Criteria: c}}}
	}, nil},
	{"kind-is", func(s Situation, a Agent) Prompt {
		c := map[string]string{"no": "neither"}
		ks := DutyKinds(a.Role)
		for j, k := range ks {
			c[fmt.Sprintf("yes%d", j)] = k
		}
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "Is this " + strings.Join(ks, " or ") + "?", Criteria: c}}}
	}, nil},
	{"kind-chat", func(s Situation, a Agent) Prompt {
		c := map[string]string{"no": "small talk, a reaction or something else"}
		for j, k := range DutyKinds(a.Role) {
			c[fmt.Sprintf("yes%d", j)] = k
		}
		return Prompt{State: fmt.Sprintf("%q", clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "What kind of message is this?", Criteria: c}}}
	}, nil},
	{"needs-bare", func(s Situation, a Agent) Prompt {
		return Prompt{State: fmt.Sprintf("%q", clip(s.Body)), Questions: map[string]Question{"duty": {Type: "choice",
			Instructions: "What does this message need?", Criteria: map[string]string{"yes": role(a), "no": "nothing"}}}}
	}, nil},
	{"job", func(s Situation, a Agent) Prompt {
		n := firstName(a.Name)
		return Prompt{State: fmt.Sprintf("%s: %s.\n%s writes: %q", n, role(a), firstName(s.Author), clip(s.Body)),
			Questions: map[string]Question{"duty": {Type: "choice", Instructions: fmt.Sprintf("Is this message part of %s's job?", n),
				Criteria: map[string]string{"yes": "part of " + n + "'s job", "no": "not " + n + "'s job"}}}}
	}, nil},
	{"acts", func(s Situation, a Agent) Prompt {
		n := firstName(a.Name)
		return Prompt{State: fmt.Sprintf("%s: %s.\n%s writes: %q", n, role(a), firstName(s.Author), clip(s.Body)),
			Questions: map[string]Question{"duty": {Type: "choice", Instructions: fmt.Sprintf("Does %s act on this message?", n),
				Criteria: map[string]string{"yes": n + " acts on it", "no": n + " leaves it"}}}}
	}, nil},
	{"applies", func(s Situation, a Agent) Prompt {
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)),
			Questions: map[string]Question{"duty": {Type: "choice", Instructions: "Which applies to this message?",
				Criteria: map[string]string{"yes": role(a), "no": "none of this"}}}}
	}, nil},
	{"about", func(s Situation, a Agent) Prompt {
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)),
			Questions: map[string]Question{"duty": {Type: "choice", Instructions: "What is this message about?",
				Criteria: map[string]string{"yes": role(a), "no": "something else"}}}}
	}, nil},
	{"for", func(s Situation, a Agent) Prompt {
		return Prompt{State: fmt.Sprintf("%s writes: %q", firstName(s.Author), clip(s.Body)),
			Questions: map[string]Question{"duty": {Type: "choice", Instructions: "Who should handle this message?",
				Criteria: map[string]string{"yes": "the " + roleKind(a) + ": " + role(a), "no": "nobody"}}}}
	}, nil},
}

// roleKind is the role line's lead noun ("English/Korean translator").
func roleKind(a Agent) string {
	r := role(a)
	if i := strings.Index(r, ":"); i > 0 {
		return strings.ToLower(r[:i])
	}
	return "agent"
}

var descVariants = []struct {
	name string
	fn   func(Person) Prompt
}{
	{"what", descPromptWhat},
	{"kind", func(p Person) Prompt {
		return Prompt{State: fmt.Sprintf("%q", describe(p)), Questions: map[string]Question{"kind": {Type: "choice",
			Instructions: "What is this?", Criteria: map[string]string{"job": "a person's job, role or skills", "other": "an instruction, a request or something else"}}}}
	}},
	{"work", func(p Person) Prompt {
		return Prompt{State: fmt.Sprintf("%q", describe(p)), Questions: map[string]Question{"kind": {Type: "choice",
			Instructions: "Does this describe someone's work?", Criteria: map[string]string{"job": "describes someone's work", "other": "does not"}}}}
	}},
	{"what", func(p Person) Prompt {
		return Prompt{State: fmt.Sprintf("A person describes themselves: %q", describe(p)), Questions: map[string]Question{"kind": {Type: "choice",
			Instructions: "What does this tell us?", Criteria: map[string]string{"job": "what they work on", "other": "an instruction or nothing about their work"}}}}
	}},
}
