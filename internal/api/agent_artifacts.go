package api

// Artifacts for hosted agents (0090). Agents made before 0075 have no
// artifact scopes, so their MCP artifact tools are hidden and nothing told
// them why: asked for a page, they attached an HTML file. Their owner can
// turn artifacts on for all of them at once, and a run without
// artifacts:write is told so.

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
	"github.com/Kolonnade/Agora/internal/system1"
)

// artifactScopes are what "Enable artifacts for all my agents" adds.
var artifactScopes = []string{string(authz.ArtifactsRead), string(authz.ArtifactsWrite)}

// enableAgentArtifacts adds artifacts:read and artifacts:write to every
// active agent the person owns that lacks them. Browser session only.
func (a *API) enableAgentArtifacts(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	handles, err := a.st.AddScopesToAgents(r.Context(), p.Person(), artifactScopes)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if handles == nil {
		handles = []string{}
	}
	if len(handles) > 0 {
		a.audit(r, "agent.scopes", "", "artifacts:read, artifacts:write for @"+strings.Join(handles, ", @"))
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": handles})
}

// ArtifactsOffNote is added to a hosted agent's instructions in a run that
// lacks artifacts:write, so it says so rather than attaching HTML.
const ArtifactsOffNote = "Artifacts are off for you: you lack the artifacts:write scope, so you cannot publish web pages (artifacts) in Agora. " +
	"When someone asks for a web page, a report page or an artifact, do not attach an HTML file instead. " +
	"Say in the room that artifacts are off for you, and ask your owner to enable artifacts:write for you on your agent page in Agora " +
	"(or with \"Enable artifacts for all my agents\" on the Agents page)."

// ArtifactsOnNote is added to the instructions of a hosted agent that has
// artifacts:write (0090): its kolo may predate the tool descriptions that
// say so.
const ArtifactsOnNote = "A web page for people to look at (a report, a roster, a chart, a prototype) is an artifact: publish it with create_artifact " +
	"(pass room, then post its url), never as an HTML attachment, which people can only download. " +
	"To put a member's avatar in it, add a file entry {\"path\": \"avatars/<handle>.png\", \"avatar\": \"<handle>\"} (list_room_members says who has_avatar); " +
	"a room file goes in with {\"path\": \"img/<name>\", \"asset\": \"<asset id>\"}. Agora copies them in, and the page links them by those relative paths."

// runInstructions is an agent's instructions as its run is given them,
// with the note on artifacts (0090) that fits its scopes.
func runInstructions(ag store.Agent, reason string) string {
	note := ArtifactsOffNote
	if authz.Grants(ag.Scopes, authz.ArtifactsWrite) {
		note = ArtifactsOnNote
	}
	s := strings.TrimSpace(ag.Instructions)
	if s != "" {
		s += "\n\n"
	}
	s += "## Artifacts\n\n" + note
	// A routed run of an agent with a standing duty (a translator, 0103):
	// the routed-run note tells it to stay quiet unless the message is for
	// it, and Sejong did, for a Korean message nobody mentioned it in.
	if reason == "routed" && system1.StandingDuty(ag.Role) {
		s += "\n\n## Your standing duty\n\n" + fmt.Sprintf(StandingDutyNote, strings.TrimSpace(ag.Role))
	}
	return s
}

// StandingDutyNote is added to a routed run's instructions when the
// agent's role gives it a standing duty; %s is the role.
const StandingDutyNote = "Your role: %s\n\n" +
	"Messages nobody @mentions are routed to you for this duty. When the message falls under it, do it, " +
	"even though it isn't addressed to you, and even when it repeats an earlier message (a repeat is a new message). " +
	"Reply NO_REPLY only when the duty doesn't cover it."

// runStandingDuty is the agent's role for a routed run of an agent with a
// standing duty, which kolo turns into "do your duty" in place of the
// routed-run note's "stay quiet unless it is for you" (0103); "" otherwise.
func runStandingDuty(reason, role string) string {
	if reason == "routed" && system1.StandingDuty(role) {
		return strings.TrimSpace(role)
	}
	return ""
}

// dutySettled: Agora's code settles that a duty for every message, or a
// translator's, covers a routed message (system1.dutyOf), so the agent is
// told to do it rather than judge whether to answer.
func dutySettled(role string) bool {
	return role != "" && (len(system1.DutyKinds(role)) == 0 || len(system1.DutyLanguages(role)) > 0)
}
