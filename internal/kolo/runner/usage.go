package runner

import (
	"strings"
)

// Run usage (0097): what a run cost and what explains it. The runner reads
// tokens and cost from the CLI's own output when the run finishes, and
// sends them with the run's finish to Agora, with how the session and the
// prompt looked. Nothing here is a secret: no key, no prompt text.
// Karyatid's usage package reads and counts them (its package comment says
// how tokens are normalized across runtimes).

// Why else a run started a fresh session (usage.Usage.FreshReason), on top
// of the library's reasons.
const (
	// FreshUntrusted: the queue or review session holds third-party
	// content (0166) and this run is for another task (0175).
	FreshUntrusted = "untrusted_new_task"
	// FreshLeadWake: a lead's queue wake, which always starts fresh with
	// the board (0177).
	FreshLeadWake = "lead_wake"
	// FreshOpenCode: the session is another major version's of OpenCode,
	// which this one doesn't have (0215).
	FreshOpenCode = "opencode_upgraded"
)

// PromptParts sizes the parts of the prompt kolo built for a run, in
// characters (context_messages is a count), so the usage can show what a
// run's input was made of (0097). It renders the parts again on their own;
// the prompt itself is not sent anywhere.
func PromptParts(r *Run, lastSeq int64, p Prompt) map[string]int {
	out := map[string]int{"system": len(p.System), "user": len(p.User)}
	size := func(f func(*strings.Builder)) int {
		var b strings.Builder
		f(&b)
		return b.Len()
	}
	out["instructions"] = len(strings.TrimSpace(r.Agent.Instructions))
	out["team_instruction"] = size(func(b *strings.Builder) { writeTeamInstruction(b, r.TeamInstruction) })
	out["task"] = size(func(b *strings.Builder) { writeTask(b, r) })
	out["pins"] = size(func(b *strings.Builder) { writePins(b, r.Pins) })
	out["tasks"] = size(func(b *strings.Builder) { writeTasks(b, r.Tasks) })
	out["trigger"] = size(func(b *strings.Builder) { writeMessage(b, r.Trigger) })
	n, chars := 0, 0
	for _, m := range r.Context {
		if m.ID == r.Trigger.ID || (r.Trigger.Seq > 0 && m.Seq > r.Trigger.Seq) || r.alreadySeen(m, lastSeq) {
			continue
		}
		n++
		chars += size(func(b *strings.Builder) { writeMessage(b, m) })
	}
	out["context_messages"], out["context_chars"] = n, chars
	for k, v := range out {
		if v == 0 && k != "context_messages" {
			delete(out, k)
		}
	}
	return out
}
