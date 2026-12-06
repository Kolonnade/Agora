package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Sign-in failures (0159). Claude Code sometimes exits at once with "Not
// logged in · Please run /login" though the owner is signed in: a sign-in
// refresh racing another claude process, or a passing fault at Anthropic.
// Such a failure costs no tokens and says nothing about the agent's work, so
// the run doesn't fail and its session isn't dropped: it waits, checks
// Anthropic (its API and its status page, which often misses outages), and
// tries again, for up to AuthRetryWaits. Only then does it fail, with what
// the runner found, so the owner hears of it.

// AuthRetryWaits are the pauses before each new try after a sign-in
// failure: about 15 minutes in all. The owner is signed in, so the failure
// is expected to pass: it is neither reported nor asked about until these
// run out.
var AuthRetryWaits = []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

// ClaudeStatusURL is Anthropic's public status page (Statuspage JSON). It
// often lags or misses an outage, so the runner also probes the API itself
// (AnthropicProbeURL): an answer without a key (401) means it is up; a
// server error or no answer means it is down or unreachable from here.
var (
	ClaudeStatusURL   = "https://status.claude.com/api/v2/status.json"
	AnthropicProbeURL = "https://api.anthropic.com/v1/models"
)

// authGate pauses every Claude run on this runner while Claude sign-in is
// failing (0159): the first run to fail sets it, the others wait instead of
// failing the same way, and the first try that works clears it.
type authGate struct {
	mu    sync.Mutex
	until time.Time
}

func (g *authGate) hold(until time.Time) {
	g.mu.Lock()
	if until.After(g.until) {
		g.until = until
	}
	g.mu.Unlock()
}

// closedFor is how long the gate stays closed from now (0 when open).
func (g *authGate) closedFor() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	if d := time.Until(g.until); d > 0 {
		return d
	}
	return 0
}

func (g *authGate) clear() {
	g.mu.Lock()
	g.until = time.Time{}
	g.mu.Unlock()
}

// wait blocks until the gate is open or ctx ends; it reports how long it
// waited.
func (g *authGate) wait(ctx context.Context) time.Duration {
	start := time.Now()
	for {
		g.mu.Lock()
		d := time.Until(g.until)
		g.mu.Unlock()
		if d <= 0 {
			return time.Since(start)
		}
		t := time.NewTimer(d)
		select {
		case <-ctx.Done():
			t.Stop()
			return time.Since(start)
		case <-t.C:
		}
	}
}

// authFailure reports whether a CLI's error text is a sign-in failure.
func authFailure(rt, text string) bool {
	if rt != Claude {
		return false
	}
	t := strings.ToLower(text)
	for _, s := range []string{"not logged in", "please run /login", "oauth token has expired", "invalid api key", "authentication_error", "oauth token revoked"} {
		if strings.Contains(t, s) {
			return true
		}
	}
	return false
}

// claudeHealth is what this runner can tell of Anthropic right now: its
// own probe of the API and the status page's line.
func claudeHealth(ctx context.Context) string {
	return "API " + anthropicProbe(ctx) + "; status page: " + claudeStatus(ctx)
}

// anthropicProbe asks the API for its models without a key: "up" when it
// answers (401 is the expected answer), else what went wrong.
func anthropicProbe(ctx context.Context) string {
	if AnthropicProbeURL == "" {
		return "not checked"
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, AnthropicProbeURL, nil)
	if err != nil {
		return "probe: " + err.Error()
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "unreachable"
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 500 || resp.StatusCode == 429:
		return fmt.Sprintf("failing (%d)", resp.StatusCode)
	default:
		return "up"
	}
}

// claudeStatus is the status page's line, such as "All Systems
// Operational" or "Partial System Outage (minor)", or why it couldn't be
// read.
func claudeStatus(ctx context.Context) string {
	if ClaudeStatusURL == "" {
		return "not checked"
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ClaudeStatusURL, nil)
	if err != nil {
		return "status page: " + err.Error()
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "status page unreachable"
	}
	defer resp.Body.Close()
	var s struct {
		Status struct {
			Indicator   string `json:"indicator"`
			Description string `json:"description"`
		} `json:"status"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&s) != nil || s.Status.Description == "" {
		return fmt.Sprintf("status page answered %d", resp.StatusCode)
	}
	if s.Status.Indicator != "" && s.Status.Indicator != "none" {
		return fmt.Sprintf("%s (%s)", s.Status.Description, s.Status.Indicator)
	}
	return s.Status.Description
}

// authWait pauses before try n (0-based) after a sign-in failure, holding
// every other Claude run on this runner too, and shows why on the run. It
// reports false when there are no tries left or the run was stopped, with
// what the runner could tell of Anthropic.
func (r *Runner) authWait(ctx context.Context, run *Run, n int, why string) (bool, string) {
	health := claudeHealth(ctx)
	if n >= len(AuthRetryWaits) {
		return false, health
	}
	wait := AuthRetryWaits[n]
	r.auth.hold(time.Now().Add(wait))
	r.logf("run %s: Claude sign-in failed (%s); %s; Claude runs here pause, trying again in %s (%d of %d)", short(run.ID), why, health, wait, n+1, len(AuthRetryWaits))
	if run.steps != nil {
		run.steps.Push(Step{Text: fmt.Sprintf("Waiting for Claude to answer again; retrying in %s", wait), At: time.Now()})
	}
	r.auth.wait(ctx)
	return ctx.Err() == nil, health
}

func totalWait(ws []time.Duration) time.Duration {
	var t time.Duration
	for _, w := range ws {
		t += w
	}
	return t
}
