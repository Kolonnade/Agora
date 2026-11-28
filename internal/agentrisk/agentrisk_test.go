package agentrisk

import (
	"testing"
	"time"
)

func TestModelTier(t *testing.T) {
	for _, c := range []struct {
		runtime, model string
		want           Tier
	}{
		{"claude", "claude-opus-5-5", Capable},
		{"claude", "opus", Capable},
		{"claude", "opusplan", Capable},
		{"claude", "claude-opus-4-8", Capable},
		{"claude", "claude-fable-5-2", Capable},
		{"claude", "claude-mythos-5-2", Capable},
		{"claude", "claude-sonnet-5-5", Mid},
		{"claude", "sonnet", Mid},
		{"claude", "claude-haiku-5-5", Small},
		{"claude", "haiku", Small},
		{"claude", "", Unknown},
		{"claude", "default", Unknown},
		{"codex", "gpt-5", Capable},
		{"codex", "gpt-5.5", Capable},
		{"codex", "gpt-5.1-codex-max", Capable},
		{"codex", "gpt-5-codex", Capable},
		{"codex", "gpt-5-mini", Small},
		{"codex", "gpt-5.1-codex-mini", Small},
		{"codex", "gpt-5-nano", Small},
		{"codex", "o4-mini", Small},
		{"codex", "gpt-4.1", Mid},
		{"codex", "", Unknown},
		{"opencode", "openrouter/anthropic/claude-opus-4.5", Capable},
		{"opencode", "openrouter/~anthropic/claude-fable-latest", Capable},
		{"opencode", "openrouter/anthropic/claude-sonnet-5.5", Mid},
		{"opencode", "openrouter/anthropic/claude-haiku-5.5", Small},
		{"opencode", "openrouter/openai/gpt-5.5", Capable},
		{"opencode", "openrouter/google/gemini-3-pro-preview", Capable},
		{"opencode", "openrouter/google/gemini-3-flash", Small},
		{"opencode", "openrouter/google/gemini-2.5-flash-lite", Small},
		{"opencode", "openrouter/qwen/qwen3-coder", Unknown},
		{"opencode", "lmstudio/qwen/qwen3-coder-30b", Local},
		{"opencode", "lmstudio/openai/gpt-oss-120b", Local},
		{"opencode", "ollama/llama3", Local},
		{"opencode", "opencode/grok-code", Unknown},
	} {
		if got := ModelTier(c.runtime, c.model); got != c.want {
			t.Errorf("ModelTier(%s, %q) = %v, want %v", c.runtime, c.model, got, c.want)
		}
	}
}

func TestSuggest(t *testing.T) {
	if got := Suggest("claude", nil); got != "claude-opus-5-5" {
		t.Errorf("claude default = %q", got)
	}
	if got := Suggest("claude", []string{"claude-haiku-5-5", "claude-opus-4-8"}); got != "claude-opus-4-8" {
		t.Errorf("claude from runner = %q", got)
	}
	if got := Suggest("codex", []string{"gpt-5-mini", "gpt-5.5", "gpt-5.1-codex-max"}); got != "gpt-5.5" {
		t.Errorf("codex = %q", got)
	}
	if got := Suggest("codex", nil); got != "" {
		t.Errorf("codex with nothing reported = %q, want none", got)
	}
	if got := Suggest("opencode", []string{"lmstudio/qwen", "openrouter/openai/gpt-5.5", "openrouter/anthropic/claude-opus-4.5"}); got != "openrouter/anthropic/claude-opus-4.5" {
		t.Errorf("opencode = %q", got)
	}
}

func TestCheck(t *testing.T) {
	// Not full access: never a warning, however small the model or open
	// the policy.
	for _, acc := range []string{"chat", "workspace", ""} {
		if ws := Check(Agent{Access: acc, MentionPolicy: PolicyRoom, Runtime: "claude", Model: "haiku"}, "claude-opus-5-5"); ws != nil {
			t.Errorf("access %q: %+v", acc, ws)
		}
	}
	// Full, owner-only, Opus: fine.
	if ws := Check(Agent{Access: "full", MentionPolicy: PolicyOwnerOnly, Runtime: "claude", Model: "claude-opus-5-5"}, "claude-opus-5-5"); ws != nil {
		t.Errorf("safe setup warned: %+v", ws)
	}
	// Full, owner (the owner's agents can wake it), Haiku: both.
	ws := Check(Agent{Access: "full", MentionPolicy: PolicyOwner, Runtime: "claude", Model: "claude-haiku-5-5"}, "claude-opus-5-5")
	if len(ws) != 2 || ws[0].Kind != OthersCanWake || ws[1].Kind != SmallModel {
		t.Fatalf("warnings = %+v", ws)
	}
	if f := ws[0].Fixes; len(f) != 1 || f[0].Patch["mention_policy"] != PolicyOwnerOnly || f[0].Label != "Only I can wake it" {
		t.Errorf("wake fixes = %+v", f)
	}
	if f := ws[1].Fixes; len(f) != 2 || f[0].Patch["model"] != "claude-opus-5-5" || f[1].Patch["access"] != "workspace" {
		t.Errorf("model fixes = %+v", f)
	}
	room := Check(Agent{Access: "full", MentionPolicy: PolicyRoom, Runtime: "claude", Model: "opus"}, "")
	if len(room) != 1 || room[0].Level <= ws[0].Level {
		t.Errorf("room policy should be riskier than owner: %+v vs %+v", room, ws[0])
	}
	// Sonnet warns too; with no suggestion there is only the access fix.
	son := Check(Agent{Access: "full", MentionPolicy: PolicyOwnerOnly, Runtime: "codex", Model: "gpt-4.1"}, "")
	if len(son) != 1 || son[0].Kind != SmallModel || len(son[0].Fixes) != 1 {
		t.Errorf("mid model: %+v", son)
	}
}

func TestApply(t *testing.T) {
	now := time.Now()
	haiku := Check(Agent{Access: "full", MentionPolicy: PolicyOwnerOnly, Runtime: "claude", Model: "haiku"}, "opus")
	sonnet := Check(Agent{Access: "full", MentionPolicy: PolicyOwnerOnly, Runtime: "claude", Model: "sonnet"}, "opus")
	local := Check(Agent{Access: "full", MentionPolicy: PolicyOwnerOnly, Runtime: "opencode", Model: "lmstudio/qwen"}, "")
	d := map[string]Dismissal{SmallModel: {Level: haiku[0].Level, Until: now.Add(DismissFor)}}

	if ws := Apply(clone(haiku), d, now); !ws[0].Dismissed || len(Active(ws)) != 0 {
		t.Errorf("same setup not dismissed: %+v", ws)
	}
	if ws := Apply(clone(sonnet), d, now); !ws[0].Dismissed {
		t.Errorf("a less risky model should stay dismissed: %+v", ws)
	}
	if ws := Apply(clone(local), d, now); ws[0].Dismissed {
		t.Errorf("a riskier model should bring it back: %+v", ws)
	}
	if ws := Apply(clone(haiku), d, now.Add(DismissFor+time.Minute)); ws[0].Dismissed {
		t.Errorf("dismissal outlived 7 days: %+v", ws)
	}
}

func clone(ws []Warning) []Warning { return append([]Warning(nil), ws...) }
