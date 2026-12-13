package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Kolonnade/Agora/internal/mcp"
)

// Progress instead of a wall clock (0064). A run is stopped when nothing
// has happened for Stall: no report_progress call, and no event on the
// CLI's output stream (a tool call, a message, a thinking block). The
// budget is what the agent is told it has; reaching it stops nothing.
// Timeout stays as a high cost backstop.

// Defaults for kolo runner's --budget, --stall and --timeout, and for a
// coder's queue run (0175), --queue-budget and --queue-timeout: one run
// works the coder's whole queue of tasks, so it is told it has longer and
// its backstop is later. The stall window is the same for every run.
const (
	DefaultBudget       = time.Hour
	DefaultStall        = 15 * time.Minute
	DefaultTimeout      = 3 * time.Hour
	DefaultQueueBudget  = 2 * time.Hour
	DefaultQueueTimeout = 6 * time.Hour
)

// errStalled stops a run that made no progress for the stall window.
var errStalled = errors.New("stalled")

// liveness is when a run last showed progress, and its last report.
type liveness struct {
	mu    sync.Mutex
	last  time.Time
	doing string
	// reported is the server's progress_at last seen in a run heartbeat,
	// so a report made through the server's own MCP counts too.
	reported time.Time
}

func newLiveness() *liveness { return &liveness{last: time.Now()} }

// touch records progress now.
func (l *liveness) touch() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.last = time.Now()
	l.mu.Unlock()
}

// report records a report_progress call.
func (l *liveness) report(doing string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.last = time.Now()
	if d := strings.TrimSpace(doing); d != "" {
		l.doing = d
	}
	l.mu.Unlock()
}

// serverReport takes the run heartbeat's progress_at and doing: a report
// newer than the last one seen counts as progress.
func (l *liveness) serverReport(at time.Time, doing string) {
	if l == nil || at.IsZero() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !at.After(l.reported) {
		return
	}
	l.reported = at
	l.last = time.Now()
	if d := strings.TrimSpace(doing); d != "" {
		l.doing = d
	}
}

// since is how long ago the run last showed progress, and its last doing.
func (l *liveness) since() (time.Duration, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Since(l.last), l.doing
}

func (r *Runner) stall() time.Duration {
	if r.Stall > 0 {
		return r.Stall
	}
	return DefaultStall
}

// budgetFor is the agent's budget: BudgetFor by handle, else Budget.
func (r *Runner) budgetFor(handle string) time.Duration {
	if d, ok := r.BudgetFor[strings.ToLower(strings.TrimPrefix(handle, "@"))]; ok && d > 0 {
		return d
	}
	if r.Budget > 0 {
		return r.Budget
	}
	return DefaultBudget
}

// queueBudget is the time a coder's queue run is told it has (0175).
func (r *Runner) queueBudget() time.Duration {
	if r.QueueBudget > 0 {
		return r.QueueBudget
	}
	return DefaultQueueBudget
}

// timeoutFor is run's backstop: Timeout, or for a coder's queue run
// QueueTimeout when that is longer (0175).
func (r *Runner) timeoutFor(run *Run) time.Duration {
	if run != nil && run.queueRole() == RoleCoder {
		return r.LongestTimeout()
	}
	if r.Timeout > 0 {
		return r.Timeout
	}
	return DefaultTimeout
}

// LongestTimeout is the latest backstop any run has: Timeout, or a coder's
// queue run's QueueTimeout (0175). It is the default drain timeout.
func (r *Runner) LongestTimeout() time.Duration {
	t, q := r.Timeout, r.QueueTimeout
	if t <= 0 {
		t = DefaultTimeout
	}
	if q <= 0 {
		q = DefaultQueueTimeout
	}
	return max(t, q)
}

// stallError is why a stalled run was stopped: the notice its thread
// gets. It is errStalled.
type stallError struct{ msg string }

func (e stallError) Error() string        { return e.msg }
func (e stallError) Is(target error) bool { return target == errStalled }

func stalledError(stall time.Duration, doing string) error {
	msg := fmt.Sprintf("stopped: no progress for %s (no output from the CLI and no report_progress call)", roundDur(stall))
	if doing != "" {
		msg += "; last report: " + oneLine(truncate(doing, 200))
	}
	return stallError{msg}
}

// roundDur shows a duration without zero units: 15m, 1h, 1h30m, 300ms.
func roundDur(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// budgetWords is a budget in the prompt's words: "about 1 hour".
func budgetWords(d time.Duration) string {
	m := int(d.Round(time.Minute).Minutes())
	switch {
	case m <= 1:
		return "about 1 minute"
	case m < 60:
		return fmt.Sprintf("about %d minutes", m)
	case m%60 == 0 && m == 60:
		return "about 1 hour"
	case m%60 == 0:
		return fmt.Sprintf("about %d hours", m/60)
	case m%30 == 0:
		return fmt.Sprintf("about %.1f hours", float64(m)/60)
	}
	return fmt.Sprintf("about %d minutes", m)
}

// watchStall cancels the CLI (with errStalled) once l shows no progress
// for stall. It returns when ctx ends.
func watchStall(ctx context.Context, cancel context.CancelCauseFunc, l *liveness, stall time.Duration) {
	every := min(max(stall/4, 10*time.Millisecond), 15*time.Second)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if quiet, doing := l.since(); quiet >= stall {
				cancel(stalledError(stall, doing))
				return
			}
		}
	}
}

