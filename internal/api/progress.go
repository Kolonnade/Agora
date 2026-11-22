package api

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Kolonnade/Agora/internal/store"
)

// report_progress (0064): a hosted agent reports what it is doing and a
// rough ETA about every 5 minutes, with its run token. The answer says
// how much of the run's budget is left and, near or past it, asks the
// agent to wrap up. Nothing here stops a run.

// DefaultRunBudget is the budget assumed when the runner has not said
// (a kolo from before 0064).
const DefaultRunBudget = time.Hour

// ProgressEvery is how often agents are asked to report.
const ProgressEvery = 5 * time.Minute

// wrapUpBefore is how close to its budget a run is asked to wrap up.
const wrapUpBefore = 10 * time.Minute

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (a *API) reportProgress(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if !p.IsKey() || !p.IsAgent() {
		writeErr(w, http.StatusForbidden, "run_token_only", "report_progress takes a hosted agent's run token, while its run is running")
		return
	}
	var in struct {
		Doing      string `json:"doing"`
		ETAMinutes *int   `json:"eta_minutes"`
		Percent    *int   `json:"percent"`
		TaskID     string `json:"task_id"`
	}
	if !decode(w, r, &in) {
		return
	}
	doing := strings.Join(strings.Fields(in.Doing), " ")
	if doing == "" {
		bad(w, "doing is required: one short line on what you are doing now")
		return
	}
	if utf8.RuneCountInString(doing) > 200 {
		doing = string([]rune(doing)[:199]) + "…"
	}
	if in.ETAMinutes == nil || *in.ETAMinutes < 0 || *in.ETAMinutes > 600 {
		bad(w, "eta_minutes is required: a rough estimate of the minutes left in this run, 0 to 600")
		return
	}
	if in.Percent != nil && (*in.Percent < 0 || *in.Percent > 100) {
		bad(w, "percent must be 0 to 100")
		return
	}
	task := strings.TrimSpace(in.TaskID)
	if task != "" && !uuidRE.MatchString(task) {
		bad(w, "task_id must be a task's id")
		return
	}
	res, err := a.st.ReportRunProgress(r.Context(), p.KeyID, r.PathValue("id"), store.ProgressReport{
		Doing: doing, ETAMinutes: *in.ETAMinutes, Percent: in.Percent, TaskID: task})
	if errors.Is(err, store.ErrNotRunToken) {
		writeErr(w, http.StatusForbidden, "run_token_only", "report_progress takes this run's own token, while the run is running")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, progressAnswer(res, time.Now()))
}

// progressAnswer is report_progress's answer: an acknowledgement, when to
// report next, the budget left and, near or past it, a reminder to wrap
// up.
func progressAnswer(res store.ProgressResult, now time.Time) map[string]any {
	budget := time.Duration(res.BudgetSeconds) * time.Second
	if budget <= 0 {
		budget = DefaultRunBudget
	}
	elapsed := now.Sub(res.StartedAt)
	left := budget - elapsed
	mins := func(d time.Duration) int { return int((d + 30*time.Second) / time.Minute) }
	out := map[string]any{
		"ok":                     true,
		"run_id":                 res.RunID,
		"next_report_in_minutes": int(ProgressEvery / time.Minute),
		"budget_minutes":         mins(budget),
		"elapsed_minutes":        mins(elapsed),
		"minutes_left":           max(0, mins(left)),
	}
	if res.TaskID != nil {
		out["task_id"] = *res.TaskID
	}
	note := "Noted. Next report in about 5 minutes."
	switch {
	case left > wrapUpBefore:
		note += fmt.Sprintf(" About %d minutes left in this run's budget.", mins(left))
	case left > 0:
		note += fmt.Sprintf(" About %d minutes left in this run's budget.", max(1, mins(left)))
		out["reminder"] = "Your budget is nearly used: start wrapping up. Commit your work, keep the task's status note current, " +
			"and give your next step (next in update_task, or a last line \"Next: …\"); continue keeps going in a new run."
	case -left < OverBudgetWrapUp:
		out["over_budget_minutes"] = mins(-left)
		note += " Your budget is used up."
		out["reminder"] = "Your budget is used up: wrap up. Finish the current step, commit, keep the status note current " +
			"and give your next step (continue to keep going). You are not stopped while you keep reporting progress."
	default:
		out["over_budget_minutes"] = mins(-left)
		note += fmt.Sprintf(" You are %d minutes past your budget.", mins(-left))
		out["reminder"] = "You are well past your budget: wrap up now. Commit what you have, set the task's status note, " +
			"and end this run with your next step (continue to keep going: a new run picks up from your status note)."
	}
	out["note"] = note
	return out
}

// OverBudgetWrapUp is how far past its budget a run is told to wrap up
// now, not soon. It still runs while it reports progress.
const OverBudgetWrapUp = 15 * time.Minute
