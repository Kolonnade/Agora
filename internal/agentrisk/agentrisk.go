// Package agentrisk finds risky setups of agents with full access (0107):
// a full-access agent that others can direct, and one on a model below
// Opus level. Nothing here is enforced. Agora shows the warnings, offers a
// fix for each, and lets the owner dismiss one for a while.
//
// Which models count as capable enough for full access is decided here and
// nowhere else (Tier, Capable).
package agentrisk

import (
	"strings"
	"time"
)

// Warning kinds.
const (
	// OthersCanWake: a full-access agent whose mention policy lets someone
	// other than its owner wake it, other agents included.
	OthersCanWake = "others_can_wake"
	// SmallModel: a full-access agent on a model below Opus level.
	SmallModel = "small_model"
)

// Kinds lists every warning kind.
var Kinds = []string{OthersCanWake, SmallModel}

// DismissFor is how long Dismiss hides a warning.
const DismissFor = 7 * 24 * time.Hour

// Mention policies (agents.mention_policy).
const (
	// PolicyRoom: anyone in the room, people and agents, can wake it.
	PolicyRoom = "room"
	// PolicyOwner: its owner, the owner's keys and the owner's agents.
	PolicyOwner = "owner"
	// PolicyOwnerOnly: only messages its owner posts. Never another agent,
	// the owner's own included, and never anyone else (0107).
	PolicyOwnerOnly = "owner_only"
)

// Policies are the valid mention policies.
var Policies = []string{PolicyOwner, PolicyRoom, PolicyOwnerOnly}

// Tier is how capable a model is, for deciding whether it should have full
// access. Higher tiers are riskier.
type Tier int

const (
	// Capable: Opus level or above (Claude Opus, Fable, Mythos; GPT-5
	// class; Gemini Pro).
	Capable Tier = iota
	// Mid: Sonnet level.
	Mid
	// Unknown: the runtime's default model, or a model Agora can't place.
	Unknown
	// Small: Haiku, Flash, mini, nano, lite.
	Small
	// Local: a model run on the computer itself (LM Studio, Ollama, MLX).
	Local
)

// String names a tier in plain words.
func (t Tier) String() string {
	switch t {
	case Capable:
		return "Opus-level"
	case Mid:
		return "Sonnet-level"
	case Small:
		return "small"
	case Local:
		return "local"
	}
	return "unknown"
}

// capableFamilies are the words in a model ID that mark it Opus-level or
// above. A word matches a token of the ID by prefix ("opus" matches
// "opusplan").
var capableFamilies = []string{"opus", "fable", "mythos"}

// smallWords mark a small model wherever they appear as a token.
var smallWords = []string{"haiku", "flash", "mini", "nano", "lite", "small", "tiny"}

// localPrefixes mark a model served on the computer itself.
var localPrefixes = []string{"lmstudio/", "ollama/", "llamacpp/", "llama.cpp/", "mlx/", "local/", "mlx-community/"}

// ModelTier places a model. runtime is claude, codex or opencode; model is the
// agent's model ID as its profile has it ("" for the runtime's default).
func ModelTier(runtime, model string) Tier {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" || m == "default" {
		return Unknown
	}
	for _, p := range localPrefixes {
		if strings.HasPrefix(m, p) {
			return Local
		}
	}
	toks := strings.FieldsFunc(m, func(r rune) bool {
		return r == '-' || r == '_' || r == '/' || r == ':' || r == '.' || r == ' ' || r == '@' || r == '~'
	})
	has := func(w string) bool {
		for _, t := range toks {
			if t == w {
				return true
			}
		}
		return false
	}
	for _, w := range smallWords {
		if has(w) {
			return Small
		}
	}
	for _, t := range toks {
		for _, f := range capableFamilies {
			if strings.HasPrefix(t, f) {
				return Capable
			}
		}
	}
	for _, t := range toks {
		if strings.HasPrefix(t, "sonnet") {
			return Mid
		}
	}
	// OpenAI's GPT-5 family (Codex's models, and through OpenRouter):
	// gpt-5, gpt-5.1-codex-max, openai/gpt-5.5. Small ones were caught
	// above.
	for i, t := range toks {
		if t == "gpt" && i+1 < len(toks) && toks[i+1] >= "5" && toks[i+1] <= "9" && len(toks[i+1]) == 1 {
			return Capable
		}
		if len(t) == 4 && strings.HasPrefix(t, "gpt") && t[3] >= '5' && t[3] <= '9' {
			return Capable // gpt5
		}
	}
	if has("gemini") && has("pro") {
		return Capable
	}
	if has("gpt") {
		return Mid
	}
	return Unknown
}

// IsCapable reports whether a model is Opus-level or above.
func IsCapable(runtime, model string) bool { return ModelTier(runtime, model) == Capable }