// streamSink is a CLI's stdout: every write is progress, and complete
// lines are kept (keep nil: all of them) up to n bytes. A line longer
// than n is dropped.
type streamSink struct {
	mu      sync.Mutex
	live    *liveness
	keep    func(line []byte) bool
	onLine  func(line []byte)
	out     bytes.Buffer
	n       int
	partial []byte
	skip    bool // dropping an over-long line until its newline
}

func newStreamSink(live *liveness, keep func([]byte) bool, n int) *streamSink {
	return &streamSink{live: live, keep: keep, n: n}
}

func (s *streamSink) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.live.touch()
	s.mu.Lock()
	defer s.mu.Unlock()
	rest := p
	for len(rest) > 0 {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			if !s.skip {
				s.partial = append(s.partial, rest...)
				if len(s.partial) > s.n {
					s.partial, s.skip = nil, true
				}
			}
			break
		}
		if !s.skip {
			s.partial = append(s.partial, rest[:i+1]...)
			s.line(s.partial)
		}
		s.partial, s.skip = s.partial[:0], false
		rest = rest[i+1:]
	}
	return len(p), nil
}

func (s *streamSink) line(l []byte) {
	trimmed := bytes.TrimSpace(l)
	if s.onLine != nil && len(trimmed) > 0 {
		s.onLine(trimmed)
	}
	if s.keep != nil && !s.keep(trimmed) {
		return
	}
	if s.out.Len()+len(l) > s.n {
		return
	}
	s.out.Write(l)
}

// Bytes is what was kept, with an unterminated last line.
func (s *streamSink) Bytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.partial) > 0 && !s.skip {
		s.line(s.partial)
		s.partial = nil
	}
	return s.out.Bytes()
}

// keepClaude keeps the lines of Claude Code's stream-json the runner
// reads: the result event (the reply, the session id and the usage) and
// the init event (how Claude Code is signed in, for the cost kind, 0097).
// Assistant, user and other system events, which repeat every tool
// result, only show progress.
// Anything that is not one JSON object per line (an older --output-format
// json, pretty-printed) is kept.
func keepClaude(l []byte) bool {
	if len(l) == 0 || l[0] != '{' {
		return len(l) > 0
	}
	var ev struct {
		Type    *string `json:"type"`
		Subtype string  `json:"subtype"`
	}
	if json.Unmarshal(l, &ev) != nil || ev.Type == nil {
		return true
	}
	return *ev.Type == "result" || (*ev.Type == "system" && ev.Subtype == "init")
}

// keepFor is the line filter for a runtime's stdout.
func keepFor(rt string) func([]byte) bool {
	if rt == Claude {
		return keepClaude
	}
	return nil
}

// progressCaller is the run's local MCP caller: a report_progress call
// that Agora took counts as progress at once.
type progressCaller struct {
	mcp.Caller
	live *liveness
	// run is told the tasks it claims (0175): a coder's run goes on to the
	// next task of its queue, and its steps and session follow it.
	run *Run
}

func (c progressCaller) Do(ctx context.Context, auth, method, path string, body io.Reader, header http.Header) (int, http.Header, []byte, error) {
	if c.run != nil && method == http.MethodPost && strings.HasPrefix(path, "/api/v1/tasks/") && strings.HasSuffix(path, "/claim") {
		status, h, out, err := c.Caller.Do(ctx, auth, method, path, body, header)
		if err == nil && status/100 == 2 {
			c.claimed(out)
		}
		return status, h, out, err
	}
	if method != http.MethodPost || !strings.HasSuffix(path, "/progress") || body == nil {
		return c.Caller.Do(ctx, auth, method, path, body, header)
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return 0, nil, nil, err
	}
	status, h, out, err := c.Caller.Do(ctx, auth, method, path, bytes.NewReader(b), header)
	if err == nil && status/100 == 2 {
		var in struct {
			Doing string `json:"doing"`
		}
		_ = json.Unmarshal(b, &in)
		c.live.report(in.Doing)
	}
	return status, h, out, err
}

// claimed records a task the run claimed (claim_task's answer): when it is
// not the run's own, the run has gone on to the next task of its queue
// (0175), which its steps say.
func (c progressCaller) claimed(out []byte) {
	var res struct {
		Task struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"task"`
	}
	if json.Unmarshal(out, &res) != nil || res.Task.ID == "" || res.Task.ID == c.run.currentTask() {
		return
	}
	c.run.tookTask(res.Task.ID, res.Task.Title)
	c.live.touch()
	c.run.steps.Push(Step{Text: fmt.Sprintf("Next task of the queue: %s (%s)", oneLine(truncate(res.Task.Title, 120)), shortTask(res.Task.ID)), At: time.Now()})
}
