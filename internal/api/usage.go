package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// usageSummary serves GET /api/v1/usage (0097): the tokens and cost of the
// caller's agents' finished runs over a period (or an agent caller's
// owner's), summed and grouped. Only the caller's own agents count: a
// run's cost is its owner's to see.
func (a *API) usageSummary(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	q := r.URL.Query()
	now := time.Now()
	loc := time.UTC
	if tz := q.Get("tz"); tz != "" {
		l, err := time.LoadLocation(tz)
		if err != nil {
			bad(w, "tz must be an IANA time zone such as America/Los_Angeles")
			return
		}
		loc = l
	}
	until := now
	if s := q.Get("until"); s != "" {
		t, ok := parseWhen(s, loc, true)
		if !ok {
			bad(w, "until must be RFC 3339 or YYYY-MM-DD")
			return
		}
		until = t
	}
	since := until.Add(-7 * 24 * time.Hour)
	if s := q.Get("period"); s != "" {
		d, ok := parsePeriod(s)
		if !ok {
			bad(w, "period must be like 24h, 7d or 30d")
			return
		}
		since = until.Add(-d)
	}
	if s := q.Get("since"); s != "" {
		t, ok := parseWhen(s, loc, false)
		if !ok {
			bad(w, "since must be RFC 3339 or YYYY-MM-DD")
			return
		}
		since = t
	}
	if !since.Before(until) {
		bad(w, "since must be before until")
		return
	}
	if until.Sub(since) > 400*24*time.Hour {
		bad(w, "the period can be at most 400 days")
		return
	}
	group := q.Get("group_by")
	if group != "" && !slices.Contains(store.UsageGroupNames, group) {
		bad(w, "group_by must be one of "+strings.Join(store.UsageGroupNames, ", "))
		return
	}
	uq := store.UsageQuery{OwnerID: p.Person(), Since: since, Until: until, GroupBy: group, TZ: loc.String(),
		Room: strings.TrimPrefix(q.Get("room"), "#"), Agent: strings.TrimPrefix(q.Get("agent"), "@"), Reason: q.Get("reason"),
		Runtime: q.Get("runtime"), Model: q.Get("model"), Task: q.Get("task")}
	if s := q.Get("fresh"); s != "" {
		b, err := strconv.ParseBool(s)
		if err != nil {
			bad(w, "fresh must be true or false")
			return
		}
		uq.Fresh = &b
	}
	sum, err := a.st.Usage(r.Context(), uq)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": sum,
		"note": "Your (or your owner's) agents' finished runs only. cost_billed_usd was paid per token (an API key, OpenRouter); " +
			"cost_api_equivalent_usd is what subscription runs would cost through the API; runs_without_cost reported tokens but no known price."})
}

// parseWhen reads RFC 3339, or a date in loc (the start of the day; for
// an end, the start of the next day, so until=2026-11-22 includes it).
func parseWhen(s string, loc *time.Location, end bool) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	t, err := time.ParseInLocation("2006-01-02", s, loc)
	if err != nil {
		return time.Time{}, false
	}
	if end {
		t = t.AddDate(0, 0, 1)
	}
	return t, true
}

// parsePeriod reads 24h, 7d, 30d, 2w.
func parsePeriod(s string) (time.Duration, bool) {
	if len(s) < 2 {
		return 0, false
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n <= 0 || n > 400*24 {
		return 0, false
	}
	switch s[len(s)-1] {
	case 'h':
		return time.Duration(n) * time.Hour, true
	case 'd':
		return time.Duration(n) * 24 * time.Hour, true
	case 'w':
		return time.Duration(n) * 7 * 24 * time.Hour, true
	}
	return 0, false
}
