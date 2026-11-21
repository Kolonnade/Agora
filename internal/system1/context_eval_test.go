package system1

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The context eval: rooms with a trigger, up to 100 messages before it, and
// labels for the messages the agent needs. It measures the selection against
// the plain last-40 window. testdata/context.json tuned the selection;
// testdata/context_holdout.json (SYSTEM1_CONTEXT_FILE) checks it on cases it
// was not tuned on. Run against a live Laya server:
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… go test ./internal/system1 -run ContextEval -v
//
// SYSTEM1_CONTEXT_RESULTS=testdata/context_results.jsonl appends the run's
// numbers, so they can be compared from one run to the next.
// SYSTEM1_CONTEXT_VARIANTS=1 compares prompt wordings (TestContextVariants).
type ctxFile struct {
	Agents  []string            `json:"agents"`
	Fillers map[string][]string `json:"fillers"`
	Cases   []struct {
		ID       string            `json:"id"`
		Scenario int               `json:"scenario"`
		Thread   bool              `json:"thread"`
		Pins     []string          `json:"pins"`
		Messages []json.RawMessage `json:"messages"`
		Trigger  string            `json:"trigger"`
	} `json:"cases"`
}

type ctxEvalCase struct {
	ID       string
	Scenario int
	Case     ContextCase
	Rel      []bool
}

func loadContextEval(t *testing.T) []ctxEvalCase {
	t.Helper()
	path := "testdata/context.json"
	if p := os.Getenv("SYSTEM1_CONTEXT_FILE"); p != "" {
		path = p
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f ctxFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	agents := map[string]bool{}
	for _, a := range f.Agents {
		agents[a] = true
	}
	parse := func(s string) CtxMsg {
		who, body, ok := strings.Cut(s, ": ")
		if !ok {
			t.Fatalf("message %q is not 'who: body'", s)
		}
		return CtxMsg{Author: strings.ToUpper(who[:1]) + who[1:], Handle: who, Agent: agents[who], Body: body}
	}
	var out []ctxEvalCase
	for _, c := range f.Cases {
		ec := ctxEvalCase{ID: c.ID, Scenario: c.Scenario}
		ec.Case.Thread = c.Thread
		ec.Case.Trigger = parse(c.Trigger)
		ec.Case.Trigger.ID = "trigger"
		cursor := map[string]int{}
		next := func(name string) string {
			lines := f.Fillers[name]
			if len(lines) == 0 {
				t.Fatalf("%s: no filler %q", c.ID, name)
			}
			i := cursor[name] % len(lines)
			cursor[name]++
			return lines[i]
		}
		add := func(m CtxMsg, rel bool) {
			m.ID = fmt.Sprintf("%s-%d", c.ID, len(ec.Case.Before))
			ec.Case.Before = append(ec.Case.Before, m)
			ec.Rel = append(ec.Rel, rel)
		}
		for _, raw := range c.Messages {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				add(parse(s), false)
				continue
			}
			var o struct {
				M     string   `json:"m"`
				Rel   any      `json:"rel"`
				Files []string `json:"files"`
				Task  string   `json:"task"`
				Fill  string   `json:"fill"`
				Mix   []string `json:"mix"`
				Need  []int    `json:"need"`
				N     int      `json:"n"`
			}
			if err := json.Unmarshal(raw, &o); err != nil {
				t.Fatalf("%s: %v", c.ID, err)
			}
			switch {
			case o.Fill != "":
				for range o.N {
					add(parse(next(o.Fill)), false)
				}
			case len(o.Mix) > 0:
				relName, _ := o.Rel.(string)
				for i := range o.N {
					name := o.Mix[i%len(o.Mix)]
					at := cursor[name]
					add(parse(next(name)), name == relName && slices.Contains(o.Need, at))
				}
			default:
				m := parse(o.M)
				m.Files, m.Task = o.Files, o.Task
				rel, _ := o.Rel.(bool)
				add(m, rel)
			}
		}
		// A thread's root is part of every question asked in it.
		if c.Thread && len(ec.Rel) > 0 {
			ec.Rel[0] = true
		}
		if len(ec.Case.Before) > 100 {
			t.Fatalf("%s: %d messages before the trigger (at most 100)", c.ID, len(ec.Case.Before))
		}
		out = append(out, ec)
	}
	return out
}

