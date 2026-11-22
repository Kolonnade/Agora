package web

import (
	"strings"
	"testing"
	"time"
)

func md(s string) string { return string(Markdown(s, "alex")) }

func TestMarkdownBasics(t *testing.T) {
	cases := []struct{ in, want string }{
		{"hello", "<p>hello</p>\n"},
		{"a\nb", "<p>a<br>\nb</p>\n"},
		{"a\n\nb", "<p>a</p>\n<p>b</p>\n"},
		{"**bold** and *em*", "<p><strong>bold</strong> and <em>em</em></p>\n"},
		{"use `x < y`", "<p>use <code>x &lt; y</code></p>\n"},
		{"``a ` b``", "<p><code>a ` b</code></p>\n"},
		{"- one\n- two", "<ul><li>one</li><li>two</li></ul>\n"},
		{"* one\n* two", "<ul><li>one</li><li>two</li></ul>\n"},
		{"1. one\n2. two", "<ol><li>one</li><li>two</li></ol>\n"},
		{"3. three\n4. four", "<ol start=\"3\"><li>three</li><li>four</li></ol>\n"},
		{"- one\n  more\n- two", "<ul><li>one<br>\nmore</li><li>two</li></ul>\n"},
		{"# Title", "<p><strong>Title</strong></p>\n"},
		{"> quoted\n> text", "<blockquote><p>quoted<br>\ntext</p>\n</blockquote>\n"},
		{"```go\nfmt.Println(\"<hi>\")\n```", "<pre><code class=\"language-go\">fmt.Println(&#34;&lt;hi&gt;&#34;)</code></pre>\n"},
		{"```\nunterminated", "<pre><code>unterminated</code></pre>\n"},
		{"a * b * c", "<p>a * b * c</p>\n"},
		{"2 ** 3", "<p>2 ** 3</p>\n"},
		{`\*not em\*`, "<p>*not em*</p>\n"},
		{"para\n- item", "<p>para</p>\n<ul><li>item</li></ul>\n"},
		{"2026 was\n1999. year", "<p>2026 was<br>\n1999. year</p>\n"},
	}
	for _, c := range cases {
		if got := md(c.in); got != c.want {
			t.Errorf("Markdown(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestMarkdownLinks(t *testing.T) {
	cases := []struct{ in, want string }{
		{"[site](https://example.org/a?b=1&c=2)", `<p><a href="https://example.org/a?b=1&amp;c=2" rel="noopener nofollow" target="_blank">site</a></p>` + "\n"},
		{"see https://example.org/x.", `<p>see <a href="https://example.org/x" rel="noopener nofollow" target="_blank">https://example.org/x</a>.</p>` + "\n"},
		{"(https://example.org/wiki/A_(b))", `<p>(<a href="https://example.org/wiki/A_(b)" rel="noopener nofollow" target="_blank">https://example.org/wiki/A_(b)</a>)</p>` + "\n"},
		{"[**b**](http://x.org)", `<p><a href="http://x.org" rel="noopener nofollow" target="_blank"><strong>b</strong></a></p>` + "\n"},
		// No links inside link text.
		{"[https://a.org](https://b.org)", `<p><a href="https://b.org" rel="noopener nofollow" target="_blank">https://a.org</a></p>` + "\n"},
	}
	for _, c := range cases {
		if got := md(c.in); got != c.want {
			t.Errorf("Markdown(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestMarkdownMentions(t *testing.T) {
	cases := []struct{ in, want string }{
		{"@mina hi", `<p><span class="mention">@mina</span> hi</p>` + "\n"},
		{"@alex hi", `<p><span class="mention mention-me">@alex</span> hi</p>` + "\n"},
		{"@Alex hi", `<p><span class="mention mention-me">@Alex</span> hi</p>` + "\n"},
		{"ask @alex/fizz-mini.", `<p>ask <span class="mention mention-agent">@alex/fizz-mini</span>.</p>` + "\n"},
		{"@worker_1 take this", `<p><span class="mention">@worker_1</span> take this</p>` + "\n"},
		{"ask @worker_1/runner.", `<p>ask <span class="mention mention-agent">@worker_1/runner</span>.</p>` + "\n"},
		{"mail a@alex.org", "<p>mail a@alex.org</p>\n"},
		{"`@alex` in code", "<p><code>@alex</code> in code</p>\n"},
		{"```\n@alex\n```", "<pre><code>@alex</code></pre>\n"},
	}
	for _, c := range cases {
		if got := md(c.in); got != c.want {
			t.Errorf("Markdown(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// TestMarkdownXSS feeds hostile input and checks that no markup the renderer
// did not write itself survives.
func TestMarkdownXSS(t *testing.T) {
	hostile := []string{
		"<script>alert(1)</script>",
		"<img src=x onerror=alert(1)>",
		"[x](javascript:alert(1))",
		"[x](JAVASCRIPT:alert(1))",
		"[x]( javascript:alert(1))",
		"[x](data:text/html;base64,PHNjcmlwdD4=)",
		"[x](vbscript:msgbox)",
		"[x](//evil.example/)",
		"[x](https://a.org\" onmouseover=\"alert(1))",
		"[x](https://a.org'onmouseover='alert(1))",
		"[\"><script>alert(1)</script>](https://a.org)",
		"https://a.org/\"><script>alert(1)</script>",
		"https://a.org/'onmouseover='alert(1)",
		"javascript:alert(1)",
		"**<b>bold</b>**",
		"*<i onclick=x>*",
		"`<script>`",
		"```\n</code></pre><script>alert(1)</script>\n```",
		"```\"><script>\nx\n```",
		"```js\" onload=\"x\nx\n```",
		"``` <script>\ncode\n```",
		"> <script>alert(1)</script>",
		"- <script>alert(1)</script>",
		"# <script>alert(1)</script>",
		"@<script>",
		"@alex<script>alert(1)</script>",
		"<a href=\"javascript:alert(1)\">x</a>",
		"&lt;script&gt;",
		"\x00<script>",
		"[a](http://x.org)[b](javascript:alert(1))",
		"[`code](https://a.org)`",
		"<<script>script>alert(1)<</script>/script>",
		"<svg/onload=alert(1)>",
		"<!-- comment --><style>body{}</style>",
	}
	for _, in := range hostile {
		out := md(in)
		low := strings.ToLower(out)
		for _, bad := range []string{"<script", "<img", "<svg", "<style", "<!--", "<b>", "<i "} {
			if strings.Contains(low, bad) {
				t.Errorf("Markdown(%q) = %q contains %q", in, out, bad)
			}
		}
		// Every tag in the output is one the renderer emits.
		for _, tag := range tagsIn(out) {
			switch tag {
			case "p", "/p", "br", "strong", "/strong", "em", "/em", "code", "/code", "pre", "/pre",
				"ul", "/ul", "ol", "/ol", "li", "/li", "blockquote", "/blockquote", "a", "/a", "span", "/span":
			default:
				t.Errorf("Markdown(%q) = %q emits unexpected tag <%s>", in, out, tag)
			}
		}
		// Attributes only ever carry quoted, escaped values: a raw quote in
		// the source never closes one.
		for _, attr := range attrsIn(out) {
			if !strings.HasPrefix(attr, `href="http`) && !strings.HasPrefix(attr, `class="`) &&
				attr != `rel="noopener nofollow"` && attr != `target="_blank"` && !strings.HasPrefix(attr, `start="`) {
				t.Errorf("Markdown(%q) = %q has unexpected attribute %s", in, out, attr)
			}
		}
	}
}

// tagsIn lists tag names in s (assumes the renderer's own simple markup).
func tagsIn(s string) []string {
	var out []string
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			return out
		}
		s = s[i+1:]
		j := strings.IndexAny(s, " >")
		if j < 0 {
			return append(out, s)
		}
		out = append(out, s[:j])
	}
}

// attrsIn lists name="value" attributes inside tags in s.
func attrsIn(s string) []string {
	var out []string
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			return out
		}
		j := strings.IndexByte(s[i:], '>')
		if j < 0 {
			return out
		}
		tag := s[i+1 : i+j]
		s = s[i+j:]
		sp := strings.IndexByte(tag, ' ')
		if sp < 0 {
			continue
		}
		rest := tag[sp+1:]
		for rest != "" {
			eq := strings.Index(rest, `="`)
			if eq < 0 {
				out = append(out, rest)
				break
			}
			end := strings.IndexByte(rest[eq+2:], '"')
			if end < 0 {
				out = append(out, rest)
				break
			}
			out = append(out, rest[:eq+2+end+1])
			rest = strings.TrimLeft(rest[eq+2+end+1:], " ")
		}
	}
}

func TestMarkdownNoQuadratic(t *testing.T) {
	inputs := []string{
		strings.Repeat("*a ", 20000),
		strings.Repeat("**", 20000),
		strings.Repeat("[", 40000),
		strings.Repeat("[a](", 10000),
		strings.Repeat("`", 40000),
		strings.Repeat("` ``", 10000),
		strings.Repeat("> ", 5000) + "x",
		strings.Repeat("- ", 20000),
	}
	for _, in := range inputs {
		start := time.Now()
		_ = md(in)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("input of %d bytes took %s", len(in), d)
		}
	}
}

func TestSafeURL(t *testing.T) {
	good := []string{"https://a.org", "http://a.org/x?y#z", "HTTPS://A.ORG", "https://user@a.org/"}
	bad := []string{"", "javascript:alert(1)", "https://", "https:///x", "//a.org", "ftp://a.org", "https://a.org/\n", "https://:80/", "mailto:a@b.org"}
	for _, u := range good {
		if !safeURL(u) {
			t.Errorf("safeURL(%q) = false", u)
		}
	}
	for _, u := range bad {
		if safeURL(u) {
			t.Errorf("safeURL(%q) = true", u)
		}
	}
}

// Tables (GitHub style), as agents post them: a header row, a delimiter row
// and body rows, with inline markup, alignment, an escaped pipe, a pipe in a
// code span, and a paragraph right before the table.
func TestMarkdownTable(t *testing.T) {
	src := "I handed out two tasks.\n| Task | What happened |\n|---|:--:|\n| **0053** Keep files | Asked @james to `a|b` claim it |\n| 0057 | x \\| y |\n\nAfter."
	got := string(Markdown(src, ""))
	for _, want := range []string{
		"<p>I handed out two tasks.</p>",
		`<div class="md-table"><table><thead><tr><th>Task</th><th style="text-align:center">What happened</th></tr></thead><tbody>`,
		"<td><strong>0053</strong> Keep files</td>",
		"<code>a|b</code>",
		`<td style="text-align:center">x | y</td>`,
		"</tbody></table></div>",
		"<p>After.</p>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	// Raw HTML in a cell stays escaped; a lone pipe line is not a table.
	if got := string(Markdown("| <b>x</b> |\n|---|\n| <script>1</script> |", "")); strings.Contains(got, "<script>") || strings.Contains(got, "<b>") {
		t.Errorf("unescaped HTML: %s", got)
	}
	if got := string(Markdown("a | b\nnot a table", "")); strings.Contains(got, "<table>") {
		t.Errorf("table without a delimiter row: %s", got)
	}
}
