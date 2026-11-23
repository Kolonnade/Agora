package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Run usage (0097): what each agent run cost, reported by kolo with the
// run's finish, and sums of it over a period. A run's usage is shown to
// its agent's owner only: on the reply it posted, on the activity page and
// through the API. Other room members never see it (a later setting could
// let an owner share it).

// Cost kinds.
const (
	CostBilled        = "billed"
	CostAPIEquivalent = "api_equivalent"
	CostUnknown       = "unknown"
)

// RunUsage is one run's usage.
type RunUsage struct {
	At               time.Time `json:"at"`
	Runtime          string    `json:"runtime,omitempty"`
	Model            string    `json:"model,omitempty"`
	InputTokens      int64     `json:"input_tokens"`
	OutputTokens     int64     `json:"output_tokens"`
	ReasoningTokens  int64     `json:"reasoning_tokens"`
	CacheReadTokens  int64     `json:"cache_read_tokens"`
	CacheWriteTokens int64     `json:"cache_write_tokens"`
	// Tokens is the total: input + cache read + cache write + output.
	Tokens int64 `json:"tokens"`
	// CostUSD is nil when no price is known.
	CostUSD  *float64 `json:"cost_usd"`
	CostKind string   `json:"cost_kind"`
	Turns    int      `json:"turns,omitempty"`
	ToolCall int      `json:"tool_calls,omitempty"`
	// Session and prompt: what explains the tokens.
	Fresh        *bool          `json:"fresh,omitempty"`
	FreshReason  string         `json:"fresh_reason,omitempty"`
	SessionTurns int            `json:"session_turns"`
	SessionChars int64          `json:"session_chars"`
	PromptChars  int64          `json:"prompt_chars"`
	PromptParts  map[string]int `json:"prompt_parts,omitempty"`
	DurationMS   int64          `json:"duration_ms,omitempty"`
}

// CacheHitRate is the share of the input read from the cache (0 to 1).
func (u *RunUsage) CacheHitRate() float64 {
	in := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
	if in == 0 {
		return 0
	}
	return float64(u.CacheReadTokens) / float64(in)
}

// UsageReport is what a runner sends with a run's finish.
type UsageReport struct {
	Runtime          string         `json:"runtime"`
	Model            string         `json:"model"`
	InputTokens      int64          `json:"input_tokens"`
	OutputTokens     int64          `json:"output_tokens"`
	ReasoningTokens  int64          `json:"reasoning_tokens"`
	CacheReadTokens  int64          `json:"cache_read_tokens"`
	CacheWriteTokens int64          `json:"cache_write_tokens"`
	CostUSD          *float64       `json:"cost_usd"`
	CostKind         string         `json:"cost_kind"`
	Turns            int            `json:"turns"`
	ToolCalls        int            `json:"tool_calls"`
	Fresh            *bool          `json:"fresh"`
	FreshReason      string         `json:"fresh_reason"`
	SessionTurns     int            `json:"session_turns"`
	SessionChars     int64          `json:"session_chars"`
	PromptChars      int64          `json:"prompt_chars"`
	PromptParts      map[string]int `json:"prompt_parts"`
	DurationMS       int64          `json:"duration_ms"`
}

// maxTokens bounds every count a runner reports (a run of a billion
// tokens is a bug, not a run).
const maxTokens = 1 << 40

