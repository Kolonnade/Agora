package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Run usage (0097): what a run cost and what explains it. The runner reads
// tokens and cost from the CLI's own output when the run finishes, and
// sends them with the run's finish to Agora, with how the session and the
// prompt looked. Nothing here is a secret: no key, no prompt text.
//
// Token counts are normalized across runtimes:
//   - InputTokens is fresh (uncached) input, cache reads and writes not
//     included;
//   - OutputTokens is all output, reasoning included; ReasoningTokens is
//     the part of it that was reasoning, when the runtime says;
//   - the total is input + cache read + cache write + output.

// Cost kinds: who pays for the tokens.
const (
	// CostBilled: pay-per-token API use (an API key, OpenRouter): the cost
	// is what was charged, or the list price of what was used.
	CostBilled = "billed"
	// CostAPIEquivalent: a subscription login (Claude Max/Pro, a ChatGPT
	// plan) or another provider login: nothing per token was charged; the
	// cost is what the same tokens would cost through the API.
	CostAPIEquivalent = "api_equivalent"
	// CostUnknown: tokens are known but no price is (a model missing
	// from the price table, a free model).
	CostUnknown = "unknown"
)

// Usage is one run's usage, as sent to Agora with its finish.
type Usage struct {
	Runtime          string `json:"runtime,omitempty"`
	Model            string `json:"model,omitempty"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	ReasoningTokens  int64  `json:"reasoning_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	// CostUSD is nil when no price is known.
	CostUSD  *float64 `json:"cost_usd"`
	CostKind string   `json:"cost_kind"`
	// Turns are the model's turns (requests) in the run, ToolCalls its
	// tool calls, when the runtime reports them (0: not reported).
	Turns     int `json:"turns,omitempty"`
	ToolCalls int `json:"tool_calls,omitempty"`

	// What explains the tokens. Fresh: the run started a new CLI session
	// (FreshReason says why); else it resumed one that had SessionTurns
	// turns and about SessionChars characters before this run.
	Fresh        bool   `json:"fresh"`
	FreshReason  string `json:"fresh_reason,omitempty"`
	SessionTurns int    `json:"session_turns"`
	SessionChars int    `json:"session_chars"`
	// PromptChars is the size of the prompt kolo built (system and user),
	// Prompt its parts in characters (and context_messages, a count).
	PromptChars int            `json:"prompt_chars"`
	Prompt      map[string]int `json:"prompt_parts,omitempty"`
	// DurationMS is how long the CLI ran, attempts included.
	DurationMS int64 `json:"duration_ms,omitempty"`

	// Context is the session's context at the end of the run, in tokens:
	// the last model call's input (cache reads and writes included) and
	// output, which the next turn reads again (0160). 0: not known. Kept in
	// the runner only (the server refuses fields it doesn't know).
	Context int64 `json:"-"`

	// Internal: how the CLI was signed in, for CostKind.
	apiKeySource string
	sawInit      bool
}

// Why a run started a fresh session (Usage.FreshReason).
const (
	FreshNoSession   = "no_session"           // none saved for this agent and room (or task)
	FreshChanged     = "instructions_changed" // instructions, rules or requester changed
	FreshProfile     = "profile_switched"
	FreshFull        = "session_full" // the saved session reached its turn or size limit
	FreshResumeError = "resume_failed"
	// FreshUntrusted: the queue or review session holds third-party
	// content (0166) and this run is for another task (0175).
	FreshUntrusted = "untrusted_new_task"
	// FreshLeadWake: a lead's queue wake, which always starts fresh with
	// the board (0177).
	FreshLeadWake = "lead_wake"
)

// Tokens is the run's total tokens.
func (u *Usage) Tokens() int64 {
	return u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens + u.OutputTokens
}

func (u *Usage) empty() bool { return u == nil || (u.Tokens() == 0 && u.CostUSD == nil) }

// add adds another attempt's usage (a resume that failed, then a fresh
// session): both were used.
func (u *Usage) add(o *Usage) {
	if o == nil {
		return
	}
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
	u.ReasoningTokens += o.ReasoningTokens
	u.CacheReadTokens += o.CacheReadTokens
	u.CacheWriteTokens += o.CacheWriteTokens
	u.Turns += o.Turns
	u.ToolCalls += o.ToolCalls
	if o.CostUSD != nil {
		c := *o.CostUSD
		if u.CostUSD != nil {
			c += *u.CostUSD
		}
		u.CostUSD = &c
	}
	if o.Model != "" {
		u.Model = o.Model
	}
	if o.Context > 0 {
		u.Context = o.Context
	}
	if o.CostKind != "" && (u.CostKind == "" || u.CostKind == CostUnknown) {
		u.CostKind = o.CostKind
	}
}

