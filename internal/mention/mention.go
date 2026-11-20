// Package mention finds @mentions in a message body.
//
// "@handle" mentions a person; "@handle/label" mentions one of that person's
// API keys, which is how an agent is addressed. Mentions inside code spans and
// fenced code blocks are ignored, so pasted logs do not page anyone.
package mention

import (
	"regexp"
	"strings"
)

// Mention is one parsed mention.
type Mention struct {
	Handle string
	Label  string // empty for a person
}

// String returns the mention as written, without the @.
func (m Mention) String() string {
	if m.Label == "" {
		return m.Handle
	}
	return m.Handle + "/" + m.Label
}

var re = regexp.MustCompile(`(^|[^A-Za-z0-9_.@/])@([a-z0-9][a-z0-9_-]{0,30}[a-z0-9_]|[a-z0-9])(?:/([a-z0-9][a-z0-9-]{0,30}[a-z0-9]|[a-z0-9]))?`)

var fence = regexp.MustCompile("(?s)```.*?(```|$)")
var span = regexp.MustCompile("`[^`\n]*`")

// quote is a Markdown block quote line: someone else's words, so a mention
// in it ("> @elliot list the skills …" in a pasted doc) wakes nobody.
var quote = regexp.MustCompile(`(?m)^[ \t]*>.*$`)

// Parse returns the distinct mentions in body, in order of first appearance.
func Parse(body string) []Mention {
	body = fence.ReplaceAllString(body, " ")
	body = span.ReplaceAllString(body, " ")
	body = quote.ReplaceAllString(body, " ")
	var out []Mention
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(strings.ToLower(body), -1) {
		mm := Mention{Handle: m[2], Label: m[3]}
		if seen[mm.String()] {
			continue
		}
		seen[mm.String()] = true
		out = append(out, mm)
	}
	return out
}
