package mention

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := map[string][]Mention{
		"hi @alex":                         {{Handle: "alex"}},
		"@alex/fizz-mini please look":      {{Handle: "alex", Label: "fizz-mini"}},
		"@alex and @alex again, @bo/x":     {{Handle: "alex"}, {Handle: "bo", Label: "x"}},
		"mail me at a@alex.com":            nil,
		"`@alex` in code":                  nil,
		"```\n@alex in a fence\n```\n@bo":  {{Handle: "bo"}},
		"(@Alex)":                          {{Handle: "alex"}},
		"@-bad @ok-":                       {{Handle: "ok"}},
	}
	for in, want := range cases {
		if got := Parse(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Parse(%q) = %v, want %v", in, got, want)
		}
	}
}