func f64(v float64) *float64 { return &v }

// claudeUsage reads the usage from Claude Code's stream-json: the init
// event's apiKeySource (how it is signed in) and the result event's
// modelUsage (per model, every turn), total_cost_usd and num_turns. The
// cost is Claude Code's own, at list prices: billed with an API key,
// API-equivalent on a subscription login (apiKeySource "none").
func claudeUsage(u *Usage, m map[string]json.RawMessage) {
	switch str(m, "type") {
	case "system":
		if str(m, "subtype") == "init" {
			u.sawInit = true
			u.apiKeySource = str(m, "apiKeySource")
			if u.Model == "" {
				u.Model = str(m, "model")
			}
		}
	case "assistant":
		var msg struct {
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		}
		if json.Unmarshal(m["message"], &msg) == nil {
			for _, c := range msg.Content {
				if c.Type == "tool_use" {
					u.ToolCalls++
				}
			}
		}
	case "result":
		var r struct {
			Cost  *float64 `json:"total_cost_usd"`
			Turns int      `json:"num_turns"`
			Usage struct {
				Input      int64 `json:"input_tokens"`
				Output     int64 `json:"output_tokens"`
				CacheRead  int64 `json:"cache_read_input_tokens"`
				CacheWrite int64 `json:"cache_creation_input_tokens"`
				Details    struct {
					Thinking int64 `json:"thinking_tokens"`
				} `json:"output_tokens_details"`
			} `json:"usage"`
			ModelUsage map[string]struct {
				Input      int64    `json:"inputTokens"`
				Output     int64    `json:"outputTokens"`
				CacheRead  int64    `json:"cacheReadInputTokens"`
				CacheWrite int64    `json:"cacheCreationInputTokens"`
				Thinking   int64    `json:"thinkingTokens"`
				Cost       *float64 `json:"costUSD"`
			} `json:"modelUsage"`
		}
		if json.Unmarshal(mustJSON(m), &r) != nil {
			return
		}
		u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens = 0, 0, 0, 0, 0
		if len(r.ModelUsage) > 0 {
			// Every model the run used (subagents and the small model
			// included); the model named is the one that cost most.
			best := -1.0
			for name, mu := range r.ModelUsage {
				u.InputTokens += mu.Input
				u.OutputTokens += mu.Output
				u.CacheReadTokens += mu.CacheRead
				u.CacheWriteTokens += mu.CacheWrite
				u.ReasoningTokens += mu.Thinking
				c := 0.0
				if mu.Cost != nil {
					c = *mu.Cost
				}
				if c > best {
					best, u.Model = c, name
				}
			}
		} else {
			u.InputTokens, u.OutputTokens = r.Usage.Input, r.Usage.Output
			u.CacheReadTokens, u.CacheWriteTokens = r.Usage.CacheRead, r.Usage.CacheWrite
			u.ReasoningTokens = r.Usage.Details.Thinking
		}
		u.CostUSD = r.Cost
		// Cost and token counts are the session's totals so far, but
		// turns count from the last result: a run whose background
		// subagents finish after its first answer prints a result for
		// each turn that follows (0164).
		u.Turns += r.Turns
	}
}

// claudeLiveUsage tracks per-turn usage from Claude Code's stream-json
// lines as they arrive, so a run cancelled before the final result event
// still reports its partial usage (0101).
type claudeLiveUsage struct {
	sawInit      bool
	apiKeySource string
	model        string
	toolCalls    int
	msgs         map[string]claudeMsgUsage
	order        []string
}

type claudeMsgUsage struct {
	model      string
	input      int64
	output     int64
	reasoning  int64
	cacheRead  int64
	cacheWrite int64
}

