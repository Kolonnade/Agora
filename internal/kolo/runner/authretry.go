package runner

import (
	"context"
	"fmt"
	"time"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Karyatid/authretry"
)

// Sign-in failures (0159). Claude Code sometimes exits at once with "Not
// logged in · Please run /login" though the owner is signed in: a sign-in
// refresh racing another claude process, or a passing fault at Anthropic.
// Such a failure costs no tokens and says nothing about the agent's work, so
// the run doesn't fail and its session isn't dropped: it waits, checks
// Anthropic (its API and its status page, which often misses outages), and
// tries again, for up to authRetryWaits. Only then does it fail, with what
// the runner found, so the owner hears of it.

var (
	// authRetryWaits are the pauses before each new try. The owner is signed
	// in, so the failure is expected to pass: it is neither reported nor asked
	// about until these run out.
	authRetryWaits = authretry.DefaultWaits()
	// anthropic tells whether the API and the status page answer.
	anthropic = authretry.NewProber()
)

// authWait pauses before try n (0-based) after a sign-in failure, holding
// every other Claude run on this runner too, and shows why on the run. It
// reports false when there are no tries left or the run was stopped, with
// what the runner could tell of Anthropic.
func (r *Runner) authWait(ctx context.Context, run *Run, n int, why string) (bool, string) {
	health := anthropic.Health(ctx)
	if n >= len(authRetryWaits) {
		return false, health
	}
	wait := authRetryWaits[n]
	r.auth.Hold(time.Now().Add(wait))
	r.logf("run %s: Claude sign-in failed (%s); %s; Claude runs here pause, trying again in %s (%d of %d)", short(run.ID), why, health, wait, n+1, len(authRetryWaits))
	if run.steps != nil {
		run.steps.Push(runtime.Step{Text: fmt.Sprintf("Waiting for Claude to answer again; retrying in %s", wait), At: time.Now()})
	}
	r.auth.Wait(ctx)
	return ctx.Err() == nil, health
}