// baselineKeep is today's plain window: the last 40 messages (a thread's
// root and its last 39 replies), counting the trigger.
func baselineKeep(c ContextCase) []bool {
	keep := make([]bool, len(c.Before))
	n := len(c.Before)
	for i := range keep {
		keep[i] = i >= n-39 || (c.Thread && i == 0)
	}
	return keep
}

type ctxScore struct {
	cases, fullRecall                int
	rel, relKept, kept, irr, irrDrop int
	chars, baseChars, all            int
	baseKept, baseRelKept            int
	asked                            int
}

func (s *ctxScore) add(c ctxEvalCase, keep []bool) {
	s.cases++
	base := baselineKeep(c.Case)
	full := true
	for i, m := range c.Case.Before {
		n := len(m.Body)
		s.all++
		if base[i] {
			s.baseKept++
			s.baseChars += n
			if c.Rel[i] {
				s.baseRelKept++
			}
		}
		if keep[i] {
			s.kept++
			s.chars += n
		}
		if c.Rel[i] {
			s.rel++
			if keep[i] {
				s.relKept++
			} else {
				full = false
			}
		} else {
			s.irr++
			if !keep[i] {
				s.irrDrop++
			}
		}
	}
	if full {
		s.fullRecall++
	}
}

func (s ctxScore) recall() float64    { return pct(s.relKept, s.rel) }
func (s ctxScore) precision() float64 { return pct(s.relKept, s.kept) }

func (s ctxScore) String() string {
	return fmt.Sprintf("recall %d/%d (%.1f%%), all needed kept in %d/%d cases; precision %d/%d (%.1f%%); noise dropped %d/%d (%.1f%%); "+
		"kept %d of %d messages, %d chars — last-40 window: recall %d/%d (%.1f%%), precision %.1f%%, %d messages, %d chars",
		s.relKept, s.rel, s.recall(), s.fullRecall, s.cases, s.relKept, s.kept, s.precision(), s.irrDrop, s.irr, pct(s.irrDrop, s.irr),
		s.kept, s.all, s.chars, s.baseRelKept, s.rel, pct(s.baseRelKept, s.rel), pct(s.baseRelKept, s.baseKept), s.baseKept, s.baseChars)
}

// The deterministic part runs without a model: code's own keeps (root,
// files, the hand-off's request) are needed messages, and code never drops
// a needed one as small talk.
func TestContextEvalRules(t *testing.T) {
	for _, file := range []string{"testdata/context.json", "testdata/context_holdout.json"} {
		t.Setenv("SYSTEM1_CONTEXT_FILE", file)
		if _, err := os.Stat(file); err != nil {
			continue
		}
		for _, c := range loadContextEval(t) {
			f := AnalyzeContext(c.Case, ContextSettings{})
			for i, r := range f.Reason {
				switch r {
				case KeepRoot, KeepFile, KeepHandoff:
					if !c.Rel[i] {
						t.Errorf("%s %s: code keeps message %d (%s) that is not needed: %q", file, c.ID, i, r, c.Case.Before[i].Body)
					}
				case DropSocial, DropEmpty:
					if c.Rel[i] {
						t.Errorf("%s %s: code drops needed message %d (%s): %q", file, c.ID, i, r, c.Case.Before[i].Body)
					}
				}
			}
		}
	}
}

func contextEvalAsker(t *testing.T) Asker {
	t.Helper()
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a Laya server to run the eval")
	}
	cl := NewClient(url, os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60 * time.Second
	if path := os.Getenv("SYSTEM1_EVAL_CACHE"); path != "" {
		return &diskCache{t: t, path: path, next: cl}
	}
	return cl
}

