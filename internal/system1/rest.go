package system1

import (
	"context"

	"github.com/Kolonnade/Agora/internal/store"
)

// RestTick applies the resting rule (0154) to tasks with no run: a task
// whose wake was lost, or whose runner restarted, is woken again (or set
// blocked) within a tick. It replaces the dispatch check (0142, 0155):
// the lead is woken by status changes instead. Fixed rules, no model.
func (s *Lulls) RestTick(ctx context.Context) ([]store.RestResult, error) {
	rs, err := s.Store.RestSweep(ctx)
	for _, r := range rs {
		if r.Outcome == store.RestWoken || r.Outcome == store.RestBlocked {
			s.log().Info("resting rule", "task", r.TaskID, "outcome", r.Outcome, "woken", len(r.Wakes))
		}
	}
	return rs, err
}
