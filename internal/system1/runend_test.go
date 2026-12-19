package system1

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestParseNext(t *testing.T) {
	for in, want := range map[string]NextStep{
		"continue":                        {Kind: "continue"},
		"Continue.":                       {Kind: "continue"},
		"review":                          {Kind: "review"},
		"blocked: no access to .env.dev":  {Kind: "blocked", Detail: "no access to .env.dev"},
		"**blocked** — needs an approval": {Kind: "blocked", Detail: "needs an approval"},
		"waiting: on CI":                  {Kind: "waiting", Detail: "on CI"},
		"done":                            {Kind: "done"},
		"DONE - merged":                   {Kind: "done", Detail: "merged"},
	} {
		got, ok := ParseNext(in)
		if !ok || got != want {
			t.Errorf("ParseNext(%q) = %+v %v, want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "later", "continuing tomorrow", "next run"} {
		if n, ok := ParseNext(in); ok {
			t.Errorf("ParseNext(%q) = %+v, want not ok", in, n)
		}
	}
}

func TestFinalNext(t *testing.T) {
	for in, want := range map[string]string{
		"Did the thing.\n\nNext: continue":                         "continue",
		"Did it.\n**Next:** review\n":                              "review",
		"Did it.\nNext step: blocked: no key\n\nThanks!":           "blocked: no key",
		"Next: continue\n\nmore\ntext\nhere\nand more":             "",
		"No next line here.":                                       "",
		"Did it.\n\nNext: continue\n\n(2 more files not attached)": "continue",
	} {
		if got := FinalNext(in); got != want {
			t.Errorf("FinalNext(%q) = %q, want %q", in, got, want)
		}
	}
}

// fixedAsk answers the run-end question with one choice, or fails.
type fixedAsk struct {
	choice string
	p      float64
	err    error
	asked  int
}

func (f *fixedAsk) Ask(_ context.Context, b map[string]Prompt) (Answers, error) {
	f.asked++
	if _, ok := b["run_end"]; !ok {
		return nil, errors.New("no run_end prompt")
	}
	if f.err != nil {
		return nil, f.err
	}
	return Answers{"run_end.next": {Type: "choice", Choice: f.choice, Probabilities: map[string]float64{f.choice: f.p}}}, nil
}

func TestDecideRunEnd(t *testing.T) {
	ctx := context.Background()
	base := RunEnd{Agent: "elliot", Status: "claimed", End: EndOK, MaxContinues: 6}
	with := func(f func(*RunEnd)) RunEnd { e := base; f(&e); return e }
	for _, c := range []struct {
		name         string
		e            RunEnd
		ask          *fixedAsk
		action, by   string
		person, asks bool
	}{
		{"continue", with(func(e *RunEnd) { e.Next = "continue" }), nil, NextContinue, ByAgent, false, false},
		{"review line", with(func(e *RunEnd) { e.Final = "Done.\n\nNext: review" }), nil, NextReview, ByAgent, false, false},
		{"blocked person", with(func(e *RunEnd) { e.Next = "blocked: needs the API key" }), nil, NextBlocked, ByAgent, true, false},
		{"blocked other", with(func(e *RunEnd) { e.Next = "blocked: the upstream bug #12" }), nil, NextBlocked, ByAgent, false, false},
		{"waiting", with(func(e *RunEnd) { e.Next = "waiting: on CI" }), nil, NextWaiting, ByAgent, false, false},
		{"done", with(func(e *RunEnd) { e.Next = "done"; e.Status = "done" }), nil, NextDone, ByAgent, false, false},
		{"handed on", with(func(e *RunEnd) { e.Status = "needs_build" }), nil, EndNone, ByStatus, false, false},
		{"status blocked", with(func(e *RunEnd) { e.Status = "blocked"; e.StatusNote = "no sandbox access to Postgres" }), nil, NextBlocked, ByStatus, true, false},
		{"no step, laya continue", base, &fixedAsk{choice: NextContinue, p: 0.8}, NextContinue, ByLaya, false, true},
		{"no step, laya owner", base, &fixedAsk{choice: EndNotifyOwner, p: 0.7}, EndNotifyOwner, ByLaya, false, true},
		{"no step, laya leave", base, &fixedAsk{choice: EndLeave, p: 0.7}, EndLeave, ByLaya, false, true},
		{"no step, laya down", base, &fixedAsk{err: ErrDown}, EndWakeLead, ByFallback, false, true},
		{"no step, laya unsure", base, &fixedAsk{choice: NextContinue, p: 0.4}, EndWakeLead, ByFallback, false, true},
		{"no step, no laya", base, nil, EndWakeLead, ByFallback, false, false},
		{"malformed", with(func(e *RunEnd) { e.Final = "Next: tomorrow" }), &fixedAsk{choice: NextContinue, p: 0.9}, NextContinue, ByLaya, false, true},
		{"contradicts done", with(func(e *RunEnd) { e.Next = "done" }), &fixedAsk{choice: EndWakeLead, p: 0.9}, EndWakeLead, ByLaya, false, true},
		{"contradicts continue", with(func(e *RunEnd) { e.Next = "continue"; e.Status = "cancelled" }), &fixedAsk{choice: EndLeave, p: 0.9}, EndLeave, ByLaya, false, true},
		{"cap", with(func(e *RunEnd) { e.Next = "continue"; e.Continues = 6 }), nil, EndWakeLead, ByLimit, false, false},
		{"under cap", with(func(e *RunEnd) { e.Next = "continue"; e.Continues = 5 }), nil, NextContinue, ByAgent, false, false},
		{"cap 0", with(func(e *RunEnd) { e.Next = "continue"; e.MaxContinues = 0 }), nil, EndWakeLead, ByLimit, false, false},
		{"laya cap", with(func(e *RunEnd) { e.Continues = 6 }), &fixedAsk{choice: NextContinue, p: 0.9}, EndWakeLead, ByLimit, false, true},
		{"two errors", with(func(e *RunEnd) { e.End, e.Errors = EndError, 2 }), &fixedAsk{choice: NextContinue, p: 0.9}, EndWakeLead, ByLimit, false, true},
		{"one error", with(func(e *RunEnd) { e.End, e.Errors = EndError, 1 }), &fixedAsk{choice: NextContinue, p: 0.9}, NextContinue, ByLaya, false, true},
		// A run that could not start wakes the lead with the error, no retry (0196).
		{"could not start", with(func(e *RunEnd) {
			e.End, e.Errors, e.Error = EndError, 1, "could not start: starting the live claude runtime: creating a Belfry terminal: dial unix belfry.sock: no such file or directory"
		}), &fixedAsk{choice: NextContinue, p: 0.9}, EndWakeLead, ByRule, false, false},
		{"could not start, old kolo", with(func(e *RunEnd) { e.End, e.Errors, e.Error = EndError, 1, "starting the live codex runtime: boom" }), nil, EndWakeLead, ByRule, false, false},
	} {
		var ask Asker
		if c.ask != nil {
			ask = c.ask
		}
		d := DecideRunEnd(ctx, ask, c.e, RunEndSettings{})
		if d.Action != c.action || d.By != c.by || d.Person != c.person || d.Why == "" {
			t.Errorf("%s: %+v, want %s by %s person %v", c.name, d, c.action, c.by, c.person)
		}
		if c.ask != nil && (c.ask.asked > 0) != c.asks {
			t.Errorf("%s: asked %d", c.name, c.ask.asked)
		}
	}
}

func TestRunEndPrompt(t *testing.T) {
	p := RunEndPrompt(RunEnd{Agent: "james", Status: "open", End: EndLimit, StatusNote: "Files done.",
		Final: strings.Repeat("intro ", 200) + "Pausing at the run limit; the next run adds the docs."})
	if !strings.Contains(p.State, "james") || !strings.Contains(p.State, "turn or time limit") || !strings.Contains(p.State, "Files done") ||
		!strings.Contains(p.State, "the next run adds the docs.") || len(p.State) > 800 {
		t.Fatalf("state %q", p.State)
	}
	q := p.Questions["next"]
	for _, opt := range []string{NextContinue, EndWakeLead, EndNotifyOwner, EndLeave} {
		if q.Criteria[opt] == "" {
			t.Errorf("no criterion for %s", opt)
		}
	}
}

// The run-end eval: testdata/run_end.json, from the three runs that
// stopped mid-task on 2026-11-21 (elliot 0056, james 0053, dennis 0052)
// and others. Cases labelled by code must be decided by code without a
// model; cases labelled laya must go to Laya (and, without one, wake the
// Lead). With SYSTEM1_EVAL_URL set, the laya cases are scored against a
// live Laya server:
//
//	SYSTEM1_EVAL_URL=… SYSTEM1_EVAL_KEY=… go test ./internal/system1 -run RunEndEval -v
type runEndCase struct {
	ID         string `json:"id"`
	By         string `json:"by"`
	Want       string `json:"want"`
	Person     bool   `json:"person"`
	Agent      string `json:"agent"`
	Status     string `json:"status"`
	End        string `json:"end"`
	Error      string `json:"error"`
	StatusNote string `json:"status_note"`
	Final      string `json:"final"`
	Next       string `json:"next"`
	Continues  int    `json:"continues"`
	Errors     int    `json:"errors"`
}

func loadRunEnd(t *testing.T) []runEndCase {
	t.Helper()
	b, err := os.ReadFile("testdata/run_end.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []runEndCase `json:"cases"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f.Cases
}

func (c runEndCase) runEnd() RunEnd {
	return RunEnd{Agent: c.Agent, Task: c.ID, Status: c.Status, StatusNote: c.StatusNote, End: c.End, Error: c.Error,
		Final: c.Final, Next: c.Next, Continues: c.Continues, MaxContinues: DefaultMaxContinues, Errors: c.Errors}
}

func TestRunEndEvalRules(t *testing.T) {
	cases := loadRunEnd(t)
	if len(cases) < 3 {
		t.Fatal("no cases")
	}
	for _, c := range cases {
		ask := &fixedAsk{choice: c.Want, p: 0.9}
		d := DecideRunEnd(context.Background(), ask, c.runEnd(), RunEndSettings{})
		switch c.By {
		case "code":
			if ask.asked != 0 || d.Action != c.Want || d.Person != c.Person {
				t.Errorf("%s: %+v (asked %d), want %s by code", c.ID, d, ask.asked, c.Want)
			}
		case "laya":
			if ask.asked != 1 || d.Action != c.Want {
				t.Errorf("%s: %+v (asked %d), want %s from Laya", c.ID, d, ask.asked, c.Want)
			}
			if d := DecideRunEnd(context.Background(), nil, c.runEnd(), RunEndSettings{}); d.Action != EndWakeLead || d.By != ByFallback {
				t.Errorf("%s without Laya: %+v, want the lead", c.ID, d)
			}
		default:
			t.Errorf("%s: by %q", c.ID, c.By)
		}
	}
}

func TestRunEndEval(t *testing.T) {
	if os.Getenv("SYSTEM1_EVAL_URL") == "" {
		t.Skip("set SYSTEM1_EVAL_URL to a Laya server to run the eval")
	}
	cl := NewClient(os.Getenv("SYSTEM1_EVAL_URL"), os.Getenv("SYSTEM1_EVAL_KEY"), 4)
	cl.Timeout = 60e9
	n, ok := 0, 0
	for _, c := range loadRunEnd(t) {
		if c.By != "laya" {
			continue
		}
		n++
		d := DecideRunEnd(context.Background(), cl, c.runEnd(), RunEndSettings{})
		if d.Action == c.Want {
			ok++
		} else {
			t.Logf("MISS %-20s want %-12s got %-12s (%s) | %s", c.ID, c.Want, d.Action, d.Why, RunEndPrompt(c.runEnd()).State)
		}
	}
	t.Logf("run end: %d/%d", ok, n)
}

// TestStartFailureWhy (0196): the lead's reason carries the runner's error.
func TestStartFailureWhy(t *testing.T) {
	err := "could not start: starting the live claude runtime: creating a Belfry terminal for kolo runtime-host: dial unix /x/belfry.sock: connect: no such file or directory"
	d := DecideRunEnd(context.Background(), nil, RunEnd{End: EndError, Errors: 1, Error: err}, RunEndSettings{})
	if !strings.Contains(d.Why, "belfry.sock: connect: no such file or directory") || strings.Contains(d.Why, "could not start: starting") ||
		!strings.Contains(d.Why, "not the task") {
		t.Errorf("why %q", d.Why)
	}
	if StartFailure("the turn failed") || StartFailure("") || !StartFailure(" could not start: x") {
		t.Error("StartFailure")
	}
	d = DecideRunEnd(context.Background(), &fixedAsk{choice: NextContinue, p: 0.9}, RunEnd{End: EndError, Errors: 2, Error: "claude exited 1: rate limited"}, RunEndSettings{})
	if !strings.Contains(d.Why, "claude exited 1: rate limited") {
		t.Errorf("two errors: why %q lacks the error", d.Why)
	}
}
