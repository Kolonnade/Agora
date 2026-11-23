package system1

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestEvalFan tunes fan-out (0084) over several router eval sets at once:
// FanMin, Margin and GroupMin, scored by exact matches summed over the
// sets, so a setting that helps hackers.json can't quietly cost eval.json.
// It also reports how well Laya's membership answer separates the agents a
// message to a group by role is for from the rest.
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… go test ./internal/system1 -run EvalFan -v
//	SYSTEM1_EVAL_FILES=testdata/eval.json,testdata/hackers.json …
func TestEvalFan(t *testing.T) {
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a laya-server to run the eval")
	}
	files := []string{"testdata/eval.json", "testdata/holdout.json", "testdata/live.json", "testdata/hackathon.json", "testdata/hackers.json"}
	if v := os.Getenv("SYSTEM1_EVAL_FILES"); v != "" {
		files = strings.Split(v, ",")
	}
	cl := NewClient(url, os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	type set struct {
		name  string
		e     evalFile
		sits  []Situation
		facts []Facts
		ans   []Answers
	}
	var sets []set
	var mem, non []float64
	for _, path := range files {
		e, sits := loadEvalFile(t, path)
		s := set{name: path, e: e, sits: sits, facts: make([]Facts, len(sits)), ans: make([]Answers, len(sits))}
		var ms []float64
		questions := 0
		for i, st := range sits {
			s.facts[i] = Analyze(st)
			batch := Prompts(st, s.facts[i])
			for _, p := range batch {
				questions += len(p.Questions)
			}
			t0 := time.Now()
			a, err := cl.Ask(context.Background(), batch)
			if err != nil {
				t.Fatal(err)
			}
			ms = append(ms, float64(time.Since(t0).Microseconds())/1000)
			s.ans[i] = a
			if s.facts[i].RoleGroup == "" {
				continue
			}
			var line []string
			for j, ag := range st.Agents {
				p, _ := memberOf(a, j)
				if slices.Contains(e.Cases[i].Want, ag.Handle) {
					mem = append(mem, p)
					line = append(line, fmt.Sprintf("%s=%.2f*", ag.Handle, p))
				} else {
					non = append(non, p)
					line = append(line, fmt.Sprintf("%s=%.2f", ag.Handle, p))
				}
			}
			t.Logf("group %-8s %q: %s (* = labelled a member)", e.Cases[i].ID, s.facts[i].RoleGroup, strings.Join(line, " "))
		}
		slices.Sort(ms)
		sum := 0.0
		for _, x := range ms {
			sum += x
		}
		t.Logf("latency %s: %d decisions, %.1f questions each, mean %.0f ms, median %.0f ms, p90 %.0f ms, max %.0f ms (every case asked, as if nothing were skipped)",
			path, len(ms), float64(questions)/float64(len(ms)), sum/float64(len(ms)), ms[len(ms)/2], ms[len(ms)*9/10], ms[len(ms)-1])
		sets = append(sets, s)
	}
	if len(mem) > 0 {
		t.Logf("P(member): members %v | others %v | AUC %.3f", round(mem), round(non), aucOf(mem, non))
	}
	scoreAll := func(st Settings) ([]score, int, int) {
		var out []score
		ex, len := 0, 0
		for _, s := range sets {
			sc := evaluate(s.e, s.sits, s.facts, s.ans, st, nil)
			out = append(out, sc)
			ex += sc.exact
			len += sc.lenient
		}
		return out, ex, len
	}
	show := func(label string, st Settings) {
		scs, ex, le := scoreAll(st)
		var b []string
		for i, sc := range scs {
			b = append(b, fmt.Sprintf("%s %d/%d (%d)", strings.TrimSuffix(strings.TrimPrefix(sets[i].name, "testdata/"), ".json"), sc.exact, sc.n, sc.lenient))
		}
		t.Logf("%s FanMin=%.2f Margin=%.2f GroupMin=%.2f: exact %d, lenient %d | %s", label, st.withDefaults().FanMin, st.withDefaults().Margin, st.withDefaults().GroupMin, ex, le, strings.Join(b, ", "))
	}
	show("defaults", Settings{})
	for _, s := range sets {
		for i, c := range s.e.Cases {
			d := Decide(s.sits[i], s.facts[i], s.ans[i], Settings{})
			if !sameSet(handles(d), c.Want) {
				var fits []string
				for _, a := range s.sits[i].Agents {
					fits = append(fits, fmt.Sprintf("%s=%.2f", a.Handle[:min(4, len(a.Handle))], d.Fit[a.Handle]))
				}
				for j := range s.facts[i].Parts {
					fits = append(fits, fmt.Sprintf("| part%d req=%.2f", j+1, s.ans[i][fmt.Sprintf("part%d.request", j)].P("request")))
					for k, a := range s.sits[i].Agents {
						fits = append(fits, fmt.Sprintf("%s=%.2f", a.Handle[:min(4, len(a.Handle))], partFitOf(s.ans[i], j, k)))
					}
				}
				t.Logf("MISS %-8s want %v got %v req=%.2f %s | %s | %q", c.ID, c.Want, handles(d), d.Request, strings.Join(fits, " "), d.Why, c.Body)
			}
		}
	}
	type res struct {
		st      Settings
		ex, len int
	}
	var all []res
	for _, fm := range []float64{0.3, 0.4, 0.5, 0.6, 0.7, 0.8, 0.9} {
		for _, mg := range []float64{0.001, 0.05, 0.1, 0.15, 0.2, 0.3} {
			for _, gm := range []float64{0.3, 0.4, 0.5, 0.6, 0.7} {
				st := Settings{FanMin: fm, Margin: mg, GroupMin: gm}
				_, ex, le := scoreAll(st)
				all = append(all, res{st, ex, le})
			}
		}
	}
	slices.SortStableFunc(all, func(a, b res) int {
		if a.ex != b.ex {
			return b.ex - a.ex
		}
		return b.len - a.len
	})
	for _, r := range all[:12] {
		show("grid", r.st)
	}
}

