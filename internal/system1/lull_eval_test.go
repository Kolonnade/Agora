package system1

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"
)

// The lull eval: teams whose rooms went quiet with tasks waiting, labelled
// wake (the conversation is over: wake the lead) or skip (someone is waiting
// for a reply, still working, or asked to wait; or code's rules rule it
// out). testdata/lull.json tuned the prompt; testdata/lull_holdout.json
// (SYSTEM1_LULL_FILE) checks it on messages it was not tuned on. Run
// against a live Laya server:
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… go test ./internal/system1 -run LullEval -v
type lullFile struct {
	Agents []struct {
		Handle, Name, Role string
	} `json:"agents"`
	Cases []struct {
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		Want    string `json:"want"`
		Quiet   int    `json:"quiet"`
		Open    int    `json:"open"`
		Blocked int    `json:"blocked"`
		Review  int    `json:"review"`
		Working int    `json:"working"`
		Woke    bool   `json:"woke"`
		Changed *bool  `json:"changed"`
		Prev    []struct {
			Who  string `json:"who"`
			Body string `json:"body"`
		} `json:"prev"`
	} `json:"cases"`
}

func loadLull(t *testing.T) (lullFile, []Lull) {
	t.Helper()
	path := "testdata/lull.json"
	if p := os.Getenv("SYSTEM1_LULL_FILE"); p != "" {
		path = p
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g lullFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	ag := map[string]Agent{}
	for _, a := range g.Agents {
		ag[a.Handle] = Agent{ID: a.Handle, Handle: a.Handle, Name: a.Name, Role: a.Role}
	}
	var ls []Lull
	for _, c := range g.Cases {
		l := Lull{Team: "Core", Lead: ag["paige"], Minutes: 30, Quiet: time.Duration(c.Quiet) * time.Minute,
			Open: c.Open, Blocked: c.Blocked, Review: c.Review, Working: c.Working, Woke: c.Woke, Changed: c.Changed == nil || *c.Changed}
		for _, p := range c.Prev {
			ln := Line{Author: p.Who, Body: p.Body}
			if a, ok := ag[p.Who]; ok {
				ln.Agent, ln.AuthorID, ln.Author = true, a.ID, a.Name
			}
			l.Prev = append(l.Prev, ln)
		}
		ls = append(ls, l)
	}
	return g, ls
}

// The deterministic part of the eval runs without a model: every case code
// rules out must be one labelled skip, and the hold, working, unchanged and
// no-task cases must all be ruled out.
func TestLullEvalRules(t *testing.T) {
	g, ls := loadLull(t)
	for i, c := range g.Cases {
		why := RuleOutLull(ls[i], AnalyzeLull(ls[i]))
		if why != "" && c.Want != "skip" {
			t.Errorf("%s: ruled out (%s) but labelled %s", c.ID, why, c.Want)
		}
		if slices.Contains([]string{"hold", "working", "unchanged", "none"}, c.Kind) && why == "" {
			t.Errorf("%s (%s): not ruled out", c.ID, c.Kind)
		}
	}
}

type lullScore struct {
	n, exact          int
	idle, idleWoke    int // conversations over: woke the lead
	ongoing, falseWke int // someone mid-conversation: woke anyway
	ruled             int
}

func (s lullScore) String() string {
	return fmt.Sprintf("exact %d/%d (%.1f%%); idle woke %d/%d (%.1f%%); ongoing woken by mistake %d/%d; ruled out by code %d",
		s.exact, s.n, pct(s.exact, s.n), s.idleWoke, s.idle, pct(s.idleWoke, s.idle), s.falseWke, s.ongoing, s.ruled)
}

func evalLull(g lullFile, ls []Lull, ans []Answers, set LullSettings, log func(string)) lullScore {
	var s lullScore
	for i, c := range g.Cases {
		f := AnalyzeLull(ls[i])
		d := DecideLull(ls[i], f, ans[i], set)
		got := "skip"
		if d.Wake {
			got = "wake"
		}
		s.n++
		if got == c.Want {
			s.exact++
		}
		if d.Over == -1 {
			s.ruled++
		}
		switch c.Kind {
		case "idle":
			s.idle++
			if d.Wake {
				s.idleWoke++
			}
		case "ongoing":
			s.ongoing++
			if d.Wake {
				s.falseWke++
			}
		}
		if log != nil && got != c.Want {
			log(fmt.Sprintf("MISS %-9s want %-4s got %-4s done=%.2f | %s | %s", c.ID, c.Want, got, d.Over, d.Why, LullPrompt(ls[i], f).State))
		}
	}
	return s
}

func TestLullEval(t *testing.T) {
	if os.Getenv("SYSTEM1_EVAL_URL") == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a Laya server to run the eval")
	}
	g, ls := loadLull(t)
	cl := NewClient(os.Getenv("SYSTEM1_EVAL_URL"), os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	ans := make([]Answers, len(ls))
	var idle, ongoing []float64
	for i, l := range ls {
		f := AnalyzeLull(l)
		if RuleOutLull(l, f) != "" {
			continue
		}
		if Stalled(l) {
			continue
		}
		a, err := cl.Ask(context.Background(), LullPrompts(l, f))
		if err != nil {
			t.Fatal(err)
		}
		ans[i] = a
		switch g.Cases[i].Kind {
		case "idle":
			idle = append(idle, a["lull.done"].P("done"))
		case "ongoing":
			ongoing = append(ongoing, a["lull.done"].P("done"))
		}
	}
	t.Logf("defaults %+v: %s", DefaultLull, evalLull(g, ls, ans, LullSettings{}, func(s string) { t.Log(s) }))
	t.Logf("P(done): idle %v | ongoing %v | AUC %.3f", round(idle), round(ongoing), aucOf(idle, ongoing))
	for _, th := range []float64{0.2, 0.3, 0.4, 0.5, 0.6, 0.7, 0.8} {
		t.Logf("Over=%.1f: %s", th, evalLull(g, ls, ans, LullSettings{Over: th}, nil))
	}
}
