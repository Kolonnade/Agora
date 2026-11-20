package mention

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := map[string][]Mention{
		"hi @alex":                        {{Handle: "alex"}},
		"@alex/fizz-mini please look":     {{Handle: "alex", Label: "fizz-mini"}},
		"@alex and @alex again, @bo/x":    {{Handle: "alex"}, {Handle: "bo", Label: "x"}},
		"mail me at a@alex.com":           nil,
		"`@alex` in code":                 nil,
		"```\n@alex in a fence\n```\n@bo": {{Handle: "bo"}},
		"(@Alex)":                         {{Handle: "alex"}},
		"@-bad @ok-":                      {{Handle: "ok"}},
	}
	for in, want := range cases {
		if got := Parse(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%q) = %v, want %v", in, got, want)
		}
	}
}

// Agent handles may contain underscores (worker_1); a mention takes the
// whole handle, not the part before the underscore.
func TestParseUnderscore(t *testing.T) {
	got := Parse("@worker_1 take #12, then tell @worker_2/runner and @planner_. Not a@worker_3.")
	want := []Mention{{Handle: "worker_1"}, {Handle: "worker_2", Label: "runner"}, {Handle: "planner_"}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}