// TestEvalAgentQuestions compares per-agent questions for fan-out: on
// every case someone should answer, how well each separates the agents in
// the label from the rest (AUC over all agent pairs), and how often its top
// agent is in the label.
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… SYSTEM1_EVAL_VARIANTS=1 go test ./internal/system1 -run EvalAgentQuestions -v
func TestEvalAgentQuestions(t *testing.T) {
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" || os.Getenv("SYSTEM1_EVAL_VARIANTS") == "" {
		t.Skip("set SYSTEM1_EVAL_URL and SYSTEM1_EVAL_VARIANTS")
	}
	files := []string{"testdata/eval.json", "testdata/hackers.json"}
	if v := os.Getenv("SYSTEM1_EVAL_FILES"); v != "" {
		files = strings.Split(v, ",")
	}
	yesNo := func(state, q, yes, no string) Prompt {
		return Prompt{State: state, Questions: map[string]Question{"q": {Type: "choice", Instructions: q,
			Criteria: map[string]string{"yes": yes, "no": no}}}}
	}
	type variant func(s Situation, a Agent) Prompt
	variants := map[string]variant{
		"fit about": func(s Situation, a Agent) Prompt {
			return yesNo(fmt.Sprintf("%q", clip(s.Body)), "What is this message about?", role(a), "something else")
		},
		"fit needs": func(s Situation, a Agent) Prompt {
			return yesNo(fmt.Sprintf("%q", clip(s.Body)), "What does this message need?", role(a), "something else")
		},
		"useful": func(s Situation, a Agent) Prompt {
			n := firstName(a.Name)
			return yesNo(fmt.Sprintf("%s: %s. %s asks: %q", n, role(a), firstName(s.Author), clip(s.Body)),
				fmt.Sprintf("Would %s have something useful to add?", n), "something useful to add", "nothing to add")
		},
		"expert": func(s Situation, a Agent) Prompt {
			n := firstName(a.Name)
			return yesNo(fmt.Sprintf("%s: %s. Message: %q", n, role(a), clip(s.Body)),
				fmt.Sprintf("Is this message in %s's area?", n), "in "+n+"'s area", "outside "+n+"'s area")
		},
		"job for": func(s Situation, a Agent) Prompt {
			n := firstName(a.Name)
			return yesNo(fmt.Sprintf("%q", clip(s.Body)), fmt.Sprintf("Is this a job for %s, the %s?", n, role(a)), "a job for "+n, "a job for someone else")
		},
	}
	cl := NewClient(url, os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	for _, path := range files {
		e, sits := loadEvalFile(t, path)
		names := []string{"fit about", "fit needs", "expert", "job for", "useful", "about+needs", "about+needs+expert", "about+expert"}
		combo := map[string][]string{"about+needs": {"fit about", "fit needs"}, "about+needs+expert": {"fit about", "fit needs", "expert"},
			"about+expert": {"fit about", "expert"}}
		answers := map[int]Answers{}
		for _, name := range names {
			var pos, neg []float64
			top, n := 0, 0
			for i, s := range sits {
				c := e.Cases[i]
				f := Analyze(s)
				if len(c.Want) == 0 || f.Social || len(f.Addressed) > 0 || f.Group || f.RoleGroup != "" || f.Chain {
					continue
				}
				ans := answers[i]
				if ans == nil {
					batch := map[string]Prompt{}
					for vn, v := range variants {
						for j, a := range s.Agents {
							batch[fmt.Sprintf("%s/%d", vn, j)] = v(s, a)
						}
					}
					var err error
					if ans, err = cl.Ask(context.Background(), batch); err != nil {
						t.Fatal(err)
					}
					answers[i] = ans
				}
				parts := combo[name]
				if parts == nil {
					parts = []string{name}
				}
				best, bp := "", -1.0
				for j, a := range s.Agents {
					p := 0.0
					for _, vn := range parts {
						p += ans[fmt.Sprintf("%s/%d.q", vn, j)].P("yes") / float64(len(parts))
					}
					if slices.Contains(c.Want, a.Handle) {
						pos = append(pos, p)
					} else {
						neg = append(neg, p)
					}
					if p > bp {
						best, bp = a.Handle, p
					}
				}
				n++
				if slices.Contains(c.Want, best) {
					top++
				}
			}
			t.Logf("%-22s %-10s AUC %.3f top %d/%d", path, name, aucOf(pos, neg), top, n)
		}
	}
}