// diskCache keeps answers in a file between eval runs (SYSTEM1_EVAL_CACHE),
// so trying settings doesn't ask Laya again. Laya's answers are
// deterministic. Timing is meaningless with it.
type diskCache struct {
	t    *testing.T
	path string
	next Asker
	m    map[string]Answer
}

func (d *diskCache) Ask(ctx context.Context, batch map[string]Prompt) (Answers, error) {
	if d.m == nil {
		d.m = map[string]Answer{}
		if b, err := os.ReadFile(d.path); err == nil {
			_ = json.Unmarshal(b, &d.m)
		}
	}
	out := Answers{}
	need := map[string]Prompt{}
	for k, p := range batch {
		for name, q := range p.Questions {
			ck := fmt.Sprintf("%x", cacheKey(p, name, q))
			if a, ok := d.m[ck]; ok {
				out[k+"."+name] = a
				continue
			}
			np, ok := need[k]
			if !ok {
				np = Prompt{State: p.State, Questions: map[string]Question{}}
			}
			np.Questions[name] = q
			need[k] = np
		}
	}
	if len(need) == 0 {
		return out, nil
	}
	got, err := d.next.Ask(ctx, need)
	if err != nil {
		return nil, err
	}
	for k, p := range need {
		for name, q := range p.Questions {
			a := got[k+"."+name]
			out[k+"."+name] = a
			d.m[fmt.Sprintf("%x", cacheKey(p, name, q))] = a
		}
	}
	b, _ := json.Marshal(d.m)
	if err := os.WriteFile(d.path, b, 0o644); err != nil {
		d.t.Fatal(err)
	}
	return out, nil
}

