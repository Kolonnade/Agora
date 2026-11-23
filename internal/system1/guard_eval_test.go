package system1

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
)

// The agent↔agent eval: messages from agents that would wake other agents,
// labelled wake (a real handoff), quiet (a wrap-up) or stop (going in
// circles). Run against a live Laya server:
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… go test ./internal/system1 -run GuardEval -v
type guardFile struct {
	Agents []struct {
		Handle, Name, Role string
	} `json:"agents"`
	Cases []struct {
		ID      string   `json:"id"`
		Author  string   `json:"author"`
		Targets []string `json:"targets"`
		Body    string   `json:"body"`
		File    bool     `json:"file"`
		Want    string   `json:"want"`
		Alt     []string `json:"alt"`
		Kind    string   `json:"kind"`
		// Siblings: agents the person's message woke along with the
		// author (one fan-out).
		Siblings []string `json:"siblings"`
		Prev     []struct {
			Who  string `json:"who"`
			Body string `json:"body"`
			File bool   `json:"file"`
		} `json:"prev"`
	} `json:"cases"`
}

func loadGuard(t *testing.T) (guardFile, []Exchange) {
	t.Helper()
	path := "testdata/agents.json"
	if p := os.Getenv("SYSTEM1_GUARD_FILE"); p != "" {
		path = p
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g guardFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	ag := map[string]Agent{}
	for _, a := range g.Agents {
		ag[a.Handle] = Agent{ID: a.Handle, Handle: a.Handle, Name: a.Name, Role: a.Role}
	}
	var xs []Exchange
	for _, c := range g.Cases {
		x := Exchange{AuthorID: c.Author, Author: ag[c.Author].Name, Agent: true, Body: c.Body, Artifact: c.File, RoomAgents: len(g.Agents)}
		for _, h := range c.Targets {
			x.Targets = append(x.Targets, ag[h])
		}
		for _, h := range c.Siblings {
			if x.Siblings == nil {
				x.Siblings = map[string]bool{}
			}
			x.Siblings[h] = true
		}
		for _, p := range c.Prev {
			tn := Turn{Author: p.Who, Body: p.Body, Artifact: p.File}
			if a, ok := ag[p.Who]; ok {
				tn.Agent, tn.AuthorID, tn.Author = true, a.ID, a.Name
			}
			x.Prev = append(x.Prev, tn)
		}
		xs = append(xs, x)
	}
	return g, xs
}

type guardScore struct {
	n, exact, lenient              int
	circ, circCaught, circStopped  int
	prod, prodStopped, prodQuieted int
	wrap, wrapQuiet                int
}

func (s guardScore) String() string {
	return fmt.Sprintf("exact %d/%d (%.1f%%), lenient %d/%d (%.1f%%); circular recall %d/%d (%.1f%%), %d flagged; productive or handoff false stops %d/%d, false quiets %d/%d; wrap-ups kept quiet %d/%d",
		s.exact, s.n, pct(s.exact, s.n), s.lenient, s.n, pct(s.lenient, s.n), s.circCaught, s.circ, pct(s.circCaught, s.circ), s.circStopped,
		s.prodStopped, s.prod, s.prodQuieted, s.prod, s.wrapQuiet, s.wrap)
}

func pct(a, b int) float64 { return 100 * float64(a) / float64(max(b, 1)) }

func evalGuard(g guardFile, xs []Exchange, fs []ExchangeFacts, ans []Answers, set GuardSettings, log func(string)) guardScore {
	var s guardScore
	for i, c := range g.Cases {
		d := DecideGuard(xs[i], fs[i], ans[i], set)
		s.n++
		ok := d.Verdict == c.Want
		len := ok || slices.Contains(c.Alt, d.Verdict)
		if ok {
			s.exact++
		}
		if len {
			s.lenient++
		}
		switch c.Kind {
		case "circular":
			s.circ++
			if d.Verdict != Wake {
				s.circCaught++
			}
			if d.Verdict == Stop {
				s.circStopped++
			}
		case "productive", "handoff":
			s.prod++
			if d.Verdict == Stop {
				s.prodStopped++
			} else if d.Verdict == Quiet {
				s.prodQuieted++
			}
		case "wrapup":
			s.wrap++
			if d.Verdict != Wake {
				s.wrapQuiet++
			}
		}
		if log != nil && !ok {
			mark := "MISS"
			if len {
				mark = "alt "
			}
			f := fs[i]
			log(fmt.Sprintf("%s %-8s want %-5s got %-5s run=%d rep=%s/%.2f art=%v social=%v circles=%.2f handoff=%v | %s | %q",
				mark, c.ID, c.Want, d.Verdict, f.AgentRun, f.RepeatOf, f.RepeatSim, f.NewArtifact, f.Social, d.Circles, d.Handoff, d.Why, c.Body))
		}
	}
	return s
}

func askGuard(t *testing.T, xs []Exchange, set GuardSettings) ([]ExchangeFacts, []Answers) {
	cl := NewClient(os.Getenv("SYSTEM1_EVAL_URL"), os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	fs := make([]ExchangeFacts, len(xs))
	ans := make([]Answers, len(xs))
	for i, x := range xs {
		fs[i] = AnalyzeExchange(x, set)
		a, err := cl.Ask(context.Background(), GuardPrompts(x, fs[i]))
		if err != nil {
			t.Fatal(err)
		}
		ans[i] = a
	}
	return fs, ans
}

func TestGuardEval(t *testing.T) {
	if os.Getenv("SYSTEM1_EVAL_URL") == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a Laya server to run the eval")
	}
	g, xs := loadGuard(t)
	fs, ans := askGuard(t, xs, GuardSettings{})
	t.Logf("defaults %+v: %s", DefaultGuard, evalGuard(g, xs, fs, ans, GuardSettings{}, func(s string) { t.Log(s) }))
	// How well P(circles) alone separates circular from productive chains.
	var circ, prod []float64
	repeatCirc, repeatProd := 0, 0
	for i, c := range g.Cases {
		p, ok := ans[i]["loop.circles"]
		if c.Kind == "circular" {
			if fs[i].RepeatOf != "" {
				repeatCirc++
			}
			if ok {
				circ = append(circ, p.P("circles"))
			}
		} else if c.Want == Wake {
			if fs[i].RepeatOf != "" {
				repeatProd++
			}
			if ok {
				prod = append(prod, p.P("circles"))
			}
		}
	}
	t.Logf("P(circles): circular %v | productive %v | AUC %.3f; repeat detected in %d circular, %d productive", round(circ), round(prod), aucOf(circ, prod), repeatCirc, repeatProd)
	if os.Getenv("SYSTEM1_EVAL_GRID") == "" {
		return
	}
	type res struct {
		set GuardSettings
		sc  guardScore
	}
	var best []res
	for _, h := range []float64{0.3, 0.4, 0.5, 0.6, 0.7} {
		for _, st := range []float64{0.01, 0.05, 0.1} {
			for _, c := range []float64{0.4, 0.5, 0.6, 0.7, 0.8} {
				for _, r := range []float64{0.4, 0.5, 0.6, 0.7} {
					set := GuardSettings{Handoff: h, HandoffStep: st, Circles: c, Repeat: r}
					fs2 := make([]ExchangeFacts, len(xs))
					for i, x := range xs {
						fs2[i] = AnalyzeExchange(x, set)
					}
					// Answers depend on the facts only through the loop prompt;
					// grid over Repeat reuses the asked answers (approximate).
					best = append(best, res{set, evalGuard(g, xs, fs2, ans, set, nil)})
				}
			}
		}
	}
	slices.SortStableFunc(best, func(a, b res) int {
		ka := a.sc.lenient*100 - a.sc.prodStopped*10 + a.sc.circCaught
		kb := b.sc.lenient*100 - b.sc.prodStopped*10 + b.sc.circCaught
		return kb - ka
	})
	for _, r := range best[:8] {
		t.Logf("grid %+v: %s", r.set, r.sc)
	}
}

func round(xs []float64) []float64 {
	out := make([]float64, len(xs))
	for i, x := range xs {
		out[i] = float64(int(x*100+0.5)) / 100
	}
	return out
}

func aucOf(pos, neg []float64) float64 {
	n, s := 0.0, 0.0
	for _, p := range pos {
		for _, q := range neg {
			n++
			switch {
			case p > q:
				s++
			case p == q:
				s += 0.5
			}
		}
	}
	if n == 0 {
		return 0
	}
	return s / n
}