func (c *claudeLiveUsage) Feed(line []byte) {
	if len(line) == 0 || line[0] != '{' {
		return
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil {
		return
	}
	switch str(m, "type") {
	case "system":
		if str(m, "subtype") == "init" {
			c.sawInit = true
			c.apiKeySource = str(m, "apiKeySource")
			if c.model == "" {
				c.model = str(m, "model")
			}
		}
	case "assistant":
		var msg struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
			Usage struct {
				Input      int64 `json:"input_tokens"`
				Output     int64 `json:"output_tokens"`
				CacheRead  int64 `json:"cache_read_input_tokens"`
				CacheWrite int64 `json:"cache_creation_input_tokens"`
				Details    struct {
					Thinking int64 `json:"thinking_tokens"`
				} `json:"output_tokens_details"`
			} `json:"usage"`
		}
		if json.Unmarshal(m["message"], &msg) != nil {
			return
		}
		for _, b := range msg.Content {
			if b.Type == "tool_use" {
				c.toolCalls++
			}
		}
		key := msg.ID
		if key == "" {
			key = "#" + strconv.Itoa(len(c.order))
		}
		if c.msgs == nil {
			c.msgs = map[string]claudeMsgUsage{}
		}
		if _, ok := c.msgs[key]; !ok {
			c.order = append(c.order, key)
		}
		c.msgs[key] = claudeMsgUsage{
			model:      msg.Model,
			input:      msg.Usage.Input,
			output:     msg.Usage.Output,
			reasoning:  msg.Usage.Details.Thinking,
			cacheRead:  msg.Usage.CacheRead,
			cacheWrite: msg.Usage.CacheWrite,
		}
		if msg.Model != "" {
			c.model = msg.Model
		}
	}
}

func (c *claudeLiveUsage) Usage() *Usage {
	if c == nil || (len(c.order) == 0 && c.toolCalls == 0) {
		return nil
	}
	u := &Usage{
		Runtime:      Claude,
		Model:        c.model,
		Turns:        len(c.order),
		ToolCalls:    c.toolCalls,
		sawInit:      c.sawInit,
		apiKeySource: c.apiKeySource,
	}
	for _, k := range c.order {
		mu := c.msgs[k]
		u.InputTokens += mu.input
		u.OutputTokens += mu.output
		u.ReasoningTokens += mu.reasoning
		u.CacheReadTokens += mu.cacheRead
		u.CacheWriteTokens += mu.cacheWrite
	}
	if n := len(c.order); n > 0 {
		last := c.msgs[c.order[n-1]]
		u.Context = last.input + last.cacheRead + last.cacheWrite + last.output
	}
	u.CostKind = claudeCostKind(u)
	if u.empty() && u.ToolCalls == 0 {
		return nil
	}
	return u
}

// claudeCostKind: "none" is a claude.ai login (a subscription); any other
// source (ANTHROPIC_API_KEY, apiKeyHelper, a console login's key) pays per
// token.
func claudeCostKind(u *Usage) string {
	switch {
	case u.CostUSD == nil:
		return CostUnknown
	case !u.sawInit || u.apiKeySource == "":
		return CostUnknown
	case u.apiKeySource == "none":
		return CostAPIEquivalent
	}
	return CostBilled
}