func TestContextEval(t *testing.T) {
	cl := contextEvalAsker(t)
	cases := loadContextEval(t)
	set := DefaultContextSettings
	var sc ctxScore
	var pos, neg []float64
	type point struct {
		p, lex float64
		rel    bool
	}
	var pts []point
	type askedCase struct {
		f   ContextFacts
		ans Answers
	}
	all := make([]askedCase, len(cases))
	var total time.Duration
	for i, c := range cases {
		f := AnalyzeContext(c.Case, set)
		start := time.Now()
		ans, err := cl.Ask(context.Background(), ContextPrompts(c.Case, f))
		if err != nil {
			t.Fatal(err)
		}
		el := time.Since(start)
		total += el
		all[i] = askedCase{f, ans}
		d := DecideContext(c.Case, f, ans, set)
		sc.add(c, d.Keep)
		sc.asked += d.Asked
		var missed, noise []string
		for j, m := range c.Case.Before {
			if d.P[j] >= 0 {
				pts = append(pts, point{d.P[j], f.Lex[j], c.Rel[j]})
				if c.Rel[j] {
					pos = append(pos, d.P[j])
				} else {
					neg = append(neg, d.P[j])
				}
			}
			switch {
			case c.Rel[j] && !d.Keep[j]:
				missed = append(missed, fmt.Sprintf("%d(%.2f lex %.2f %q)", j, d.P[j], f.Lex[j], short(m.Body)))
			case !c.Rel[j] && d.Keep[j] && f.Reason[j] == "":
				noise = append(noise, fmt.Sprintf("%d(%.2f lex %.2f %q)", j, d.P[j], f.Lex[j], short(m.Body)))
			}
		}
		kept := 0
		for _, k := range d.Keep {
			if k {
				kept++
			}
		}
		t.Logf("%-24s s%-2d kept %2d/%3d (model %2d of %2d asked, %4dms) missed %v", c.ID, c.Scenario, kept, len(c.Case.Before), d.KeptByModel, d.Asked, el.Milliseconds(), missed)
		if len(noise) > 0 {
			t.Logf("%-24s     noise %v", "", noise)
		}
	}
	t.Logf("TOTAL %s", sc)
	t.Logf("AUC of P(needed) over the %d asked messages: %.3f; %d asked, %s total, %s a case", len(pos)+len(neg), aucOf(pos, neg), sc.asked,
		total.Round(time.Millisecond), (total / time.Duration(max(len(cases), 1))).Round(time.Millisecond))
	for _, sc := range []struct {
		name string
		f    func(p point) float64
	}{{"P", func(p point) float64 { return p.p }}, {"lex", func(p point) float64 { return p.lex }},
		{"max(P,lex)", func(p point) float64 { return max(p.p, p.lex) }}, {"P+lex", func(p point) float64 { return p.p + p.lex }},
		{"P+2lex", func(p point) float64 { return p.p + 2*p.lex }}, {"P*lex", func(p point) float64 { return p.p * p.lex }}} {
		var a, b []float64
		for _, p := range pts {
			if p.rel {
				a = append(a, sc.f(p))
			} else {
				b = append(b, sc.f(p))
			}
		}
		t.Logf("AUC %-10s %.3f", sc.name, aucOf(a, b))
	}
	for _, w := range []float64{0.001, 0.5, 1, 1.5, 2, 3} {
		for _, th := range []float64{0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 1.0} {
			s2 := set
			s2.Threshold, s2.LexWeight = th, w
			var x ctxScore
			for i, c := range cases {
				x.add(c, DecideContext(c.Case, all[i].f, all[i].ans, s2).Keep)
			}
			t.Logf("lex weight %.1f threshold %.2f: %s", w, th, x)
		}
	}
	if path := os.Getenv("SYSTEM1_CONTEXT_RESULTS"); path != "" {
		file := os.Getenv("SYSTEM1_CONTEXT_FILE")
		if file == "" {
			file = "testdata/context.json"
		}
		line, _ := json.Marshal(map[string]any{
			"date": time.Now().UTC().Format(time.RFC3339), "file": file, "note": os.Getenv("SYSTEM1_CONTEXT_NOTE"),
			"settings": set, "question": ContextQuestion.Instructions, "cases": len(cases),
			"recall": round([]float64{sc.recall()})[0], "precision": round([]float64{sc.precision()})[0],
			"noise_dropped": round([]float64{pct(sc.irrDrop, sc.irr)})[0], "full_recall_cases": fmt.Sprintf("%d/%d", sc.fullRecall, sc.cases),
			"kept": sc.kept, "chars": sc.chars, "auc": round([]float64{aucOf(pos, neg)})[0],
			"baseline":    map[string]any{"recall": round([]float64{pct(sc.baseRelKept, sc.rel)})[0], "kept": sc.baseKept, "chars": sc.baseChars},
			"ms_per_case": (total / time.Duration(max(len(cases), 1))).Milliseconds(),
		})
		fh, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(fh, "%s\n", line)
		fh.Close()
	}
}

