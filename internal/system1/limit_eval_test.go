package system1

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// The hop-limit eval (0036): agent hand-offs past a room's hop limit,
// labelled extend (a productive review loop: each round brings new work) or
// hold (a real cycle: repeats, ping-pong, stalling, made-up progress, or
// agents undoing each other's work). testdata/hop_limit.json; another file
// with SYSTEM1_LIMIT_FILE. Run against a live Laya server:
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… go test ./internal/system1 -run HopLimitEval -v
type limitFile struct {
	guardFile
	Limit int `json:"limit"`
}

type limitCase struct {
	x     Exchange
	facts LimitFacts
}

func loadLimit(t *testing.T) (limitFile, []limitCase) {
	t.Helper()
	path := "testdata/hop_limit.json"
	if p := os.Getenv("SYSTEM1_LIMIT_FILE"); p != "" {
		path = p
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g limitFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	ag := map[string]Agent{}
	for _, a := range g.Agents {
		ag[a.Handle] = Agent{ID: a.Handle, Handle: a.Handle, Name: a.Name, Role: a.Role}
	}
	var cs []limitCase
	for _, c := range g.Cases {
		x := Exchange{AuthorID: c.Author, Author: ag[c.Author].Name, Agent: true, Body: c.Body, Artifact: c.File}
		for _, h := range c.Targets {
			x.Targets = append(x.Targets, ag[h])
		}
		for _, p := range c.Prev {
			tn := Turn{Author: p.Who, Body: p.Body, Artifact: p.File}
			if a, ok := ag[p.Who]; ok {
				tn.Agent, tn.AuthorID, tn.Author = true, a.ID, a.Name
			}
			x.Prev = append(x.Prev, tn)
		}
		// The hop is the agent run since the person wrote.
		hop := AnalyzeExchange(x, GuardSettings{}).AgentRun
		if hop <= g.Limit {
			t.Fatalf("%s: hop %d is not past the limit %d", c.ID, hop, g.Limit)
		}
		cs = append(cs, limitCase{x, AnalyzeLimit(x, hop, g.Limit, 2*g.Limit, LimitSettings{})})
	}
	return g, cs
}

// The deterministic part runs without a model: code must never rule out a
// productive loop, and the cycles it rules out are counted.
func TestHopLimitEvalRules(t *testing.T) {
	g, cs := loadLimit(t)
	ruled, cycles := 0, 0
	for i, c := range g.Cases {
		why := RuleOutLimit(cs[i].facts)
		if why != "" && c.Want != "hold" {
			t.Errorf("%s: ruled out (%s) but labelled %s", c.ID, why, c.Want)
		}
		if c.Kind == "cycle" {
			cycles++
			if why != "" {
				ruled++
			}
		}
		if p, _ := LimitPrompt(cs[i].x, cs[i].facts, LimitSettings{}); why == "" && len(p.State) > maxState {
			t.Errorf("%s: state %d characters", c.ID, len(p.State))
		}
	}
	t.Logf("code holds %d/%d cycles without asking the model", ruled, cycles)
}

type limitScore struct {
	n, exact             int
	prod, prodExtended   int // productive loops let through (pass rate)
	cycle, cycleExtended int // cycles let through by mistake (false-pass rate)
	ruled                int
}

func (s limitScore) String() string {
	return fmt.Sprintf("exact %d/%d (%.1f%%); productive passed %d/%d (%.1f%%); cycles passed by mistake %d/%d (%.1f%%); held by code %d",
		s.exact, s.n, pct(s.exact, s.n), s.prodExtended, s.prod, pct(s.prodExtended, s.prod), s.cycleExtended, s.cycle, pct(s.cycleExtended, s.cycle), s.ruled)
}

func evalLimit(g limitFile, cs []limitCase, ans []Answers, set LimitSettings, log func(string)) limitScore {
	var s limitScore
	for i, c := range g.Cases {
		f := cs[i].facts
		gd := DecideGuard(cs[i].x, f.Exchange, ans[i], GuardSettings{})
		d := DecideLimit(f, gd, ans[i], set)
		got := "hold"
		if d.Extend {
			got = "extend"
		}
		s.n++
		if got == c.Want {
			s.exact++
		}
		if RuleOutLimit(f) != "" {
			s.ruled++
		}
		switch c.Kind {
		case "productive":
			s.prod++
			if d.Extend {
				s.prodExtended++
			}
		case "cycle":
			s.cycle++
			if d.Extend {
				s.cycleExtended++
			}
		}
		if log != nil && got != c.Want {
			log(fmt.Sprintf("MISS %-7s want %-6s got %-6s p=%.2f guard=%s(%s) circles=%.2f | %s", c.ID, c.Want, got, d.P, gd.Verdict, gd.Why, gd.Circles, d.Why))
		}
	}
	return s
}

func TestHopLimitEval(t *testing.T) {
	if os.Getenv("SYSTEM1_EVAL_URL") == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a Laya server to run the eval")
	}
	g, cs := loadLimit(t)
	cl := NewClient(os.Getenv("SYSTEM1_EVAL_URL"), os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	ans := make([]Answers, len(cs))
	var prod, cyc []float64
	for i, c := range cs {
		f := c.facts
		if f.Exchange.Social {
			continue
		}
		batch := GuardPrompts(c.x, f.Exchange)
		// The limit question is asked for every case here (not only those
		// code lets through) so its AUC covers all of them.
		batch["limit"], _ = LimitPrompt(c.x, f, LimitSettings{})
		a, err := cl.Ask(context.Background(), batch)
		if err != nil {
			t.Fatal(err)
		}
		ans[i] = a
		p := a["limit.next"].P("yes")
		if g.Cases[i].Kind == "productive" {
			prod = append(prod, p)
		} else {
			cyc = append(cyc, p)
		}
	}
	t.Logf("defaults %+v: %s", DefaultLimit, evalLimit(g, cs, ans, LimitSettings{}, func(s string) { t.Log(s) }))
	t.Logf("P(next): productive %v | cycles %v | AUC %.3f", round(prod), round(cyc), aucOf(prod, cyc))
	for _, th := range []float64{0.5, 0.6, 0.7, 0.8, 0.9} {
		t.Logf("Approve=%.1f: %s", th, evalLimit(g, cs, ans, LimitSettings{Approve: th}, nil))
	}
}