// defaultCapable is the Opus-level model offered for a runtime when the
// owner's runners list none.
var defaultCapable = map[string]string{"claude": "claude-opus-5-5"}

// Suggest picks the Opus-level model to offer for a runtime: a capable
// one of the models the owner's runners report for it (Claude Opus first),
// else Agora's default for the runtime, else "" (no button).
func Suggest(runtime string, available []string) string {
	var first string
	for _, m := range available {
		if !IsCapable(runtime, m) {
			continue
		}
		if strings.Contains(strings.ToLower(m), "opus") {
			return m
		}
		if first == "" {
			first = m
		}
	}
	if d, ok := defaultCapable[runtime]; ok {
		return d
	}
	return first
}

// Agent is what the checks need to know about an agent.
type Agent struct {
	Access        string
	MentionPolicy string
	Runtime       string
	Model         string
}

// Fix is a one-click fix: Patch is the PATCH /api/v1/agents/{agent} body
// that applies it.
type Fix struct {
	Action string         `json:"action"`
	Label  string         `json:"label"`
	Patch  map[string]any `json:"patch"`
}

// Warning is one risky setup.
type Warning struct {
	Kind    string `json:"kind"`
	Title   string `json:"title"`
	Message string `json:"message"`
	// Level grows as the setup gets riskier: a dismissal made at a lower
	// level stops hiding the warning.
	Level int   `json:"level"`
	Fixes []Fix `json:"fixes"`
	// Dismissed is set while the viewer's dismissal hides it, until
	// DismissedUntil.
	Dismissed      bool       `json:"dismissed,omitempty"`
	DismissedUntil *time.Time `json:"dismissed_until,omitempty"`
}

// Check lists the risky setups of an agent. Only full access is risky:
// for any other access it returns nil. suggest is the Opus-level model to
// offer (Suggest), or "".
func Check(a Agent, suggest string) []Warning {
	if a.Access != "full" {
		return nil
	}
	var out []Warning
	if a.MentionPolicy != PolicyOwnerOnly {
		w := Warning{Kind: OthersCanWake, Title: "Full access: other agents or people can direct this agent.",
			Fixes: []Fix{{Action: "owner_only", Label: "Only I can wake it", Patch: map[string]any{"mention_policy": PolicyOwnerOnly}}}}
		if a.MentionPolicy == PolicyRoom {
			w.Level = 2
			w.Message = "Anyone in its rooms, people and agents, can wake it, and it can do anything you can on its computer. A message or file with hidden instructions could reach it."
		} else {
			w.Level = 1
			w.Message = "Your other agents can wake it, and it can do anything you can on its computer. If one of them reads hidden instructions in a message, web page or file, it can pass them on."
		}
		out = append(out, w)
	}
	if t := ModelTier(a.Runtime, a.Model); t != Capable {
		w := Warning{Kind: SmallModel, Title: "Full access needs an Opus-level model.", Level: int(t)}
		name := a.Model
		if name == "" {
			name = "the runtime's default model"
		}
		switch t {
		case Unknown:
			w.Message = "It runs on " + name + ", which Agora can't confirm is Opus-level. Less capable models follow hidden instructions and make destructive mistakes more easily."
		default:
			w.Message = "It runs on " + name + ", a " + t.String() + " model. Less capable models follow hidden instructions and make destructive mistakes more easily."
		}
		if suggest != "" {
			w.Fixes = append(w.Fixes, Fix{Action: "model", Label: "Switch to " + suggest, Patch: map[string]any{"model": suggest}})
		}
		w.Fixes = append(w.Fixes, Fix{Action: "workspace", Label: "Lower access to workspace", Patch: map[string]any{"access": "workspace"}})
		out = append(out, w)
	}
	return out
}

// Dismissal is a person's dismissal of one warning on one agent.
type Dismissal struct {
	Level int
	Until time.Time
}

// Apply marks the warnings a dismissal still hides: one made at the same
// level or a riskier one, until it expires. dismissed is keyed by kind.
func Apply(ws []Warning, dismissed map[string]Dismissal, now time.Time) []Warning {
	for i := range ws {
		d, ok := dismissed[ws[i].Kind]
		if ok && now.Before(d.Until) && ws[i].Level <= d.Level {
			u := d.Until
			ws[i].Dismissed, ws[i].DismissedUntil = true, &u
		}
	}
	return ws
}

// Active returns the warnings not dismissed.
func Active(ws []Warning) []Warning {
	var out []Warning
	for _, w := range ws {
		if !w.Dismissed {
			out = append(out, w)
		}
	}
	return out
}

// Find returns the warning of a kind, if ws has it.
func Find(ws []Warning, kind string) (Warning, bool) {
	for _, w := range ws {
		if w.Kind == kind {
			return w, true
		}
	}
	return Warning{}, false
}
