package runner

import (
	"strings"
	"testing"
	"time"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

func sampleRun() *Run {
	thread := "m-root"
	at := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	return &Run{
		ID: "run-1", Attempt: 1, LeaseSeconds: 120, Reason: "mention",
		Agent: Agent{ID: "ag1", Handle: "elliot", Name: "Elliot", Owner: Person{Handle: "brennan", Name: "Brennan"},
			Runtime: Claude, Instructions: "You are Elliot, a terse release engineer.", Access: AccessWorkspace},
		Room:     Room{ID: "r1", Slug: "studio", Name: "Studio", Topic: "Shipping\nthe app"},
		ThreadID: &thread,
		Context: []client.Message{
			{ID: "m-root", Seq: 10, Author: client.Author{Handle: "alex", Name: "Alex"}, Body: "Here is the log", CreatedAt: at,
				Attachments: []client.Asset{{ID: "as-1", Filename: "build.log", ContentType: "text/plain"}}},
			{ID: "m-2", Seq: 11, Author: client.Author{Handle: "sam", Name: "Sam"}, Via: &client.Via{Label: "bot"}, Body: "Looks flaky", CreatedAt: at.Add(time.Minute)},
			{ID: "m-3", Seq: 12, Author: client.Author{Handle: "alex", Name: "Alex"}, Body: "@elliot why did it fail?", CreatedAt: at.Add(2 * time.Minute)},
		},
		Trigger: client.Message{ID: "m-3", Seq: 12, Author: client.Author{Handle: "alex", Name: "Alex"}, Body: "@elliot why did it fail?", CreatedAt: at.Add(2 * time.Minute)},
		Token:   "agora_RunToken0123456789", MCPURL: "https://agora.example/mcp",
	}
}

func TestBuildPrompt(t *testing.T) {
	r := sampleRun()
	p := BuildPrompt(r, 0)
	for _, want := range []string{"You are Elliot, a terse release engineer.", "Elliot (@elliot)", "Brennan (@brennan)", "./outbox", "NO_REPLY", "MCP"} {
		if !strings.Contains(p.System, want) {
			t.Errorf("system prompt lacks %q:\n%s", want, p.System)
		}
	}
	if !strings.HasPrefix(p.System, "You are Elliot, a terse") {
		t.Errorf("instructions should come first:\n%s", p.System)
	}
	for _, want := range []string{
		"Room: #studio (Studio)", "Topic: Shipping the app", "Thread: m-root",
		"## The thread so far", "### Alex (@alex) · 2026-11-20 09:30 UTC", "Here is the log",
		"- build.log (text/plain, asset_id as-1)", "### Sam (@sam) via bot", "Looks flaky",
		"## You were mentioned: respond to this message", "@elliot why did it fail?",
	} {
		if !strings.Contains(p.User, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p.User)
		}
	}
	if strings.Count(p.User, "why did it fail") != 1 {
		t.Errorf("the trigger should appear once:\n%s", p.User)
	}
	if strings.Contains(p.User+p.System, r.Token) {
		t.Error("the token leaked into the prompt")
	}
	if !strings.HasPrefix(p.User, "Room:") {
		t.Error("the prompt must not start with '-' (it is passed as an argument)")
	}

	// A resumed session only sees what is new.
	p2 := BuildPrompt(r, 10)
	if strings.Contains(p2.User, "Here is the log") || !strings.Contains(p2.User, "Looks flaky") || !strings.Contains(p2.User, "New messages since your last turn") {
		t.Errorf("resumed prompt:\n%s", p2.User)
	}

	// Top level, no instructions.
	r.ThreadID = nil
	r.Agent.Instructions = ""
	p3 := BuildPrompt(r, 0)
	if !strings.Contains(p3.User, "top level of the room") || !strings.Contains(p3.User, "Recent messages in the room") {
		t.Errorf("top-level prompt:\n%s", p3.User)
	}
	if !strings.HasPrefix(p3.System, "# You are in Agora") {
		t.Errorf("system without instructions:\n%s", p3.System)
	}
}

func TestBuildPromptTruncates(t *testing.T) {
	r := sampleRun()
	r.Trigger.Body = strings.Repeat("é", maxBody)
	p := BuildPrompt(r, 0)
	if !strings.Contains(p.User, "…(truncated)") {
		t.Error("long body not truncated")
	}
}

func TestFinalReply(t *testing.T) {
	for in, want := range map[string]string{
		"NO_REPLY":                  "",
		"  NO_REPLY\n":              "",
		"Done.\n\nNO_REPLY":         "Done.",
		"Here you go":               "Here you go",
		"NO_REPLY is a token I use": "NO_REPLY is a token I use",
	} {
		if got := FinalReply(in); got != want {
			t.Errorf("FinalReply(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildPromptRouted(t *testing.T) {
	r := sampleRun()
	r.Reason = "routed"
	r.Trigger.Body = "why did the build fail?"
	p := BuildPrompt(r, 0)
	for _, want := range []string{"Nobody mentioned you", "did not @mention anyone", "reply exactly NO_REPLY", "why did the build fail?"} {
		if !strings.Contains(p.User, want) {
			t.Errorf("routed prompt lacks %q:\n%s", want, p.User)
		}
	}
	if strings.Contains(p.User, "You were mentioned") {
		t.Errorf("a routed run was not mentioned:\n%s", p.User)
	}
}

func TestBuildPromptLullCheck(t *testing.T) {
	r := sampleRun()
	r.Reason = "check"
	r.Trigger.Body = "@fizz the team's rooms have been quiet for 45 minutes and team core has 2 tasks waiting (2 open)."
	r.Trigger.Via = &client.Via{Label: "lull check"}
	p := BuildPrompt(r, 0)
	for _, want := range []string{"Lull check: you are this team's PM", "list_tasks", "@mention it in the task's thread", "Do not do the tasks yourself",
		"reply exactly NO_REPLY", "2 tasks waiting"} {
		if !strings.Contains(p.User, want) {
			t.Errorf("check prompt lacks %q:\n%s", want, p.User)
		}
	}
	if strings.Contains(p.User, "You were mentioned") || strings.Contains(p.User, "Do not answer NO_REPLY") {
		t.Errorf("a check run read as a mention:\n%s", p.User)
	}
}

func TestBuildPromptIncludesLaterMessages(t *testing.T) {
	r := sampleRun()
	later := client.Message{ID: "m-4", Seq: 13, Author: client.Author{Handle: "alex", Name: "Alex"}, Body: "it only fails on arm64", CreatedAt: r.Trigger.CreatedAt.Add(time.Minute)}
	r.Context = append(r.Context, later)
	p := BuildPrompt(r, 0)
	ti, li := strings.Index(p.User, "why did it fail?"), strings.Index(p.User, "it only fails on arm64")
	if li < 0 || ti < 0 || li < strings.LastIndex(p.User, "why did it fail?") || !strings.Contains(p.User, "Posted after that message") {
		t.Fatalf("later message missing or before the trigger (trigger %d, later %d):\n%s", ti, li, p.User)
	}
}