// TestEvalGroupVariants compares wordings of the membership question on
// the messages to a group by role in testdata/hackers.json: how well P(one
// of them) separates the agents labelled members from the rest (AUC), and
// at what bar.
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… SYSTEM1_EVAL_VARIANTS=1 go test ./internal/system1 -run EvalGroupVariants -v
func TestEvalGroupVariants(t *testing.T) {
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" || os.Getenv("SYSTEM1_EVAL_VARIANTS") == "" {
		t.Skip("set SYSTEM1_EVAL_URL and SYSTEM1_EVAL_VARIANTS")
	}
	saved := groupPrompt
	defer func() { groupPrompt = saved }()
	yesNo := func(state, q, yes, no string) Prompt {
		return Prompt{State: state, Questions: map[string]Question{"member": {Type: "choice", Instructions: q,
			Criteria: map[string]string{"yes": yes, "no": no}}}}
	}
	variants := map[string]func(Situation, string, Agent) Prompt{
		"role+message": groupPromptRole,
		"role only": func(s Situation, g string, a Agent) Prompt {
			n := firstName(a.Name)
			return yesNo(fmt.Sprintf("%s is the %s.", n, role(a)), fmt.Sprintf("Is %s one of the %s?", n, g), "one of the "+g, "not one of the "+g)
		},
		"role, no name": func(s Situation, g string, a Agent) Prompt {
			return yesNo(role(a)+".", fmt.Sprintf("Is this one of the %s?", g), "one of the "+g, "not one of the "+g)
		},
		"role, a kind": func(s Situation, g string, a Agent) Prompt {
			n := firstName(a.Name)
			return yesNo(fmt.Sprintf("%s: %s.", n, role(a)), fmt.Sprintf("Is %s %s?", n, groupOne(g)), groupOne(g), "something else")
		},
		"who are they": func(s Situation, g string, a Agent) Prompt {
			return yesNo(fmt.Sprintf("The %s.", g), fmt.Sprintf("Who are the %s?", g), role(a), "someone else")
		},
		"addressed": func(s Situation, g string, a Agent) Prompt {
			n := firstName(a.Name)
			return yesNo(fmt.Sprintf("%s writes to the %s: %q %s is the %s.", firstName(s.Author), g, clip(s.Body), n, role(a)),
				fmt.Sprintf("Is this message addressed to %s?", n), "addressed to "+n, "not for "+n)
		},
	}
	cl := NewClient(url, os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	e, sits := loadEvalFile(t, "testdata/hackers.json")
	for name, v := range variants {
		groupPrompt = v
		var mem, non []float64
		for i, s := range sits {
			f := Analyze(s)
			if f.RoleGroup == "" {
				continue
			}
			batch := map[string]Prompt{}
			for j, a := range s.Agents {
				batch[fmt.Sprintf("group%d", j)] = GroupPrompt(s, f.RoleGroup, a)
			}
			ans, err := cl.Ask(context.Background(), batch)
			if err != nil {
				t.Fatal(err)
			}
			for j, a := range s.Agents {
				p, _ := memberOf(ans, j)
				if slices.Contains(e.Cases[i].Want, a.Handle) {
					mem = append(mem, p)
				} else {
					non = append(non, p)
				}
			}
		}
		t.Logf("%-14s AUC %.3f | members %v | others %v", name, aucOf(mem, non), round(mem), round(non))
	}
}