// codexUsage reads Codex's exec --json: each turn.completed has that
// turn's usage (input_tokens includes the cached part; output_tokens
// includes reasoning). Codex reports no cost and no model.
func codexUsage(u *Usage, m map[string]json.RawMessage) {
	switch str(m, "type") {
	case "turn.completed":
		var t struct {
			Usage struct {
				Input      int64 `json:"input_tokens"`
				Cached     int64 `json:"cached_input_tokens"`
				CacheWrite int64 `json:"cache_write_input_tokens"`
				Output     int64 `json:"output_tokens"`
				Reasoning  int64 `json:"reasoning_output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(m["usage"], &t.Usage) != nil {
			return
		}
		fresh := t.Usage.Input - t.Usage.Cached - t.Usage.CacheWrite
		if fresh < 0 {
			fresh = 0
		}
		u.InputTokens += fresh
		u.CacheReadTokens += t.Usage.Cached
		u.CacheWriteTokens += t.Usage.CacheWrite
		u.OutputTokens += t.Usage.Output
		u.ReasoningTokens += t.Usage.Reasoning
		u.Turns++
	case "item.completed":
		var it struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m["item"], &it) == nil {
			switch it.Type {
			case "command_execution", "mcp_tool_call", "file_change", "web_search":
				u.ToolCalls++
			}
		}
	}
}

// openCodeUsage reads OpenCode's run --format json: a step_finish event per
// model step, its part carrying the step's tokens (input without cache,
// output without reasoning) and cost (OpenCode's, from models.dev prices).
// A part can be sent more than once; seen keeps the last copy by id.
func openCodeUsage(steps map[string]openCodeStep, order *[]string, tools *int, m map[string]json.RawMessage) {
	switch str(m, "type") {
	case "step_finish":
		var p openCodeStep
		var id struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(m["part"], &p) != nil {
			return
		}
		_ = json.Unmarshal(m["part"], &id)
		key := id.ID
		if key == "" {
			key = "#" + strconv.Itoa(len(*order))
		}
		if _, ok := steps[key]; !ok {
			*order = append(*order, key)
		}
		steps[key] = p
	case "tool_use":
		*tools++
	}
}

type openCodeStep struct {
	Tokens struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
	Cost *float64 `json:"cost"`
}

func openCodeTotal(u *Usage, steps map[string]openCodeStep, order []string, tools int) {
	var cost float64
	priced := false
	for _, k := range order {
		s := steps[k]
		u.InputTokens += s.Tokens.Input
		u.OutputTokens += s.Tokens.Output + s.Tokens.Reasoning
		u.ReasoningTokens += s.Tokens.Reasoning
		u.CacheReadTokens += s.Tokens.Cache.Read
		u.CacheWriteTokens += s.Tokens.Cache.Write
		if s.Cost != nil {
			cost += *s.Cost
			priced = true
		}
	}
	u.Turns = len(order)
	u.ToolCalls = tools
	if priced {
		u.CostUSD = f64(cost)
	}
}

// openCodeCostKind: OpenRouter and OpenCode Zen charge per token (billed);
// a provider login (Anthropic, OpenAI, Copilot…) may be a subscription, so
// its cost is API-equivalent. A cost of 0 with tokens used is a free model
// or a provider without prices: no cost is claimed.
func openCodeCostKind(u *Usage) string {
	if u.CostUSD != nil && *u.CostUSD == 0 && u.Tokens() > 0 {
		u.CostUSD = nil
	}
	if u.CostUSD == nil {
		return CostUnknown
	}
	provider, _, _ := strings.Cut(u.Model, "/")
	switch provider {
	case "openrouter", "opencode":
		return CostBilled
	}
	return CostAPIEquivalent
}

// Codex (OpenAI) prices in US dollars per million tokens: input, cached
// input, output. Codex reports tokens but no cost, so kolo prices them.
// Source: OpenAI's API list prices as OpenRouter's public catalogue
// (https://openrouter.ai/api/v1/models, the openai/* models) listed them
// on 2026-11-22. A model not here gets tokens only, never a guessed cost.
const codexPricesDate = "2026-11-22"

var codexPrices = map[string]struct{ In, Cached, Out float64 }{
	"gpt-6.2-astra":      {8, 0.4, 40},
	"gpt-6.2-sol":        {2, 0.1, 10},
	"gpt-6.1-sol":        {2, 0.1, 10},
	"gpt-6.1-terra":      {1, 0.05, 5},
	"gpt-6-astra":        {10, 1, 50},
	"gpt-6-sol":          {2, 0.2, 10},
	"gpt-6-luna":         {0.1, 0.01, 0.5},
	"gpt-5.6-sol":        {4, 0.4, 20},
	"gpt-5.6-terra":      {2, 0.2, 12},
	"gpt-5.6-luna":       {0.2, 0.02, 1.2},
	"gpt-5.5":            {5, 0.5, 30},
	"gpt-5.4":            {2.5, 0.25, 15},
	"gpt-5.4-mini":       {0.75, 0.075, 4.5},
	"gpt-5.3-codex":      {1.75, 0.175, 14},
	"gpt-5.2-codex":      {1.75, 0.175, 14},
	"gpt-5.2":            {1.75, 0.175, 14},
	"gpt-5.1-codex-max":  {1.25, 0.125, 10},
	"gpt-5.1-codex":      {1.25, 0.125, 10},
	"gpt-5.1-codex-mini": {0.25, 0.025, 2},
	"gpt-5.1":            {1.25, 0.125, 10},
	"gpt-5-codex":        {1.25, 0.125, 10},
	"gpt-5":              {1.25, 0.125, 10},
	"gpt-5-mini":         {0.25, 0.025, 2},
}

// codexCost prices u at the table's prices (nil for an unknown model).
// Cache writes are priced as fresh input.
func codexCost(u *Usage) *float64 {
	p, ok := codexPrices[strings.ToLower(strings.TrimPrefix(u.Model, "openai/"))]
	if !ok {
		return nil
	}
	c := (float64(u.InputTokens+u.CacheWriteTokens)*p.In + float64(u.CacheReadTokens)*p.Cached + float64(u.OutputTokens)*p.Out) / 1e6
	return &c
}

// codexAuthMode is how Codex is signed in: "apikey" or "chatgpt" (from
// auth.json's auth_mode; only that field is read), or "" when unknown.
// An OPENAI_API_KEY or CODEX_API_KEY in the run's environment is an API key.
func codexAuthMode(codexHome string, env []string) string {
	for _, e := range env {
		if strings.HasPrefix(e, "CODEX_API_KEY=") && len(e) > len("CODEX_API_KEY=") {
			return "apikey"
		}
	}
	if codexHome == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(codexHome, "auth.json"))
	if err != nil {
		return ""
	}
	var a struct {
		Mode string `json:"auth_mode"`
	}
	if json.Unmarshal(b, &a) != nil {
		return ""
	}
	return strings.ToLower(a.Mode)
}

var codexModelRE = regexp.MustCompile(`"model":"([^"]+)"`)

// codexSessionModel finds the model a Codex session used, from its rollout
// file under codexHome/sessions (the turn_context lines name it): exec
// --json does not say, and an agent without a model uses Codex's default.
func codexSessionModel(codexHome, threadID string) string {
	if codexHome == "" || threadID == "" || strings.ContainsAny(threadID, "/\\*?[") {
		return ""
	}
	files, _ := filepath.Glob(filepath.Join(codexHome, "sessions", "*", "*", "*", "rollout-*"+threadID+".jsonl"))
	if len(files) == 0 {
		return ""
	}
	f, err := os.Open(files[len(files)-1])
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	model := ""
	for sc.Scan() {
		l := sc.Bytes()
		if !bytes.Contains(l, []byte(`"type":"turn_context"`)) {
			continue
		}
		if m := codexModelRE.FindSubmatch(l); m != nil {
			model = string(m[1])
		}
	}
	return model
}

func mustJSON(m map[string]json.RawMessage) []byte {
	b, _ := json.Marshal(m)
	return b
}

// codexPriced fills in what Codex's output leaves out: the model (the
// agent's, else the session's from its rollout file), the cost at the
// price table's prices, and the cost kind: an API key pays per token
// (billed); a ChatGPT login is a subscription (API-equivalent).
func codexPriced(u *Usage, model, codexHome string, env []string, threadID string) {
	u.Model = strings.TrimSpace(model)
	if u.Model == "" {
		u.Model = codexSessionModel(codexHome, threadID)
	}
	u.CostUSD = codexCost(u)
	switch {
	case u.CostUSD == nil:
		u.CostKind = CostUnknown
	case codexAuthMode(codexHome, env) == "apikey":
		u.CostKind = CostBilled
	default:
		u.CostKind = CostAPIEquivalent
	}
}

// PromptParts sizes the parts of the prompt kolo built for a run, in
// characters (context_messages is a count), so the usage can show what a
// run's input was made of (0097). It renders the parts again on their own;
// the prompt itself is not sent anywhere.
func PromptParts(r *Run, lastSeq int64, p Prompt) map[string]int {
	out := map[string]int{"system": len(p.System), "user": len(p.User)}
	size := func(f func(*strings.Builder)) int {
		var b strings.Builder
		f(&b)
		return b.Len()
	}
	out["instructions"] = len(strings.TrimSpace(r.Agent.Instructions))
	out["team_instruction"] = size(func(b *strings.Builder) { writeTeamInstruction(b, r.TeamInstruction) })
	out["task"] = size(func(b *strings.Builder) { writeTask(b, r) })
	out["pins"] = size(func(b *strings.Builder) { writePins(b, r.Pins) })
	out["tasks"] = size(func(b *strings.Builder) { writeTasks(b, r.Tasks) })
	out["trigger"] = size(func(b *strings.Builder) { writeMessage(b, r.Trigger) })
	n, chars := 0, 0
	for _, m := range r.Context {
		if m.ID == r.Trigger.ID || (r.Trigger.Seq > 0 && m.Seq > r.Trigger.Seq) || r.alreadySeen(m, lastSeq) {
			continue
		}
		n++
		chars += size(func(b *strings.Builder) { writeMessage(b, m) })
	}
	out["context_messages"], out["context_chars"] = n, chars
	for k, v := range out {
		if v == 0 && k != "context_messages" {
			delete(out, k)
		}
	}
	return out
}
