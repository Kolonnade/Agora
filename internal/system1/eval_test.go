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

// The eval set: realistic messages in a room with Elliot, Tyrell and Joey,
// each labelled with who should respond. Run it against a live laya-server:
//
//	SYSTEM1_EVAL_URL=http://127.0.0.1:8000 go test ./internal/system1 -run Eval -v
//
// SYSTEM1_EVAL_GRID=1 also searches the settings.
type evalFile struct {
	People []string `json:"people"`
	// Persons are people with descriptions (0103), for suggestions.
	Persons []struct {
		Handle      string `json:"handle"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"persons"`
	Agents []struct {
		Handle string `json:"handle"`
		Name   string `json:"name"`
		Role   string `json:"role"`
		Owner  string `json:"owner"` // a person; "" for the author's own
	} `json:"agents"`
	Cases []evalCase `json:"cases"`
}

type evalCase struct {
	ID     string `json:"id"`
	Author string `json:"author"`
	Body   string `json:"body"`
	Prev   []struct {
		Who  string   `json:"who"`
		Body string   `json:"body"`
		Ago  int      `json:"ago"` // seconds before the message; 0 = long ago
		To   []string `json:"to"`  // handles of the agents it woke
	} `json:"prev"`
	Want []string   `json:"want"`
	Alt  [][]string `json:"alt"`
	// Agents, when set, are the handles of the file's agents in this
	// case's room (one file can hold several rooms, 0103).
	Agents []string `json:"agents"`
	// Suggest are the people (handles) the router should suggest
	// mentioning; SuggestAlt other acceptable answers (0103).
	Suggest    []string   `json:"suggest"`
	SuggestAlt [][]string `json:"suggest_alt"`
}

func loadEval(t *testing.T) (evalFile, []Situation) {
	t.Helper()
	return loadEvalFile(t, evalPath())
}

func loadEvalFile(t *testing.T, path string) (evalFile, []Situation) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var e evalFile
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}
	isAgent := map[string]bool{}
	for _, a := range e.Agents {
		isAgent[a.Handle] = true
	}
	var sits []Situation
	for _, c := range e.Cases {
		author := c.Author
		if author == "" {
			author = "Brennan"
		}
		var agents []Agent
		for _, a := range e.Agents {
			if c.Agents != nil && !slices.Contains(c.Agents, a.Handle) {
				continue
			}
			agents = append(agents, Agent{ID: a.Handle, Handle: a.Handle, Name: a.Name, Role: a.Role, Foreign: a.Owner != "" && a.Owner != author})
		}
		now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
		s := Situation{Author: author, Body: c.Body, Agents: agents, At: now}
		for _, p := range e.People {
			if p != author {
				s.People = append(s.People, p)
			}
		}
		for _, p := range e.Persons {
			if p.Name != author {
				s.Persons = append(s.Persons, Person{ID: p.Handle, Handle: p.Handle, Name: p.Name, Description: p.Description})
			}
		}
		for _, p := range c.Prev {
			l := Line{Author: p.Who, Body: p.Body, To: p.To}
			if p.Ago > 0 {
				l.At = now.Add(-time.Duration(p.Ago) * time.Second)
			}
			if isAgent[p.Who] {
				l.Agent, l.AuthorID = true, p.Who
			}
			s.Prev = append(s.Prev, l)
		}
		sits = append(sits, s)
	}
	return e, sits
}

