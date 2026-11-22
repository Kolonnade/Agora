package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/Kolonnade/Agora/internal/docsite"
)

// TestDocsKoloCommands checks every kolo command the published docs show
// (issue 0054), in code blocks and in inline code: the command exists, a
// subcommand is one its help names, each flag appears in its help (or, for
// config set, is a saved runner flag), and a switch is not given a value
// (--runner-pipeline true).
func TestDocsKoloCommands(t *testing.T) {
	rf, _ := newRunnerFlags()
	runnerBool := map[string]bool{}
	rf.VisitAll(func(fl *flagSetFlag) {
		if b, ok := fl.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			runnerBool[fl.Name] = true
		}
	})
	// kolo starts a command at the start of a line, after a shell
	// separator, $( or "--" (claude mcp add agora -- kolo mcp).
	start := regexp.MustCompile(`(?:^\s*(?:\$\s+)?|[;|&]\s*|\$\(|\s--\s+)kolo\s+`)
	checked := 0
	for _, p := range docsite.Pages {
		src, err := docsite.Source(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range codeLines(src) {
			for _, loc := range start.FindAllStringIndex(line, -1) {
				words := strings.Fields(line[loc[1]:])
				if msg := checkKolo(words, runnerBool); msg != "" {
					t.Errorf("%s: `%s`: %s", p.File, strings.TrimSpace(line), msg)
				}
				checked++
			}
		}
	}
	if checked < 100 {
		t.Errorf("checked only %d kolo commands in the docs; is the pattern stale?", checked)
	}
}

// codeLines returns the lines of every code block and every inline code
// span of a document.
func codeLines(src []byte) []string {
	doc := goldmark.New().Parser().Parse(text.NewReader(src))
	var out []string
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			lines := n.Lines()
			for i := 0; i < lines.Len(); i++ {
				s := lines.At(i)
				out = append(out, strings.TrimRight(string(s.Value(src)), "\n"))
			}
		case *ast.CodeSpan:
			var b strings.Builder
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					b.Write(t.Segment.Value(src))
				}
			}
			if s := b.String(); strings.HasPrefix(s, "kolo ") {
				out = append(out, s)
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return out
}

var reSub = regexp.MustCompile(`kolo ([a-z]+) ([a-z][a-z|-]*[a-z])`)

// checkKolo checks the words after "kolo" and returns what is wrong.
func checkKolo(words []string, runnerBool map[string]bool) string {
	// Shell output ("kolo runner: …") and prose are not commands.
	if len(words) == 0 {
		return ""
	}
	i := 0
	if words[0] == "--profile" && len(words) > 1 {
		i = 2
	}
	if i >= len(words) {
		return ""
	}
	name := words[i]
	if strings.HasSuffix(name, ":") || strings.HasPrefix(name, "[") || strings.HasPrefix(name, "<") {
		return ""
	}
	c, ok := commands[name]
	if !ok {
		return "no command " + name
	}
	rest := words[i+1:]
	// Stop at the end of this command on a shell line.
	for j, w := range rest {
		if w == ">" || w == "&&" || w == ";" || w == "#" || strings.HasPrefix(w, "2>") ||
			(w == "|" && j+1 < len(rest) && !strings.HasPrefix(rest[j+1], "-") && !strings.HasPrefix(rest[j+1], "[")) {
			rest = rest[:j]
			break
		}
	}
	subs := map[string]bool{}
	for _, m := range reSub.FindAllStringSubmatch(c.help, -1) {
		if m[1] == name {
			for _, s := range strings.Split(m[2], "|") {
				subs[s] = true
			}
		}
	}
	if len(subs) > 0 && len(rest) > 0 && regexp.MustCompile(`^[a-z][a-z-]*$`).MatchString(rest[0]) && !subs[rest[0]] {
		return name + " has no subcommand " + rest[0]
	}
	for j, w := range rest {
		w = strings.Trim(w, "[]()`\"'")
		if !strings.HasPrefix(w, "-") || w == "-" || w == "--" || strings.HasPrefix(w, "-o") && w != "-o" {
			continue
		}
		flag, _, _ := strings.Cut(w, "=")
		if strings.ToLower(flag) != flag || !regexp.MustCompile(`^--?[a-z][a-z0-9-]*$`).MatchString(flag) {
			continue // a placeholder such as --runner-NAME
		}
		switch flag {
		case "--profile", "--json", "--help", "-h":
			continue
		}
		if r, ok := strings.CutPrefix(flag, "--runner-"); ok && name == "config" {
			if r == "unset" {
				continue
			}
			if rf, _ := newRunnerFlags(); rf.Lookup(r) == nil || !savableRunnerFlag(r) {
				return "kolo runner has no saved flag --" + r
			}
			if runnerBool[r] && !strings.Contains(w, "=") && j+1 < len(rest) && (rest[j+1] == "true" || rest[j+1] == "false") {
				return flag + " is a switch: it takes no value"
			}
			continue
		}
		if !strings.Contains(c.help, flag) {
			return "kolo help " + name + " does not mention " + flag
		}
	}
	return ""
}

func TestCheckKolo(t *testing.T) {
	rf, _ := newRunnerFlags()
	bools := map[string]bool{}
	rf.VisitAll(func(fl *flagSetFlag) {
		if b, ok := fl.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			bools[fl.Name] = true
		}
	})
	for line, bad := range map[string]bool{
		"config set --runner-pipeline":           false,
		"config set --runner-pipeline true":      true,
		"config set --runner-concurrency 5":      false,
		"config set --runner-nonsense 5":         true,
		"broker allow ~/Developer/app":           false,
		"broker approve":                         true,
		"frobnicate --now":                       true,
		"task issues --team app --state f":       false,
		"room set dev --repo github.com/you/app": false,
		"room set dev --remote x":                true,
		"--profile me team roster app":           false,
		"runner reload":                          false,
		"runner: reload: starting":               false,
	} {
		if got := checkKolo(strings.Fields(line), bools); (got != "") != bad {
			t.Errorf("kolo %s: %q, want bad=%v", line, got, bad)
		}
	}
}
