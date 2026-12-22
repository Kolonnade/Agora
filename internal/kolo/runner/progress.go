package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Agora/internal/mcp"
	"github.com/Kolonnade/Karyatid/guard"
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
	DefaultTimeout      = 3 * time.Hour
	DefaultQueueBudget  = 2 * time.Hour
	DefaultQueueTimeout = 6 * time.Hour
)

func (r *Runner) stall() time.Duration {
	if r.Stall > 0 {
		return r.Stall
	}
	return guard.DefaultStall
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

// progressCaller is the run's local MCP caller: a report_progress call
// that Agora took counts as progress at once.
type progressCaller struct {
	mcp.Caller
	live *guard.Liveness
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
		c.live.Report(in.Doing)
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
	c.live.Touch()
	c.run.steps.Push(runtime.Step{Text: fmt.Sprintf("Next task of the queue: %s (%s)", oneLine(truncate(res.Task.Title, 120)), shortTask(res.Task.ID)), At: time.Now()})
}