func handles(d Decision) []string {
	var out []string
	for _, p := range d.Picks {
		out = append(out, p.Agent.Handle)
	}
	slices.Sort(out)
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

type score struct {
	n, exact, lenient, posN, top, negN, falsePos, missed int
}

func (s score) String() string {
	return fmt.Sprintf("exact %d/%d (%.1f%%), lenient %d/%d (%.1f%%), top pick %d/%d (%.1f%%), false alarms %d/%d, missed %d/%d",
		s.exact, s.n, 100*float64(s.exact)/float64(s.n), s.lenient, s.n, 100*float64(s.lenient)/float64(s.n),
		s.top, s.posN, 100*float64(s.top)/float64(s.posN), s.falsePos, s.negN, s.missed, s.posN)
}

func evaluate(e evalFile, sits []Situation, facts []Facts, ans []Answers, set Settings, log func(string)) score {
	var sc score
	for i, c := range e.Cases {
		d := Decide(sits[i], facts[i], ans[i], set)
		got := handles(d)
		sc.n++
		ok := sameSet(got, c.Want)
		lenOK := ok
		for _, a := range c.Alt {
			if sameSet(got, a) {
				lenOK = true
			}
		}
		if ok {
			sc.exact++
		}
		if lenOK {
			sc.lenient++
		}
		if c.Want == nil || len0(c.Want) {
			sc.negN++
			if len0(got) == false && !lenOK {
				sc.falsePos++
			}
		} else {
			sc.posN++
			if len0(got) {
				sc.missed++
			} else if slices.Contains(c.Want, d.Picks[0].Agent.Handle) {
				sc.top++
			} else {
				for _, a := range c.Alt {
					if slices.Contains(a, d.Picks[0].Agent.Handle) {
						sc.top++
						break
					}
				}
			}
		}
		if log != nil && !ok {
			mark := "MISS"
			if lenOK {
				mark = "alt "
			}
			fits := []string{}
			for _, a := range sits[i].Agents {
				if p, ok := d.Fit[a.Handle]; ok {
					fits = append(fits, fmt.Sprintf("%s=%.2f", a.Handle[:min(4, len(a.Handle))], p))
				}
				if p, ok := d.Duty[a.Handle]; ok {
					fits = append(fits, fmt.Sprintf("d:%s=%.2f", a.Handle[:min(4, len(a.Handle))], p))
				}
				if p, ok := d.Member[a.Handle]; ok {
					fits = append(fits, fmt.Sprintf("m:%s=%.2f", a.Handle[:min(4, len(a.Handle))], p))
				}
			}
			log(fmt.Sprintf("%s %-10s want %-15v got %-15v req=%.2f %s | %s | %q", mark, c.ID, c.Want, got, d.Request, strings.Join(fits, " "), d.Why, c.Body))
		}
	}
	return sc
}

func len0(x []string) bool { return len(x) == 0 }

func TestEval(t *testing.T) {
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a laya-server to run the eval")
	}
	e, sits := loadEval(t)
	cl := NewClient(url, os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	facts := make([]Facts, len(sits))
	ans := make([]Answers, len(sits))
	for i, s := range sits {
		facts[i] = Analyze(s)
		a, err := cl.Ask(context.Background(), Prompts(s, facts[i]))
		if err != nil {
			t.Fatal(err)
		}
		ans[i] = a
	}
	sc := evaluate(e, sits, facts, ans, DefaultSettings, func(s string) { t.Log(s) })
	t.Logf("defaults %+v: %s", DefaultSettings, sc)

	if os.Getenv("SYSTEM1_EVAL_GRID") == "" {
		return
	}
	type res struct {
		set Settings
		sc  score
	}
	var best []res
	for _, set := range grid() {
		best = append(best, res{set, evaluate(e, sits, facts, ans, set, nil)})
	}
	slices.SortStableFunc(best, func(a, b res) int {
		if a.sc.exact != b.sc.exact {
			return b.sc.exact - a.sc.exact
		}
		return b.sc.lenient - a.sc.lenient
	})
	for _, r := range best[:10] {
		t.Logf("grid %+v: %s", r.set, r.sc)
	}
}

// TestEvalVariants scores other fit wordings, with the default settings and
// the best of a small grid.
func TestEvalVariants(t *testing.T) {
	url := os.Getenv("SYSTEM1_EVAL_URL")
	if url == "" || os.Getenv("SYSTEM1_EVAL_VARIANTS") == "" {
		t.Skip("set SYSTEM1_EVAL_URL and SYSTEM1_EVAL_VARIANTS")
	}
	saved := fitQuestions
	defer func() { fitQuestions = saved }()
	about, needs, askabout := "What is this message about?", "What does this message need?", "What does this message ask about?"
	variants := map[string][]string{
		"about":                {about},
		"needs":                {needs},
		"about+needs":          {about, needs},
		"about+askabout+needs": {about, askabout, needs},
	}
	joeys := map[string]string{
		"seed": "",
		"j1":   "Quick helper: quick questions, looking things up, summaries, lists and small chores.",
		"j2":   "Quick questions and chores: facts, look-ups, summaries, lists and spelling.",
		"j3":   "Errands: quick answers, looking things up, summaries, lists and small tasks.",
		"j4":   "Quick helper: everyday questions, facts, lookups, summaries and small chores.",
	}
	if os.Getenv("SYSTEM1_EVAL_JOEY") == "" {
		joeys = map[string]string{"seed": ""}
	} else {
		variants = map[string][]string{"about+needs": {about, needs}}
	}
	for jn, joey := range joeys {
		for name, qs := range variants {
			name := jn + " " + name
			fitQuestions = qs
			e, sits := loadEval(t)
			if joey != "" {
				for i := range sits {
					sits[i].Agents = slices.Clone(sits[i].Agents)
					sits[i].Agents[2].Role = joey
				}
			}
			cl := NewClient(url, "", 4)
			cl.Timeout = 60e9
			facts := make([]Facts, len(sits))
			ans := make([]Answers, len(sits))
			for i, s := range sits {
				facts[i] = Analyze(s)
				a, err := cl.Ask(context.Background(), Prompts(s, facts[i]))
				if err != nil {
					t.Fatal(err)
				}
				ans[i] = a
			}
			def := evaluate(e, sits, facts, ans, DefaultSettings, nil)
			bestSc, bestSet := score{}, Settings{}
			for _, set := range grid() {
				if sc := evaluate(e, sits, facts, ans, set, nil); sc.exact > bestSc.exact || (sc.exact == bestSc.exact && sc.lenient > bestSc.lenient) {
					bestSc, bestSet = sc, set
				}
			}
			t.Logf("%-22s default: %s", name, def)
			t.Logf("%-22s best %+v: %s", name, bestSet, bestSc)
		}
	}
}

func grid() []Settings {
	var out []Settings
	for _, th := range []float64{0.35, 0.44, 0.5} {
		for _, ft := range []float64{0.1, 0.2, 0.3, 0.44} {
			for _, fm := range []float64{0.02, 0.1, 0.2} {
				for _, mg := range []float64{0.05, 0.1, 0.2} {
					for _, fo := range []float64{0.1, 0.2, 0.3, 0.4} {
						for _, nm := range []float64{0.6, 0.7, 0.8, 0.9} {
							out = append(out, Settings{Threshold: th, FollowThreshold: ft, FitMin: fm, Margin: mg, MaxResponders: 8, NamedMin: nm, FollowMargin: fo})
						}
					}
				}
			}
		}
	}
	return out
}

// evalPath is testdata/eval.json, or SYSTEM1_EVAL_FILE (e.g. the held-out
// testdata/holdout.json, which was written after tuning and never tuned on).
func evalPath() string {
	if p := os.Getenv("SYSTEM1_EVAL_FILE"); p != "" {
		return p
	}
	return "testdata/eval.json"
}
