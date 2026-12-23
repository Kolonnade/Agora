package web

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Kolonnade/Agora/internal/store"
)

// Run usage (0097): what an agent's run cost, shown to the agent's owner
// only: on the reply it posted, on Agents → Activity, and as totals for a
// period on the activity page and in a room's settings.

// usageView is a run's usage on a reply or an activity row.
type usageView struct {
	// Label is "≈ $0.0046 · 34k tokens" (with "API-equivalent" for a
	// subscription's run); Title the details on hover.
	Label, Title string
	Kind         string // billed, api_equivalent, unknown
}

// money is a cost in dollars, with enough digits to tell small runs apart:
// $12.34, $0.42, $0.0046.
func money(f float64) string {
	switch {
	case f >= 1:
		return "$" + strconv.FormatFloat(f, 'f', 2, 64)
	case f >= 0.01:
		return "$" + strconv.FormatFloat(f, 'f', 3, 64)
	case f == 0:
		return "$0"
	}
	// Two significant digits.
	d := int(math.Ceil(-math.Log10(f))) + 1
	return "$" + strconv.FormatFloat(f, 'f', d, 64)
}

// kTokens is a token count in short: 950, 12k, 1.2M.
func kTokens(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 10_000:
		return strings.TrimSuffix(strconv.FormatFloat(float64(n)/1000, 'f', 1, 64), ".0") + "k"
	case n < 1_000_000:
		return strconv.FormatInt((n+500)/1000, 10) + "k"
	}
	return strings.TrimSuffix(strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64), ".0") + "M"
}

// commas is n with thousands separators.
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := pre; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// costKindText says what a cost kind means.
var costKindText = map[string]string{
	store.CostBilled:        "billed: paid per token (an API key or OpenRouter)",
	store.CostAPIEquivalent: "API-equivalent: a subscription run; what these tokens would cost through the API",
	store.CostUnknown:       "no known price for this model: tokens only",
}

var freshText = map[string]string{
	"no_session": "no saved session", "instructions_changed": "instructions or rules changed", "profile_switched": "profile switched",
	"session_full": "the saved session was full", "resume_failed": "resuming failed",
	"untrusted_new_task": "a new task, and the queue's session held third-party content",
	"opencode_upgraded":  "OpenCode was upgraded, and the new version doesn't have the old one's sessions",
	"lead_wake":          "a lead's wake: always fresh, with the team's board",
}

func usageViewOf(u *store.RunUsage) *usageView {
	if u == nil {
		return nil
	}
	v := &usageView{Kind: u.CostKind}
	tokens := kTokens(u.Tokens) + " tokens"
	switch {
	case u.CostUSD != nil && u.CostKind == store.CostAPIEquivalent:
		v.Label = "≈ " + money(*u.CostUSD) + " API-equivalent · " + tokens
	case u.CostUSD != nil:
		v.Label = "≈ " + money(*u.CostUSD) + " · " + tokens
	default:
		v.Label = tokens
	}
	var t []string
	if u.Model != "" {
		t = append(t, u.Model+" ("+u.Runtime+")")
	}
	t = append(t, fmt.Sprintf("input %s · output %s", commas(u.InputTokens), commas(u.OutputTokens)))
	if u.ReasoningTokens > 0 {
		t[len(t)-1] += " (reasoning " + commas(u.ReasoningTokens) + ")"
	}
	if u.CacheReadTokens > 0 || u.CacheWriteTokens > 0 {
		t = append(t, fmt.Sprintf("cache read %s · cache write %s (%d%% of input from the cache)", commas(u.CacheReadTokens), commas(u.CacheWriteTokens),
			int(math.Round(u.CacheHitRate()*100))))
	}
	if s := costKindText[u.CostKind]; s != "" {
		t = append(t, s)
	}
	var run []string
	if u.Fresh != nil && *u.Fresh {
		s := "fresh session"
		if why := freshText[u.FreshReason]; why != "" {
			s += " (" + why + ")"
		}
		run = append(run, s)
	} else if u.Fresh != nil {
		run = append(run, fmt.Sprintf("resumed a session of %s", plural(int64(u.SessionTurns), "turn", "turns")))
	}
	if u.Turns > 0 {
		run = append(run, plural(int64(u.Turns), "model turn", "model turns"))
	}
	if u.ToolCall > 0 {
		run = append(run, plural(int64(u.ToolCall), "tool call", "tool calls"))
	}
	if u.PromptChars > 0 {
		run = append(run, "prompt "+kTokens(u.PromptChars)+" characters")
	}
	if u.DurationMS > 0 {
		run = append(run, span(time.Duration(u.DurationMS)*time.Millisecond))
	}
	if len(run) > 0 {
		t = append(t, strings.Join(run, " · "))
	}
	v.Title = strings.Join(t, "\n")
	return v
}

