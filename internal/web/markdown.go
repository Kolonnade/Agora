package web

import (
	"html/template"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Markdown renders a message body as safe HTML.
//
// Everything is escaped first; only a small, fixed set of constructs becomes
// markup: paragraphs and line breaks, **bold**, *emphasis*, `code`, fenced
// code blocks, bullet and numbered lists, block quotes, tables (GitHub
// style: a header row, a |---| delimiter row, then body rows), links (http
// and https only), bare URLs, and @mentions. Headings render as bold paragraphs. Raw
// HTML is never passed through, in any position.
//
// me is the reader's handle; a mention of it is highlighted as theirs.
func Markdown(src, me string) template.HTML { return MarkdownWith(src, me, nil) }

// MarkdownWith is Markdown, with agents naming the handles of agent members,
// whose mentions are shown in the agent color.
func MarkdownWith(src, me string, agents map[string]bool) template.HTML {
	return MarkdownIn(src, me, agents, nil)
}

// MarkdownIn is MarkdownWith, with rooms naming the slugs of the rooms the
// reader is in: a #slug at the start of a word that names one becomes a link
// to that room (0111). Any other #slug stays plain text, so room names don't
// leak to readers who aren't in them.
func MarkdownIn(src, me string, agents, rooms map[string]bool) template.HTML {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	src = strings.ReplaceAll(src, "\r", "\n")
	src = strings.ReplaceAll(src, "\x00", "�")
	var b strings.Builder
	md := &mdRenderer{me: strings.ToLower(me), agents: agents, rooms: rooms}
	md.blocks(&b, strings.Split(src, "\n"), 0)
	return template.HTML(b.String())
}

type mdRenderer struct {
	me     string
	agents map[string]bool
	rooms  map[string]bool // slugs of the reader's rooms
	padded int             // empty cells added to short table rows so far
}

var (
	reFence    = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})\\s*([^`]*)$")
	reBullet   = regexp.MustCompile(`^ {0,3}[-*+][ \t]+(.*)$`)
	reOrdered  = regexp.MustCompile(`^ {0,3}(\d{1,9})[.)][ \t]+(.*)$`)
	reHeading  = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.*?)[ \t#]*$`)
	reQuote    = regexp.MustCompile(`^ {0,3}>[ ]?(.*)$`)
	reLang     = regexp.MustCompile(`^[A-Za-z0-9_+#.-]{1,24}$`)
	reTableSep = regexp.MustCompile(`^ {0,3}\|?[ \t]*:?-+:?[ \t]*(\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$`)
	reRoomRef  = regexp.MustCompile(`^#([a-z0-9][a-z0-9-]*)`)
	reMention  = regexp.MustCompile(`^@([A-Za-z0-9][A-Za-z0-9_-]{0,30}[A-Za-z0-9_]|[A-Za-z0-9])(?:/([A-Za-z0-9][A-Za-z0-9-]{0,30}[A-Za-z0-9]|[A-Za-z0-9]))?`)
)

const maxQuoteDepth = 4

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// startsBlock reports whether line begins a block that interrupts a paragraph.
func startsBlock(line string) bool {
	return reFence.MatchString(line) || reBullet.MatchString(line) || reHeading.MatchString(line) ||
		reQuote.MatchString(line) || isOrderedStart(line)
}

// isOrderedStart is a numbered item that may interrupt a paragraph. Only "1."
// does, so a sentence that happens to start with a year stays a sentence.
func isOrderedStart(line string) bool {
	m := reOrdered.FindStringSubmatch(line)
	return m != nil && m[1] == "1"
}

