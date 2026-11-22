// Package issuesync keeps a team's tasks in step with a repository's
// issues/ folder (issues/NNNN.md, the Issues skill's format), one task per
// issue (0018). The issue file is the source of truth for the title and
// the body; the task for the status, the assignee and the claim. The sync
// creates a task for each new open issue, carries title and body edits
// from the file to the task, and carries status edits made in the file
// (someone set it wontfix, closed or open again) to the task. Status flows
// back into the file only through the pipeline's merge commit, which marks
// the issue resolved with the commit hash (kolo runner, pipeline.go).
package issuesync

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// Issue is one issues/NNNN.md file.
type Issue struct {
	Number string
	Title  string
	// Status is the file's status value: open, in-progress, resolved,
	// closed or wontfix.
	Status string
	// Body is everything after the metadata table.
	Body string
}

var (
	titleRE  = regexp.MustCompile(`^#\s+([0-9]{1,6})\s+[—–-]\s+(.+?)\s*$`)
	fieldRE  = regexp.MustCompile(`^\|\s*\*\*([A-Za-z ]+)\*\*\s*\|\s*(.*?)\s*\|\s*$`)
	numberRE = regexp.MustCompile(`^([0-9]{1,6})\.md$`)
)

// NumberOf is the issue number of a file name (0018.md → 0018), or "".
func NumberOf(name string) string {
	m := numberRE.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	return m[1]
}

// Parse reads an issue file.
func Parse(number string, b []byte) (Issue, error) {
	is := Issue{Number: number}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	inTable, tableEnd := false, -1
	for i, l := range lines {
		if is.Title == "" {
			if m := titleRE.FindStringSubmatch(l); m != nil {
				is.Title = m[2]
				continue
			}
		}
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "|") {
			inTable = true
			if m := fieldRE.FindStringSubmatch(t); m != nil && strings.EqualFold(m[1], "Status") {
				is.Status = strings.ToLower(strings.Trim(m[2], "` "))
			}
			continue
		}
		if inTable {
			tableEnd = i
			break
		}
	}
	if is.Title == "" {
		return is, fmt.Errorf("issue %s has no \"# %s — Title\" heading", number, number)
	}
	if is.Status == "" {
		return is, fmt.Errorf("issue %s has no **Status** row", number)
	}
	if tableEnd >= 0 {
		is.Body = strings.TrimSpace(strings.Join(lines[tableEnd:], "\n"))
	}
	return is, nil
}

// Active reports whether an issue status still needs work.
func Active(status string) bool { return status == "open" || status == "in-progress" }

// SetFields sets rows of the issue's metadata table: an existing row
// (matched by its bold name) gets the new value, a missing one is added at
// the end of the table, in the order given. Everything else is kept byte
// for byte.
func SetFields(b []byte, fields [][2]string) ([]byte, error) {
	lines := strings.Split(string(b), "\n")
	start, end := -1, -1
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "|") {
			if start < 0 {
				start = i
			}
			end = i
		} else if start >= 0 {
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("no metadata table")
	}
	var add []string
	for _, f := range fields {
		found := false
		for i := start; i <= end; i++ {
			if m := fieldRE.FindStringSubmatch(strings.TrimSpace(lines[i])); m != nil && strings.EqualFold(m[1], f[0]) {
				lines[i] = "| **" + m[1] + "** | " + f[1] + " |"
				found = true
			}
		}
		if !found {
			add = append(add, "| **"+f[0]+"** | "+f[1]+" |")
		}
	}
	out := append(append(append([]string{}, lines[:end+1]...), add...), lines[end+1:]...)
	return []byte(strings.Join(out, "\n")), nil
}

// Resolve marks an issue file resolved on date with commit, as the Issues
// skill's resolve step does (never closed: people close issues).
func Resolve(b []byte, date, commit string) ([]byte, error) {
	if bytes.Contains(b, []byte("\r\n")) {
		b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	}
	return SetFields(b, [][2]string{{"Status", "resolved"}, {"Closed", date}, {"Commit", commit}})
}