// loadUsage fetches, for the viewer, the usage of the runs that posted ms
// (their own agents' replies only).
func (b *msgBuilder) loadUsage(ms ...store.Message) {
	var ids []string
	for _, m := range ms {
		if m.Author.Kind == "agent" {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	us, err := b.u.st.ReplyUsage(b.ctx, b.v.M.ID, ids)
	if err != nil {
		return
	}
	if b.usage == nil {
		b.usage = map[string]*store.RunUsage{}
	}
	for k, v := range us {
		b.usage[k] = v
	}
}

// taskCost sums what the viewer's agents' runs on a task cost, since the
// task was posted ("" when none reported usage).
func (u *UI) taskCost(ctx context.Context, v *viewer, taskID string, since time.Time) string {
	now := time.Now()
	if since.Before(now.AddDate(0, 0, -400)) {
		since = now.AddDate(0, 0, -400)
	}
	s, err := u.st.Usage(ctx, store.UsageQuery{OwnerID: v.M.ID, Since: since.Add(-time.Minute), Until: now.Add(time.Minute), Task: taskID})
	if err != nil || s.Total.WithUsage == 0 {
		return ""
	}
	t := s.Total
	out := kTokens(t.Tokens) + " tokens · " + plural(int64(t.Runs), "run", "runs")
	if t.CostUSD > 0 {
		cost := "≈ " + money(t.CostUSD)
		if t.APIEquivalentUSD > 0 && t.BilledUSD == 0 {
			cost += " API-equivalent"
		}
		out = cost + " · " + out
	}
	return out
}

// usageTotalsView is a usage sum on a page: one row of a table.
type usageTotalsView struct {
	Key, URL                 string
	Runs, Replies            int
	Tokens, Cost             string
	Billed, APIEquivalent    string
	NoCost                   int
	PerRun, PerReply, Cached string
}

func usageTotalsOf(t store.UsageTotals) usageTotalsView {
	v := usageTotalsView{Key: t.Key, Runs: t.Runs, Replies: t.Replies, Tokens: kTokens(t.Tokens), NoCost: t.RunsWithoutCost,
		PerRun: kTokens(int64(t.TokensPerRun)), PerReply: kTokens(int64(t.TokensPerReply)), Cached: strconv.Itoa(int(math.Round(t.CacheHitRate*100))) + "%"}
	v.Cost = money(t.CostUSD)
	if t.BilledUSD > 0 {
		v.Billed = money(t.BilledUSD)
	}
	if t.APIEquivalentUSD > 0 {
		v.APIEquivalent = money(t.APIEquivalentUSD)
	}
	return v
}

// usagePeriods are the periods a usage card offers.
var usagePeriods = []struct{ Key, Label string }{{"24h", "24 hours"}, {"7d", "7 days"}, {"30d", "30 days"}}

// usageCard is the usage section of the activity page and a room's
// settings: the viewer's agents' runs over a period, by agent.
type usageCard struct {
	Period, PeriodLabel string
	Periods             []usagePeriodLink
	Total               usageTotalsView
	Rows                []usageTotalsView
	// Days are the totals per day (the activity page).
	Days  []usageTotalsView
	Error string
}

type usagePeriodLink struct {
	Key, Label, URL string
	Current         bool
}

// loadUsageCard asks the API for the viewer's usage over the period the
// request names (?usage=24h|7d|30d, default 7d), with extra filters.
func (u *UI) loadUsageCard(r *http.Request, v *viewer, base string, extra url.Values, days bool) *usageCard {
	period := r.URL.Query().Get("usage")
	c := &usageCard{Period: "7d"}
	for _, p := range usagePeriods {
		if p.Key == period {
			c.Period = p.Key
		}
	}
	for _, p := range usagePeriods {
		q := url.Values{"usage": {p.Key}}
		c.Periods = append(c.Periods, usagePeriodLink{Key: p.Key, Label: p.Label, URL: base + "?" + q.Encode() + "#usage", Current: p.Key == c.Period})
		if p.Key == c.Period {
			c.PeriodLabel = p.Label
		}
	}
	get := func(group string) (store.UsageSummary, bool) {
		q := url.Values{"period": {c.Period}, "group_by": {group}, "tz": {v.Loc.String()}}
		for k, vs := range extra {
			q[k] = vs
		}
		var out struct {
			Usage store.UsageSummary `json:"usage"`
		}
		res := u.apiCall(r, "GET", "/api/v1/usage?"+q.Encode(), nil)
		if !res.OK() {
			c.Error = "Agora could not load the usage: " + res.Message()
			return out.Usage, false
		}
		_ = res.Decode(&out)
		return out.Usage, true
	}
	if s, ok := get("agent"); ok {
		c.Total = usageTotalsOf(s.Total)
		for _, g := range s.Groups {
			row := usageTotalsOf(g)
			row.Key, row.URL = "@"+g.Key, "/agents/"+url.PathEscape(g.Key)
			c.Rows = append(c.Rows, row)
		}
	}
	if days && c.Error == "" {
		if s, ok := get("day"); ok {
			for i := len(s.Groups) - 1; i >= 0; i-- {
				c.Days = append(c.Days, usageTotalsOf(s.Groups[i]))
			}
		}
	}
	return c
}