func (md *mdRenderer) blocks(b *strings.Builder, lines []string, depth int) {
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case blank(line):
			i++

		case reFence.MatchString(line):
			m := reFence.FindStringSubmatch(line)
			marker := m[1]
			lang := strings.TrimSpace(m[2])
			var code []string
			i++
			for i < len(lines) {
				t := strings.TrimSpace(lines[i])
				if strings.HasPrefix(t, marker[:3]) && strings.Trim(t, marker[:1]) == "" && len(t) >= len(marker) {
					i++
					break
				}
				code = append(code, lines[i])
				i++
			}
			b.WriteString("<pre><code")
			if lang != "" && reLang.MatchString(lang) {
				b.WriteString(` class="language-`)
				b.WriteString(template.HTMLEscapeString(lang))
				b.WriteString(`"`)
			}
			b.WriteString(">")
			b.WriteString(template.HTMLEscapeString(strings.Join(code, "\n")))
			b.WriteString("</code></pre>\n")

		case reHeading.MatchString(line):
			m := reHeading.FindStringSubmatch(line)
			b.WriteString("<p><strong>")
			b.WriteString(md.inline(m[1], true))
			b.WriteString("</strong></p>\n")
			i++

		case reQuote.MatchString(line):
			var inner []string
			for i < len(lines) && reQuote.MatchString(lines[i]) {
				inner = append(inner, reQuote.FindStringSubmatch(lines[i])[1])
				i++
			}
			if depth >= maxQuoteDepth {
				b.WriteString("<p>")
				b.WriteString(md.inline(strings.Join(inner, "\n"), true))
				b.WriteString("</p>\n")
				continue
			}
			b.WriteString("<blockquote>")
			md.blocks(b, inner, depth+1)
			b.WriteString("</blockquote>\n")

		case isTableStart(lines, i):
			i = md.table(b, lines, i)

		case reBullet.MatchString(line), reOrdered.MatchString(line):
			i = md.list(b, lines, i)

		default:
			var para []string
			for i < len(lines) && !blank(lines[i]) && (len(para) == 0 || !startsBlock(lines[i])) && !isTableStart(lines, i) {
				para = append(para, strings.TrimSpace(lines[i]))
				i++
			}
			b.WriteString("<p>")
			b.WriteString(md.inline(strings.Join(para, "\n"), true))
			b.WriteString("</p>\n")
		}
	}
}

// list renders a run of bullet or numbered items starting at lines[i] and
// returns the index after it. Indented or lazy lines continue the previous
// item; a blank line ends the list unless another item of the same kind
// follows it.
func (md *mdRenderer) list(b *strings.Builder, lines []string, i int) int {
	ordered := !reBullet.MatchString(lines[i])
	item := func(line string) (string, bool) {
		if ordered {
			if m := reOrdered.FindStringSubmatch(line); m != nil {
				return m[2], true
			}
			return "", false
		}
		if m := reBullet.FindStringSubmatch(line); m != nil {
			return m[1], true
		}
		return "", false
	}
	if ordered {
		start := reOrdered.FindStringSubmatch(lines[i])[1]
		if n, err := strconv.Atoi(start); err == nil && n != 1 {
			b.WriteString(`<ol start="` + strconv.Itoa(n) + `">`)
		} else {
			b.WriteString("<ol>")
		}
	} else {
		b.WriteString("<ul>")
	}
	var items []string
	for i < len(lines) {
		line := lines[i]
		if text, ok := item(line); ok {
			items = append(items, text)
			i++
			continue
		}
		if blank(line) {
			// Look past blank lines for another item of the same kind.
			j := i
			for j < len(lines) && blank(lines[j]) {
				j++
			}
			if j < len(lines) {
				if _, ok := item(lines[j]); ok {
					i = j
					continue
				}
			}
			break
		}
		// A line that starts another kind of block ends the list.
		if reFence.MatchString(line) || reHeading.MatchString(line) || reQuote.MatchString(line) ||
			reBullet.MatchString(line) || reOrdered.MatchString(line) {
			break
		}
		items[len(items)-1] += "\n" + strings.TrimSpace(line)
		i++
	}
	for _, it := range items {
		b.WriteString("<li>")
		b.WriteString(md.inline(strings.TrimSpace(it), true))
		b.WriteString("</li>")
	}
	if ordered {
		b.WriteString("</ol>\n")
	} else {
		b.WriteString("</ul>\n")
	}
	return i
}

