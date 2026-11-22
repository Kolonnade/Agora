package store

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// TaskQuery is the quick task filter of the Tasks tab, ?q= on the task
// list and list_tasks' query (0044). It looks only at a task's title and
// id, never its body, thread or status note; full search is /api/v1/search.
//
// Every word of the query must match, in any order:
//   - a word of letters (or letters and digits) matches a case-insensitive
//     substring of the title, punctuation and extra spaces ignored;
//   - a number (#0024, 0024, 24) matches a task whose title names that
//     issue (#0024, or "0024 —" as in tasks made from issues/NNNN.md
//     files), or a title word that is exactly that number; it does not
//     match 0124 or 2400;
//   - a word of at least 4 characters (6 if it is all digits, as shorter
//     numbers are issue numbers) that begins the task's id matches it, so
//     the short id shown on a task finds it.
//
// web/static/js/agora.js (taskFilter) applies the same rules as you type.
type TaskQuery struct {
	words []string // raw words, lower case
}

// ParseTaskQuery reads a query; an empty or blank one matches every task.
func ParseTaskQuery(q string) TaskQuery {
	return TaskQuery{words: strings.Fields(strings.ToLower(q))}
}

// Empty says whether the query matches every task.
func (q TaskQuery) Empty() bool { return len(q.words) == 0 }

// Match says whether a task with this id and title matches the query.
func (q TaskQuery) Match(id, title string) bool {
	if q.Empty() {
		return true
	}
	id = strings.ToLower(id)
	norm := TaskTitleWords(title)
	tokens := strings.Fields(norm)
	issues := TaskIssueNumbers(title)
	for _, w := range q.words {
		if idPrefix(w, id) {
			continue
		}
		parts := strings.Fields(normalizeTitle(w))
		if len(parts) == 0 {
			continue // only punctuation: ignored
		}
		for _, p := range parts {
			if !matchPart(p, norm, tokens, issues) {
				return false
			}
		}
	}
	return true
}

func idPrefix(w, id string) bool {
	w = strings.TrimLeft(w, "#")
	if len(w) < 4 || !strings.HasPrefix(id, w) {
		return false
	}
	return !allDigits(w) || len(w) >= 6
}

func matchPart(p, norm string, tokens []string, issues []int) bool {
	if !allDigits(p) {
		return strings.Contains(norm, p)
	}
	for _, t := range tokens {
		if t == p {
			return true
		}
	}
	if n, err := strconv.Atoi(p); err == nil {
		for _, i := range issues {
			if i == n {
				return true
			}
		}
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// normalizeTitle lower-cases s and turns every run of characters that are
// not letters or digits into one space.
func normalizeTitle(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		} else {
			space = true
		}
	}
	return b.String()
}

// TaskTitleWords is a title as the filter compares it: lower case, words
// separated by single spaces, punctuation dropped.
func TaskTitleWords(title string) string { return normalizeTitle(title) }

// issueRef finds issue numbers in a title: #0024 anywhere, or a number
// followed by a dash ("0024 — Title", "0024 - Title", "0024: Title") at
// the start or after a space.
var issueRef = regexp.MustCompile(`#(\d{1,6})\b|(?:^|\s)(\d{1,6})\s*(?:[—–:]|-\s)`)

// TaskIssueNumbers are the issue numbers a title names (0013's task files
// from issues/NNNN.md use "#NNNN" or "NNNN — Title").
func TaskIssueNumbers(title string) []int {
	var out []int
	for _, m := range issueRef.FindAllStringSubmatch(title, -1) {
		s := m[1]
		if s == "" {
			s = m[2]
		}
		if n, err := strconv.Atoi(s); err == nil {
			out = append(out, n)
		}
	}
	return out
}
