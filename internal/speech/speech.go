// Package speech turns a message into what is read aloud (0272): its words
// without Markdown, in parts of a few sentences, each with its language.
package speech

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// Part is one clip's worth of text.
type Part struct {
	Text     string
	Language string // ISO 639-1
}

const (
	firstPart = 200 // characters; short, so that sound starts soon
	laterPart = 450
)

// Parts splits a message for reading aloud. known are the languages there
// are voices for; mine is the reader's, or "".
func Parts(markdown string, known []string, mine string) []Part {
	var out []Part
	limit := firstPart
	for _, s := range sentences(Plain(markdown)) {
		lang := Language(s, known, mine)
		if n := len(out); n > 0 && out[n-1].Language == lang &&
			utf8.RuneCountInString(out[n-1].Text)+1+utf8.RuneCountInString(s) <= limit {
			out[n-1].Text += " " + s
			continue
		}
		if len(out) == 1 {
			limit = laterPart
		}
		out = append(out, Part{s, lang})
	}
	return out
}

var markdownParser = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.Linkify)).Parser()

// Plain is the text of a message as a person would read it out: no marks,
// no code blocks, a link's text and not its address.
func Plain(markdown string) string {
	src := []byte(markdown)
	var b strings.Builder
	line := func() {
		if s := b.String(); s != "" && !strings.HasSuffix(s, "\n") {
			b.WriteByte('\n')
		}
	}
	_ = ast.Walk(markdownParser.Parse(text.NewReader(src)), func(n ast.Node, in bool) (ast.WalkStatus, error) {
		if n.Type() == ast.TypeBlock {
			line()
		}
		if !in {
			if _, ok := n.(*east.TableCell); ok {
				line()
			}
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock, *ast.HTMLBlock, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		case *ast.AutoLink:
			b.WriteString(host(string(n.URL(src))))
			return ast.WalkSkipChildren, nil
		case *ast.Text:
			// Resolve \* and &amp;, as the page does.
			b.Write(unescape(n.Segment.Value(src)))
			if n.SoftLineBreak() || n.HardLineBreak() {
				b.WriteByte('\n')
			}
		case *ast.String:
			b.Write(n.Value)
		}
		return ast.WalkContinue, nil
	})
	return strings.TrimSpace(b.String())
}

var escaped = regexp.MustCompile("\\\\([!-/:-@\\[-`{-~])")

func unescape(b []byte) []byte { return escaped.ReplaceAll(b, []byte("$1")) }

// host is an address as a person would say it: example.com.
func host(u string) string {
	if _, rest, ok := strings.Cut(u, "://"); ok {
		u = rest
	}
	u, _, _ = strings.Cut(u, "/")
	u, _, _ = strings.Cut(u, "?")
	return strings.TrimPrefix(u, "www.")
}

// An end mark counts only before a space, so 3.14 and v2.0 stay whole; the
// Chinese and Japanese ones need none.
var endMark = regexp.MustCompile(`[.!?…؟۔।]+["'”’)\]]*(?:\s+|$)|[。！？]+["'”’)\]」』]*\s*`)

// Words that end in a period in the middle of a sentence.
var abbreviations = map[string]bool{"mr": true, "mrs": true, "ms": true, "dr": true, "prof": true, "st": true,
	"vs": true, "e.g": true, "i.e": true, "approx": true, "fig": true}

func sentences(s string) []string {
	var out []string
	add := func(s string) {
		s = strings.Join(strings.Fields(s), " ")
		if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			out = append(out, cut(s, laterPart)...)
		}
	}
	for _, line := range strings.Split(s, "\n") {
		start := 0
		for _, m := range endMark.FindAllStringIndex(line, -1) {
			if line[m[0]] == '.' && !ends(line[start:m[0]]) {
				continue
			}
			add(line[start:m[1]])
			start = m[1]
		}
		add(line[start:])
	}
	return out
}

// ends reports whether a period after before ends a sentence.
func ends(before string) bool {
	f := strings.Fields(before)
	if len(f) == 0 {
		return false
	}
	w := strings.Trim(f[len(f)-1], `("'“‘`)
	if r, n := utf8.DecodeRuneInString(w); n == len(w) && unicode.IsUpper(r) {
		return false // an initial, as in J. Smith
	}
	if len(f) == 1 && strings.Trim(w, "0123456789") == "" {
		return false // a list number
	}
	return !abbreviations[strings.ToLower(w)]
}

// cut splits a sentence that is too long at a comma, else at a space.
func cut(s string, longest int) []string {
	var out []string
	for utf8.RuneCountInString(s) > longest {
		end := len(string([]rune(s)[:longest]))
		at := strings.LastIndexAny(s[:end], ",;:，、；：")
		if at >= end/3 {
			_, n := utf8.DecodeRuneInString(s[at:])
			at += n
		} else if at = strings.LastIndexByte(s[:end], ' '); at <= 0 {
			at = end
		}
		out = append(out, strings.TrimSpace(s[:at]))
		s = strings.TrimSpace(s[at:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}