// Bounds that keep the inline scanner linear on hostile input.
const (
	maxLinkText = 1000
	maxURL      = 2048
)

// inline renders one paragraph's text. links is false inside link text, so
// links never nest.
func (md *mdRenderer) inline(s string, links bool) string {
	var (
		b     strings.Builder
		start = 0 // start of the pending plain-text run
		// Once a closing delimiter is not found after some position, it is
		// not found after any later one either; remember that so a long
		// run of unmatched openers stays linear.
		noStrong, noEm bool
		noTicks        = map[int]bool{}
	)
	flush := func(end int) {
		if end > start {
			b.WriteString(template.HTMLEscapeString(s[start:end]))
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && isPunct(s[i+1]):
			flush(i)
			b.WriteString(template.HTMLEscapeString(s[i+1 : i+2]))
			i += 2
			start = i
			continue

		case c == '`':
			n := 0
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			if !noTicks[n] {
				if end := closingTicks(s, i+n, n); end >= 0 {
					flush(i)
					code := s[i+n : end]
					if len(code) > 2 && code[0] == ' ' && code[len(code)-1] == ' ' && strings.Trim(code, " ") != "" {
						code = code[1 : len(code)-1]
					}
					b.WriteString("<code>")
					b.WriteString(template.HTMLEscapeString(code))
					b.WriteString("</code>")
					i = end + n
					start = i
					continue
				}
				noTicks[n] = true
			}
			i += n
			continue

		case c == '*' && strings.HasPrefix(s[i:], "**"):
			if !noStrong && i+2 < len(s) && !isSpace(s[i+2]) {
				if end := closingStrong(s, i+2); end >= 0 {
					flush(i)
					b.WriteString("<strong>")
					b.WriteString(md.inline(s[i+2:end], links))
					b.WriteString("</strong>")
					i = end + 2
					start = i
					continue
				}
				noStrong = true
			}
			i += 2
			continue

		case c == '*':
			if !noEm && i+1 < len(s) && !isSpace(s[i+1]) && s[i+1] != '*' {
				if end := closingEm(s, i+1); end >= 0 {
					flush(i)
					b.WriteString("<em>")
					b.WriteString(md.inline(s[i+1:end], links))
					b.WriteString("</em>")
					i = end + 1
					start = i
					continue
				}
				noEm = true
			}
			i++
			continue

		case c == '[' && links:
			if text, href, next, ok := parseLink(s, i); ok {
				flush(i)
				writeLink(&b, href, md.inline(text, false))
				i = next
				start = i
				continue
			}

		case (c == 'h' || c == 'H') && links && (i == 0 || !isWordByte(s[i-1])):
			if u, next, ok := autolink(s, i); ok {
				flush(i)
				writeLink(&b, u, template.HTMLEscapeString(u))
				i = next
				start = i
				continue
			}

		case c == '@' && (i == 0 || !isMentionPrefix(s[i-1])):
			if m := reMention.FindStringSubmatchIndex(s[i:]); m != nil {
				flush(i)
				text := s[i : i+m[1]]
				handle := strings.ToLower(s[i+m[2] : i+m[3]])
				class := "mention"
				switch {
				case m[4] >= 0, md.agents[handle]:
					class += " mention-agent"
				case handle == md.me && md.me != "":
					class += " mention-me"
				}
				b.WriteString(`<span class="` + class + `">`)
				b.WriteString(template.HTMLEscapeString(text))
				b.WriteString("</span>")
				i += m[1]
				start = i
				continue
			}

		case c == '#' && links && md.rooms != nil && (i == 0 || !isMentionPrefix(s[i-1])):
			if m := reRoomRef.FindStringSubmatch(s[i:]); m != nil && md.rooms[m[1]] {
				flush(i)
				b.WriteString(`<a class="room-ref" href="/r/` + url.PathEscape(m[1]) + `">#` + template.HTMLEscapeString(m[1]) + "</a>")
				i += len(m[0])
				start = i
				continue
			}

		case c == '\n':
			flush(i)
			b.WriteString("<br>\n")
			i++
			start = i
			continue
		}
		i++
	}
	flush(len(s))
	return b.String()
}