// TestContextVariants compares state and question wordings by AUC over the
// messages Laya is asked about.
func TestContextVariants(t *testing.T) {
	if os.Getenv("SYSTEM1_CONTEXT_VARIANTS") == "" {
		t.Skip("set SYSTEM1_EVAL_URL and SYSTEM1_CONTEXT_VARIANTS")
	}
	cl := contextEvalAsker(t)
	cases := loadContextEval(t)
	q0, s0 := ContextQuestion, ContextState
	defer func() { ContextQuestion, ContextState = q0, s0 }()
	type variant struct {
		name  string
		q     Question
		state func(t, m CtxMsg) string
	}
	quoted := s0
	plain := func(tr, m CtxMsg) string {
		return fmt.Sprintf("%s asks: %s | Earlier, %s wrote: %s", ctxWho(tr), ctxText(tr, ctxTriggerMax), ctxWho(m), ctxText(m, ctxEarlierMax))
	}
	earlierFirst := func(tr, m CtxMsg) string {
		return fmt.Sprintf("Earlier message: %s: %q\nRequest: %s: %q", ctxWho(m), ctxText(m, ctxEarlierMax), ctxWho(tr), ctxText(tr, ctxTriggerMax))
	}
	vs := []variant{
		{"Q1 help answer (quoted)", q0, quoted},
		{"Q1 help answer (plain)", q0, plain},
		{"Q1 earlier first", q0, earlierFirst},
		{"Q2 same topic", Question{Type: "choice", Instructions: "Is the earlier message about the same thing as the request?",
			Criteria: map[string]string{"yes": "the same thing", "no": "something else"}}, quoted},
		{"Q3 needs", Question{Type: "choice", Instructions: "Does the request need the earlier message?",
			Criteria: map[string]string{"yes": "needs it", "no": "does not need it"}}, quoted},
		{"Q4 noul", Question{Type: "noul", Instructions: "Is the earlier message part of the same conversation as the request?"}, quoted},
		{"Q5 relevant", Question{Type: "choice", Instructions: "Is the earlier message relevant to the request?",
			Criteria: map[string]string{"yes": "relevant", "no": "irrelevant"}}, quoted},
	}
	for _, v := range vs {
		ContextQuestion, ContextState = v.q, v.state
		var pos, neg []float64
		for _, c := range cases {
			f := AnalyzeContext(c.Case, ContextSettings{})
			ans, err := cl.Ask(context.Background(), ContextPrompts(c.Case, f))
			if err != nil {
				t.Fatal(err)
			}
			d := DecideContext(c.Case, f, ans, ContextSettings{})
			for j := range c.Case.Before {
				if d.P[j] < 0 {
					continue
				}
				if c.Rel[j] {
					pos = append(pos, d.P[j])
				} else {
					neg = append(neg, d.P[j])
				}
			}
		}
		slices.Sort(pos)
		t.Logf("%-28s AUC %.3f  (needed: min %.2f median %.2f; others median %.2f)", v.name, aucOf(pos, neg), pos[0], pos[len(pos)/2], median(neg))
	}
}

func median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	ys := slices.Clone(xs)
	slices.Sort(ys)
	return ys[len(ys)/2]
}

// TestContextEvalLimits (0025) measures what a limit on how far back a run's
// context reads costs, without Laya: for each window (the last W messages
// before the trigger, a thread's root always), how many of the needed
// messages are still inside it (the most any selection could keep) and how
// much it is to read. The eval's rooms have no timestamps, so an age limit
// shows here as the window it amounts to in a given room: a room with 20
// messages a day reads 40 under a 2-day limit.
func TestContextEvalLimits(t *testing.T) {
	for _, file := range []string{"testdata/context.json", "testdata/context_holdout.json"} {
		t.Setenv("SYSTEM1_CONTEXT_FILE", file)
		cases := loadContextEval(t)
		total := 0
		var far []int // per case, how far back its oldest needed message is
		for _, c := range cases {
			oldest := 0
			for i, rel := range c.Rel {
				if !rel || (c.Case.Thread && i == 0) {
					continue
				}
				total++
				oldest = max(oldest, len(c.Rel)-i)
			}
			far = append(far, oldest)
		}
		slices.Sort(far)
		t.Logf("%s: %d cases, %d needed messages; oldest needed per case, messages back: %v", file, len(cases), total, far)
		for _, w := range []int{100, 80, 60, 40, 20, 10} {
			kept, all, msgs, chars := 0, 0, 0, 0
			for _, c := range cases {
				n := len(c.Rel)
				in, ok := 0, true
				for i, rel := range c.Rel {
					inside := i >= n-w || (c.Case.Thread && i == 0)
					if inside {
						msgs++
						chars += len(c.Case.Before[i].Body)
					}
					if !rel || (c.Case.Thread && i == 0) {
						continue
					}
					if inside {
						in++
					} else {
						ok = false
					}
				}
				kept += in
				if ok {
					all++
				}
			}
			t.Logf("  window %3d: needed inside %d/%d (%.0f%%), all needed inside in %d/%d cases, %d messages / %d chars read",
				w, kept, total, 100*float64(kept)/float64(max(total, 1)), all, len(cases), msgs, chars)
		}
	}
}