// Validate checks a report and trims its strings. It reports what is
// wrong in words.
func (u *UsageReport) Validate() error {
	for _, n := range []int64{u.InputTokens, u.OutputTokens, u.ReasoningTokens, u.CacheReadTokens, u.CacheWriteTokens,
		u.SessionChars, u.PromptChars, u.DurationMS, int64(u.Turns), int64(u.ToolCalls), int64(u.SessionTurns)} {
		if n < 0 || n > maxTokens {
			return errors.New("usage counts must be between 0 and 2^40")
		}
	}
	if u.CostUSD != nil && (*u.CostUSD < 0 || *u.CostUSD > 1e6) {
		return errors.New("usage cost_usd must be between 0 and 1000000")
	}
	switch u.CostKind {
	case "":
		u.CostKind = CostUnknown
	case CostBilled, CostAPIEquivalent, CostUnknown:
	default:
		return errors.New("usage cost_kind must be billed, api_equivalent or unknown")
	}
	if u.CostUSD == nil {
		u.CostKind = CostUnknown
	}
	u.Runtime, u.Model, u.FreshReason = clip(u.Runtime, 32), clip(u.Model, 200), clip(u.FreshReason, 64)
	if len(u.PromptParts) > 32 {
		return errors.New("usage prompt_parts: at most 32 parts")
	}
	for k, v := range u.PromptParts {
		if len(k) > 40 || v < 0 || int64(v) > maxTokens {
			return errors.New("usage prompt_parts: short names and counts of 0 or more")
		}
	}
	return nil
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// recordRunUsage stores a finished run's usage.
func recordRunUsage(ctx context.Context, q querier, runID string, u *UsageReport) error {
	var parts []byte
	if len(u.PromptParts) > 0 {
		parts, _ = json.Marshal(u.PromptParts)
	}
	_, err := q.Exec(ctx, `UPDATE agent_runs SET usage_at = now(), usage_runtime = $2, usage_model = $3,
		input_tokens = $4, output_tokens = $5, reasoning_tokens = $6, cache_read_tokens = $7, cache_write_tokens = $8,
		cost_usd = $9, cost_kind = $10, model_turns = $11, tool_calls = $12, fresh = $13, fresh_reason = $14,
		session_turns = $15, session_chars = $16, prompt_chars = $17, prompt_parts = $18, cli_ms = $19
		WHERE id = $1`, runID, u.Runtime, u.Model, u.InputTokens, u.OutputTokens, u.ReasoningTokens, u.CacheReadTokens, u.CacheWriteTokens,
		u.CostUSD, u.CostKind, u.Turns, u.ToolCalls, u.Fresh, u.FreshReason, u.SessionTurns, u.SessionChars, u.PromptChars, parts, u.DurationMS)
	return err
}

// usageCols are a run's usage columns (x is agent_runs), for usageScan.
const usageCols = `x.usage_at, x.usage_runtime, x.usage_model, x.input_tokens, x.output_tokens, x.reasoning_tokens,
	x.cache_read_tokens, x.cache_write_tokens, x.cost_usd::float8, COALESCE(x.cost_kind, ''), x.model_turns, x.tool_calls,
	x.fresh, x.fresh_reason, x.session_turns, x.session_chars, x.prompt_chars, x.prompt_parts, x.cli_ms`

// usageScan scans usageCols.
type usageScan struct {
	at    *time.Time
	u     RunUsage
	parts []byte
}

func (s *usageScan) dest() []any {
	u := &s.u
	return []any{&s.at, &u.Runtime, &u.Model, &u.InputTokens, &u.OutputTokens, &u.ReasoningTokens, &u.CacheReadTokens, &u.CacheWriteTokens,
		&u.CostUSD, &u.CostKind, &u.Turns, &u.ToolCall, &u.Fresh, &u.FreshReason, &u.SessionTurns, &u.SessionChars, &u.PromptChars, &s.parts, &u.DurationMS}
}

// usage is the scanned usage, nil when the run reported none.
func (s *usageScan) usage() *RunUsage {
	if s.at == nil {
		return nil
	}
	u := s.u
	u.At = *s.at
	u.Tokens = u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens + u.OutputTokens
	if len(s.parts) > 0 {
		_ = json.Unmarshal(s.parts, &u.PromptParts)
	}
	return &u
}

// ReplyUsage maps each of messageIDs that is the reply of a run of an agent
// ownerID owns to that run's usage. Others' agents' replies are left out:
// a run's cost is its owner's to see.
func (s *Store) ReplyUsage(ctx context.Context, ownerID string, messageIDs []string) (map[string]*RunUsage, error) {
	out := map[string]*RunUsage{}
	if ownerID == "" || len(messageIDs) == 0 {
		return out, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT x.reply_message_id::text, `+usageCols+` FROM agent_runs x JOIN members m ON m.id = x.agent_id
		WHERE x.reply_message_id = ANY($1::uuid[]) AND m.owner_id = $2 AND x.usage_at IS NOT NULL`, messageIDs, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var sc usageScan
		if err := rows.Scan(append([]any{&id}, sc.dest()...)...); err != nil {
			return nil, err
		}
		out[id] = sc.usage()
	}
	return out, rows.Err()
}

// Usage groupings.
var usageGroups = map[string]string{
	"agent":   "m.handle",
	"room":    "r.slug",
	"day":     "to_char(x.finished_at AT TIME ZONE $4, 'YYYY-MM-DD')",
	"reason":  "x.reason",
	"runtime": "x.usage_runtime",
	"model":   "x.usage_model",
	"task":    "COALESCE(x.task_id::text, '')",
	"fresh":   "CASE WHEN x.fresh THEN 'fresh' WHEN NOT x.fresh THEN 'resumed' ELSE '' END",
	"":        "''",
}

// UsageGroupNames are the group_by values.
var UsageGroupNames = []string{"agent", "room", "day", "reason", "runtime", "model", "task", "fresh"}

// UsageQuery selects runs for a usage summary: the finished runs of the
// owner's agents in [Since, Until).
type UsageQuery struct {
	OwnerID      string
	Since, Until time.Time
	// Filters ("" or nil: any). Room is a slug or id, Agent a handle or
	// id, Task a task id (its runs and the runs in its thread).
	Room, Agent, Reason, Runtime, Model, Task string
	Fresh                                     *bool
	// GroupBy is one of UsageGroupNames, or "" for the total only.
	GroupBy string
	// TZ is the IANA zone days are counted in (default UTC).
	TZ string
}

// UsageTotals sums a set of runs.
type UsageTotals struct {
	Key string `json:"key,omitempty"`
	// Runs are the finished runs; WithUsage the ones that reported usage.
	Runs      int `json:"runs"`
	WithUsage int `json:"runs_with_usage"`
	Replies   int `json:"replies"`
	NoReply   int `json:"no_reply"`
	Failed    int `json:"failed"`
	Fresh     int `json:"fresh_sessions"`

	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	Tokens           int64 `json:"tokens"`
	// Costs by kind: billed, API-equivalent; RunsWithoutCost had tokens
	// but no known price.
	BilledUSD        float64 `json:"cost_billed_usd"`
	APIEquivalentUSD float64 `json:"cost_api_equivalent_usd"`
	CostUSD          float64 `json:"cost_usd"`
	RunsWithoutCost  int     `json:"runs_without_cost"`
	Turns            int64   `json:"model_turns"`
	ToolCalls        int64   `json:"tool_calls"`

	// Averages over the runs with usage.
	TokensPerRun   float64 `json:"avg_tokens_per_run"`
	TokensPerReply float64 `json:"tokens_per_reply"`
	CostPerRun     float64 `json:"avg_cost_usd_per_run"`
	CacheHitRate   float64 `json:"cache_hit_rate"`
	PromptChars    float64 `json:"avg_prompt_chars"`
	DurationSec    float64 `json:"avg_cli_seconds"`
}

// UsageSummary is a usage report over a period.
type UsageSummary struct {
	Since   time.Time     `json:"since"`
	Until   time.Time     `json:"until"`
	GroupBy string        `json:"group_by,omitempty"`
	Total   UsageTotals   `json:"total"`
	Groups  []UsageTotals `json:"groups,omitempty"`
}

// Usage sums the usage of the runs q selects.
func (s *Store) Usage(ctx context.Context, q UsageQuery) (UsageSummary, error) {
	out := UsageSummary{Since: q.Since, Until: q.Until, GroupBy: q.GroupBy}
	key, ok := usageGroups[q.GroupBy]
	if !ok {
		return out, fmt.Errorf("group_by must be one of %s", strings.Join(UsageGroupNames, ", "))
	}
	tz := q.TZ
	if tz == "" {
		tz = "UTC"
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return out, errors.New("tz is not a known time zone")
	}
	sql := `SELECT ` + key + ` AS k, count(*), count(x.usage_at),
			count(*) FILTER (WHERE x.status = 'done' AND x.reply_message_id IS NOT NULL),
			count(*) FILTER (WHERE x.status = 'done' AND x.reply_message_id IS NULL),
			count(*) FILTER (WHERE x.status = 'failed'),
			count(*) FILTER (WHERE x.fresh),
			COALESCE(sum(x.input_tokens), 0), COALESCE(sum(x.output_tokens), 0), COALESCE(sum(x.reasoning_tokens), 0),
			COALESCE(sum(x.cache_read_tokens), 0), COALESCE(sum(x.cache_write_tokens), 0),
			COALESCE(sum(x.cost_usd) FILTER (WHERE x.cost_kind = 'billed'), 0)::float8,
			COALESCE(sum(x.cost_usd) FILTER (WHERE x.cost_kind = 'api_equivalent'), 0)::float8,
			count(*) FILTER (WHERE x.usage_at IS NOT NULL AND x.cost_usd IS NULL),
			COALESCE(sum(x.model_turns), 0), COALESCE(sum(x.tool_calls), 0),
			COALESCE(avg(x.prompt_chars) FILTER (WHERE x.usage_at IS NOT NULL), 0)::float8,
			COALESCE(avg(x.cli_ms) FILTER (WHERE x.usage_at IS NOT NULL), 0)::float8
		FROM agent_runs x JOIN members m ON m.id = x.agent_id JOIN rooms r ON r.id = x.room_id
		WHERE m.owner_id = $1 AND x.finished_at >= $2 AND x.finished_at < $3 AND x.status IN ('done', 'failed', 'cancelled')
			AND ($4::text IS NOT NULL)
			AND ($5 = '' OR r.slug = $5 OR r.id::text = $5)
			AND ($6 = '' OR m.handle = $6 OR m.id::text = $6)
			AND ($7 = '' OR x.reason = $7)
			AND ($8 = '' OR x.usage_runtime = $8)
			AND ($9 = '' OR x.usage_model = $9)
			AND ($10::bool IS NULL OR x.fresh = $10)
			AND ($11 = '' OR x.task_id::text = $11 OR x.thread_id = (SELECT message_id FROM tasks WHERE id::text = $11)
				OR x.message_id = (SELECT message_id FROM tasks WHERE id::text = $11))
		GROUP BY k ORDER BY k`
	rows, err := s.Pool.Query(ctx, sql, q.OwnerID, q.Since, q.Until, tz, q.Room, strings.TrimPrefix(q.Agent, "@"), q.Reason, q.Runtime, q.Model, q.Fresh, q.Task)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var all []UsageTotals
	for rows.Next() {
		var t UsageTotals
		var promptAvg, msAvg float64
		if err := rows.Scan(&t.Key, &t.Runs, &t.WithUsage, &t.Replies, &t.NoReply, &t.Failed, &t.Fresh,
			&t.InputTokens, &t.OutputTokens, &t.ReasoningTokens, &t.CacheReadTokens, &t.CacheWriteTokens,
			&t.BilledUSD, &t.APIEquivalentUSD, &t.RunsWithoutCost, &t.Turns, &t.ToolCalls, &promptAvg, &msAvg); err != nil {
			return out, err
		}
		t.PromptChars, t.DurationSec = promptAvg, msAvg/1000
		all = append(all, t)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	// The total is the sum of the groups (averages weighted by runs).
	var tot UsageTotals
	for _, g := range all {
		tot.Runs += g.Runs
		tot.WithUsage += g.WithUsage
		tot.Replies += g.Replies
		tot.NoReply += g.NoReply
		tot.Failed += g.Failed
		tot.Fresh += g.Fresh
		tot.InputTokens += g.InputTokens
		tot.OutputTokens += g.OutputTokens
		tot.ReasoningTokens += g.ReasoningTokens
		tot.CacheReadTokens += g.CacheReadTokens
		tot.CacheWriteTokens += g.CacheWriteTokens
		tot.BilledUSD += g.BilledUSD
		tot.APIEquivalentUSD += g.APIEquivalentUSD
		tot.RunsWithoutCost += g.RunsWithoutCost
		tot.Turns += g.Turns
		tot.ToolCalls += g.ToolCalls
		tot.PromptChars += g.PromptChars * float64(g.WithUsage)
		tot.DurationSec += g.DurationSec * float64(g.WithUsage)
	}
	if tot.WithUsage > 0 {
		tot.PromptChars /= float64(tot.WithUsage)
		tot.DurationSec /= float64(tot.WithUsage)
	}
	finishTotals(&tot)
	out.Total = tot
	if q.GroupBy != "" {
		out.Groups = make([]UsageTotals, 0, len(all))
		for _, g := range all {
			finishTotals(&g)
			out.Groups = append(out.Groups, g)
		}
	}
	return out, nil
}

// finishTotals fills in a sum's derived numbers.
func finishTotals(t *UsageTotals) {
	t.Tokens = t.InputTokens + t.CacheReadTokens + t.CacheWriteTokens + t.OutputTokens
	t.CostUSD = round6(t.BilledUSD + t.APIEquivalentUSD)
	t.BilledUSD, t.APIEquivalentUSD = round6(t.BilledUSD), round6(t.APIEquivalentUSD)
	if t.WithUsage > 0 {
		t.TokensPerRun = round2(float64(t.Tokens) / float64(t.WithUsage))
		t.CostPerRun = round6(t.CostUSD / float64(t.WithUsage))
	}
	if t.Replies > 0 {
		t.TokensPerReply = round2(float64(t.Tokens) / float64(t.Replies))
	}
	if in := t.InputTokens + t.CacheReadTokens + t.CacheWriteTokens; in > 0 {
		t.CacheHitRate = round4(float64(t.CacheReadTokens) / float64(in))
	}
	t.PromptChars, t.DurationSec = round2(t.PromptChars), round2(t.DurationSec)
}

func roundN(f, p float64) float64 {
	if f < 0 {
		return -roundN(-f, p)
	}
	return float64(int64(f*p+0.5)) / p
}
func round2(f float64) float64 { return roundN(f, 100) }
func round4(f float64) float64 { return roundN(f, 1e4) }
func round6(f float64) float64 { return roundN(f, 1e6) }