// closingTicks finds a run of exactly n backticks at or after from.
func closingTicks(s string, from, n int) int {
	for i := from; i < len(s); {
		j := strings.IndexByte(s[i:], '`')
		if j < 0 {
			return -1
		}
		i += j
		k := 0
		for i+k < len(s) && s[i+k] == '`' {
			k++
		}
		if k == n {
			return i
		}
		i += k
	}
	return -1
}

// closingStrong finds "**" after from whose preceding byte is not a space.
func closingStrong(s string, from int) int {
	for i := from; i < len(s); {
		j := strings.Index(s[i:], "**")
		if j < 0 {
			return -1
		}
		i += j
		if i > from && !isSpace(s[i-1]) {
			return i
		}
		i++
	}
	return -1
}

// closingEm finds a single "*" after from whose preceding byte is not a space.
func closingEm(s string, from int) int {
	for i := from; i < len(s); {
		j := strings.IndexByte(s[i:], '*')
		if j < 0 {
			return -1
		}
		i += j
		if i > from && !isSpace(s[i-1]) && !(i+1 < len(s) && s[i+1] == '*') {
			return i
		}
		for i < len(s) && s[i] == '*' {
			i++
		}
	}
	return -1
}

// parseLink reads [text](url) at s[i].
func parseLink(s string, i int) (text, href string, next int, ok bool) {
	limit := min(len(s), i+1+maxLinkText)
	depth := 0
	close := -1
	for j := i + 1; j < limit; j++ {
		switch s[j] {
		case '\\':
			j++
		case '[':
			depth++
		case ']':
			if depth == 0 {
				close = j
			}
			depth--
		}
		if close >= 0 {
			break
		}
	}
	if close < 0 || close+1 >= len(s) || s[close+1] != '(' {
		return "", "", 0, false
	}
	ulimit := min(len(s), close+2+maxURL)
	end := strings.IndexByte(s[close+2:ulimit], ')')
	if end < 0 {
		return "", "", 0, false
	}
	href = strings.TrimSpace(s[close+2 : close+2+end])
	if !safeURL(href) {
		return "", "", 0, false
	}
	text = s[i+1 : close]
	if strings.TrimSpace(text) == "" {
		text = href
	}
	return text, href, close + 2 + end + 1, true
}

// autolink reads a bare http(s) URL at s[i].
func autolink(s string, i int) (string, int, bool) {
	rest := s[i:]
	lower := strings.ToLower(rest[:min(len(rest), 8)])
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return "", 0, false
	}
	end := i
	for end < len(s) && end-i < maxURL && !isSpace(s[end]) && !strings.ContainsRune("<>\"`", rune(s[end])) {
		end++
	}
	u := s[i:end]
	// Trailing punctuation belongs to the sentence, and a closing paren only
	// to the URL when it opened one.
	for len(u) > 0 {
		last := u[len(u)-1]
		if strings.IndexByte(".,:;!?'*_", last) >= 0 {
			u = u[:len(u)-1]
			continue
		}
		if last == ')' && strings.Count(u, "(") < strings.Count(u, ")") {
			u = u[:len(u)-1]
			continue
		}
		break
	}
	if !safeURL(u) {
		return "", 0, false
	}
	return u, i + len(u), true
}

func writeLink(b *strings.Builder, href, inner string) {
	b.WriteString(`<a href="`)
	b.WriteString(template.HTMLEscapeString(href))
	b.WriteString(`" rel="noopener nofollow" target="_blank">`)
	b.WriteString(inner)
	b.WriteString("</a>")
}

