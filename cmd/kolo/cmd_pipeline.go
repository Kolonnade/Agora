package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/runner"
	"github.com/Kolonnade/Karyatid/confine"
)

const helpPipeline = `usage: kolo pipeline check [--profile name] [--ref REF] [--json] <checkout>

check runs the checkout's approved verify script once, exactly as a
pipeline build job of kolo runner --pipeline would: the commit (REF,
default HEAD) checked out in a throwaway worktree under the runner's
directory, the script run from a private copy of the approved bytes,
inside the outer sandbox with the same proxy allow list, environment
(AGORA_REPO, AGORA_PIPELINE=1, CI=1, TMPDIR) and timeout, using the
profile's saved runner settings (kolo config set --runner-...). Only
committed work is built, as in a build. It reports whether it passed, how
long it took and the lines that say what failed, and exits 1 when it did
not pass.

It fails at once, running nothing, when the script is not approved or
changed since it was: approving is your decision (kolo broker allow
<checkout>), since the script runs as you. It needs no server.
`

func cmdPipeline(a *app, args []string) error {
	if len(args) == 0 || args[0] != "check" {
		return usagef("pipeline needs check")
	}
	f := newFlags("pipeline check")
	ref := f.String("ref", "HEAD", "the commit to build")
	asJSON := f.Bool("json", false, "print JSON")
	pos, err := f.parse(args[1:])
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usagef("pipeline check needs one checkout")
	}
	r, err := verifyRunner(a, f)
	if err != nil {
		return err
	}
	res, err := r.CheckVerify(a.ctx, pos[0], *ref)
	if *asJSON && res != nil {
		out := map[string]any{"check": res}
		if err != nil {
			out["error"] = err.Error()
			out["approved"] = !errors.Is(err, runner.ErrNotApproved)
		} else {
			out["approved"] = true
		}
		b, _ := json.Marshal(out)
		if perr := a.printJSON(b); perr != nil {
			return perr
		}
		if err != nil {
			return err
		}
		if !res.Passed {
			return errors.New("verify failed")
		}
		return nil
	}
	if err != nil {
		return err
	}
	sandbox := res.Sandbox
	if sandbox == "" {
		sandbox = "no outer sandbox"
	}
	verdict := "passed"
	if !res.Passed {
		verdict = "FAILED"
	}
	a.printf("verify %s in %s on %s (%s, %s)\n", verdict, res.Duration, shortID(res.Commit), res.Checkout, sandbox)
	if !res.Passed {
		a.printf("\nWhat failed:\n")
		for _, l := range res.Failures {
			a.printf("  %s\n", l)
		}
		a.printf("\nOutput (tail):\n%s\n", tailLines(res.Output, 40))
		return errors.New("verify failed")
	}
	return nil
}

// verifyRunner is a runner set up as kolo runner --pipeline would be for
// its verify step: the profile's saved settings, the outer sandbox,
// approvals file, directory and timeout. It starts nothing.
func verifyRunner(a *app, f *flags) (*runner.Runner, error) {
	rf, o := newRunnerFlags()
	saved := savedRunner(a, f)
	if saved != nil {
		if err := applySaved(rf, saved.Flags); err != nil {
			return nil, err
		}
	}
	if err := o.check(); err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	approvals, err := brokerApprovalsPath(a)
	if err != nil {
		return nil, err
	}
	var deny []string
	if saved != nil {
		deny = append(deny, saved.WorkspaceDeny...)
	}
	deny = append(deny, o.wsDeny...)
	expand := func(ps []string) []string {
		var out []string
		for _, p := range ps {
			out = append(out, confine.ExpandHome(p, home))
		}
		return out
	}
	r := &runner.Runner{Dir: orDefaultDir(*o.dir), Home: home, AllowHosts: o.allowHosts, WorkspaceDeny: deny,
		SandboxRead: expand(o.sbRead), SandboxWrite: expand(o.sbWrite),
		Pipeline: true, PipelineApprovals: approvals, Logf: func(string, ...any) {}}
	if *o.outer {
		mech, err := confine.OuterSandbox(a.ctx)
		if err != nil {
			return nil, fmt.Errorf("the outer sandbox is unavailable: %v; a pipeline build would not run either", err)
		}
		r.Outer = mech
	}
	if *o.verifyTimeout != "" {
		d, err := time.ParseDuration(*o.verifyTimeout)
		if err != nil || d <= 0 {
			return nil, usagef("--verify-timeout %q: a duration such as 10m", *o.verifyTimeout)
		}
		r.VerifyTimeout = d
	}
	return r, nil
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
