package issuesync

import (
	"context"
	"time"
)

// Watcher runs a Syncer on its own (0051): kolo daemon (or kolo task issues
// --watch) keeps a team's tasks in step with a checkout's issues/ folder,
// so an issue filed (and pushed, with Fetch and a ref like origin/main)
// gets its task within a minute or two, and a merge that resolves an issue
// is noticed on the next pass.
//
// Each pass, every Every, fetches if asked, then syncs when issues/ changed
// since the last good sync (its Fingerprint), or when Full has passed
// since then anyway, so edits made only on the tasks are still noticed.
type Watcher struct {
	Syncer *Syncer
	// Every is how often it looks (default DefaultEvery); Full how often it
	// syncs even when issues/ did not change (default DefaultFull).
	Every, Full time.Duration
	// Fetch runs git fetch origin before each pass, so a ref such as
	// origin/main shows what was pushed.
	Fetch bool
	Logf  func(format string, args ...any)
	// Now is the clock (tests); nil is time.Now.
	Now func() time.Time

	last     string
	lastSync time.Time
	noted    map[string]bool // notes logged by the last sync, not logged again
}

// DefaultEvery and DefaultFull are a watcher's intervals.
const (
	DefaultEvery = time.Minute
	DefaultFull  = 15 * time.Minute
)

func (w *Watcher) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
	}
}

func (w *Watcher) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Run passes until ctx ends. Errors are logged and tried again on the
// next pass; it returns nil when ctx ends.
func (w *Watcher) Run(ctx context.Context) error {
	every := w.Every
	if every <= 0 {
		every = DefaultEvery
	}
	what := w.Syncer.Repo + "/issues"
	if w.Syncer.Ref != "" {
		what += " at " + w.Syncer.Ref
	}
	w.logf("issue sync: team %s with %s, every %s", w.Syncer.Team, what, every)
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if _, _, err := w.Pass(ctx); err != nil && ctx.Err() == nil {
			w.logf("issue sync (team %s): %v", w.Syncer.Team, err)
		}
		t.Reset(every)
	}
}

// Pass is one pass: it reports whether it synced, and what the sync did.
func (w *Watcher) Pass(ctx context.Context) (bool, Report, error) {
	if w.Fetch {
		if _, err := Git(ctx, w.Syncer.Repo, "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "origin"); err != nil {
			// The last fetched state is still worth syncing.
			w.logf("issue sync (team %s): %v", w.Syncer.Team, err)
		}
	}
	fp, err := w.Syncer.Fingerprint(ctx)
	if err != nil {
		return false, Report{}, err
	}
	full := w.Full
	if full <= 0 {
		full = DefaultFull
	}
	now := w.now()
	if fp == w.last && now.Sub(w.lastSync) < full {
		return false, Report{}, nil
	}
	rep, err := w.Syncer.Sync(ctx)
	if err != nil {
		return true, rep, err
	}
	w.last, w.lastSync = fp, now
	if rep.Created > 0 || rep.Updated > 0 {
		w.logf("issue sync (team %s): %d created, %d updated, %d unchanged", w.Syncer.Team, rep.Created, rep.Updated, rep.Unchanged)
	}
	noted := map[string]bool{}
	for _, n := range rep.Notes {
		if !w.noted[n] {
			w.logf("issue sync (team %s): %s", w.Syncer.Team, n)
		}
		noted[n] = true
	}
	w.noted = noted
	return true, rep, nil
}