// safeURL accepts only absolute http and https URLs with a host and no
// whitespace or control characters.
func safeURL(u string) bool {
	if u == "" || len(u) > maxURL {
		return false
	}
	for i := 0; i < len(u); i++ {
		if u[i] <= ' ' || u[i] == 0x7f {
			return false
		}
	}
	lower := strings.ToLower(u)
	var rest string
	switch {
	case strings.HasPrefix(lower, "https://"):
		rest = u[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		rest = u[len("http://"):]
	default:
		return false
	}
	host := rest
	if k := strings.IndexAny(host, "/?#"); k >= 0 {
		host = host[:k]
	}
	if at := strings.LastIndexByte(host, '@'); at >= 0 {
		host = host[at+1:]
	}
	return host != "" && host[0] != ':'
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

func isPunct(c byte) bool { return strings.IndexByte("!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) >= 0 }

func isWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// isMentionPrefix mirrors package mention: a mention cannot follow these.
func isMentionPrefix(c byte) bool { return isWordByte(c) || c == '.' || c == '@' || c == '/' }

// isTableStart: lines[i] is a header row (it has a |) and lines[i+1] is a
// delimiter row with the same number of cells, at most maxTableCols.
func isTableStart(lines []string, i int) bool {
	if i+1 >= len(lines) || !strings.Contains(lines[i], "|") || !reTableSep.MatchString(lines[i+1]) {
		return false
	}
	n := len(tableCells(lines[i]))
	return n <= maxTableCols && n == len(tableCells(lines[i+1]))
}

// A short row is padded to the header's width, so without limits a small
// message could render to hundreds of megabytes. A wider table is shown as
// text; a table's rows after maxPaddedCells empty cells aren't padded.
const (
	maxTableCols   = 100
	maxPaddedCells = 5000
)

// tableCells splits a table row on | outside code spans; \| is a literal |.
func tableCells(line string) []string {
	t := strings.TrimSpace(line)
	t = strings.TrimPrefix(t, "|")
	if strings.HasSuffix(t, "|") && !strings.HasSuffix(t, "\\|") {
		t = t[:len(t)-1]
	}
	var cells []string
	var cur strings.Builder
	ticks := 0
	for j := 0; j < len(t); j++ {
		c := t[j]
		switch {
		case c == '\\' && j+1 < len(t) && t[j+1] == '|':
			cur.WriteByte('|')
			j++
		case c == '`':
			n := 1
			for j+n < len(t) && t[j+n] == '`' {
				n++
			}
			if ticks == 0 {
				ticks = n
			} else if ticks == n {
				ticks = 0
			}
			cur.WriteString(t[j : j+n])
			j += n - 1
		case c == '|' && ticks == 0:
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

// table renders a table starting at lines[i] and returns the index after it.
// Body rows run until a blank line or a line without a |; short rows are
// padded (up to maxPaddedCells in a message) and long ones cut to the
// header's width.
func (md *mdRenderer) table(b *strings.Builder, lines []string, i int) int {
	head := tableCells(lines[i])
	var align []string
	for _, d := range tableCells(lines[i+1]) {
		l, r := strings.HasPrefix(d, ":"), strings.HasSuffix(d, ":")
		switch {
		case l && r:
			align = append(align, "center")
		case r:
			align = append(align, "right")
		default:
			align = append(align, "")
		}
	}
	cell := func(tag, text string, k int) {
		b.WriteString("<" + tag)
		if align[k] != "" {
			b.WriteString(` style="text-align:` + align[k] + `"`)
		}
		b.WriteString(">")
		b.WriteString(md.inline(text, true))
		b.WriteString("</" + tag + ">")
	}
	b.WriteString(`<div class="md-table"><table><thead><tr>`)
	for k, h := range head {
		cell("th", h, k)
	}
	b.WriteString("</tr></thead><tbody>")
	i += 2
	for i < len(lines) && !blank(lines[i]) && strings.Contains(lines[i], "|") {
		row := tableCells(lines[i])
		b.WriteString("<tr>")
		for k := range head {
			v := ""
			if k < len(row) {
				v = row[k]
			} else if md.padded++; md.padded > maxPaddedCells {
				break
			}
			cell("td", v, k)
		}
		b.WriteString("</tr>")
		i++
	}
	b.WriteString("</tbody></table></div>\n")
	return i
}
