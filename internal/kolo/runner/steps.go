package runner

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/Kolonnade/Karyatid/runtime"

	"github.com/Kolonnade/Agora/internal/kolo/client"
)

// Live run steps and fast stop (0101):
//
// While a CLI runs, kolo watches its JSON event stream, turns tool calls
// into short, redacted one-line steps (never file contents, command
// outputs, reasoning text, tokens or denied paths), and sends them in
// rate-limited batches to POST /api/v1/runner/runs/{id}/steps. The server
// answers {stop: true} as soon as the run is cancelled, so the CLI stops
// within a couple of seconds instead of waiting for the next heartbeat.

const (
	// DefaultStepFlushEvery bounds step batches to at most 2 per second.
	DefaultStepFlushEvery = 500 * time.Millisecond
	// DefaultStepPollEvery checks for cancellation even when the CLI is quiet.
	DefaultStepPollEvery = 2 * time.Second
	maxPendingSteps      = 30
)

// friendlyAgoraTools maps Agora MCP tool names to short human-readable steps.
var friendlyAgoraTools = map[string]string{
	"search":               "Searching Agora",
	"read_room":            "Reading room messages",
	"get_thread":           "Reading thread",
	"list_rooms":           "Listing rooms",
	"list_room_members":    "Checking room members",
	"list_pins":            "Reading pinned notes",
	"pin":                  "Pinning note",
	"list_tasks":           "Checking tasks",
	"create_task":          "Creating task",
	"claim_task":           "Claiming task",
	"update_task":          "Updating task",
	"create_artifact":      "Publishing artifact",
	"update_artifact":      "Updating artifact",
	"get_artifact":         "Reading artifact",
	"read_artifact_file":   "Reading artifact file",
	"list_artifacts":       "Listing artifacts",
	"fetch_file":           "Fetching room file",
	"get_asset":            "Reading room file",
	"list_assets":          "Listing room files",
	"upload_asset":         "Uploading file",
	"post_message":         "Posting message",
	"reply":                "Posting reply",
	"report_progress":      "Reporting progress",
	"room_git_status":      "Checking git status",
	"generate_image":       "Generating image",
	"list_models":          "Checking models",
	"get_model":            "Checking model details",
	"list_agents":          "Checking agents",
	"list_agent_activity":  "Checking agent activity",
	"check_messages":       "Checking inbox",
	"read_inbox":           "Checking inbox",
	"get_team_instruction": "Reading team instruction",
	"get_usage":            "Checking usage",
	"whoami":               "Checking identity",
	"get_agent_guide":      "Reading Agora guide",
	"list_sessions":        "Checking sessions",
	"run_session_action":   "Running session action",
}

// stepLabel words the steps of Agora's own tools (runtime.StepExtractor's
// Label). A bare tool name (server "") counts too: some CLIs leave the
// server out.
func stepLabel(server, tool string) string {
	if server != "" && server != mcpName {
		return ""
	}
	return friendlyAgoraTools[tool]
}

// stepSender batches steps extracted from the CLI and posts them to Agora
// at most once per flush interval, and polls on an idle interval so a
// cancelled run stops within seconds.
type stepSender struct {
	runner *Runner
	runID  string
	tag    string
	flush  time.Duration
	poll   time.Duration

	mu      sync.Mutex
	pending []runtime.Step
}

func newStepSender(r *Runner, runID, tag string) *stepSender {
	flush := r.StepFlushEvery
	if flush <= 0 {
		flush = DefaultStepFlushEvery
	}
	poll := r.StepPollEvery
	if poll <= 0 {
		poll = DefaultStepPollEvery
	}
	return &stepSender{runner: r, runID: runID, tag: tag, flush: flush, poll: poll}
}

func (s *stepSender) Push(steps ...runtime.Step) {
	if s == nil || len(steps) == 0 {
		return
	}
	s.mu.Lock()
	s.pending = append(s.pending, steps...)
	if len(s.pending) > maxPendingSteps {
		s.pending = s.pending[len(s.pending)-maxPendingSteps:]
	}
	s.mu.Unlock()
}

func (s *stepSender) drain() []runtime.Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil
	}
	out := slices.Clone(s.pending)
	s.pending = s.pending[:0]
	return out
}

func (s *stepSender) Run(rctx context.Context, cancel context.CancelCauseFunc) {
	s.runner.mu.Lock()
	legacy := s.runner.legacySteps
	s.runner.mu.Unlock()
	if legacy {
		return
	}
	t := time.NewTicker(s.flush)
	defer t.Stop()
	lastSend := time.Now()
	first := true
	for {
		select {
		case <-rctx.Done():
			return
		case <-t.C:
			batch := s.drain()
			if len(batch) == 0 && time.Since(lastSend) < s.poll {
				continue
			}
			lastSend = time.Now()
			sctx, sc := context.WithTimeout(rctx, 10*time.Second)
			var resp struct {
				OK   bool `json:"ok"`
				Stop bool `json:"stop"`
			}
			body := map[string]any{}
			if len(batch) > 0 {
				body["steps"] = batch
			}
			_, err := s.runner.Client.JSON(sctx, "POST", "/api/v1/runner/runs/"+client.Esc(s.runID)+"/steps", body, &resp)
			sc()
			if err == nil {
				first = false
				if resp.Stop {
					s.runner.logf("%s: cancelled in Agora; stopping", s.tag)
					cancel(errCancelled)
					return
				}
				continue
			}
			if client.IsStatus(err, http.StatusConflict) {
				s.runner.logf("%s: cancelled in Agora; stopping", s.tag)
				cancel(errCancelled)
				return
			}
			if first && (client.IsStatus(err, http.StatusNotFound) || client.IsStatus(err, http.StatusMethodNotAllowed)) {
				// Pre-0101 server without /steps: stop sending steps and let
				// heartbeat handle cancellation.
				s.runner.mu.Lock()
				s.runner.legacySteps = true
				s.runner.mu.Unlock()
				return
			}
		}
	}
}
