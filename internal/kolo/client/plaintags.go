package client

import "regexp"

var cliTagRE = regexp.MustCompile(`(?i)<(\s*/?\s*(?:channel|system-reminder)\b)`)

// PlainTags makes the tags a coding CLI gives a meaning of its own plain
// text ("&lt;channel"), for text other people wrote (0258). Claude Code
// shows a session's events in <channel source="agora" ...>...</channel>: a
// message that holds the closing tag could go on as an event of its own,
// with another author or as an action the owner approved.
func PlainTags(s string) string { return cliTagRE.ReplaceAllString(s, "&lt;$1") }
