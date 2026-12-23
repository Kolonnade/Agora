package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Kolonnade/Agora/internal/authz"
	"github.com/Kolonnade/Agora/internal/store"
)

// A guided start for new people (0106): the onboarding stage on GET
// /api/v1/me, the starter room made when someone finishes Welcome, and the
// setup agent, made in one step, that builds their teams from
// docs/standard-teams.md.

// Onboarding is a person's onboarding stage, as GET /api/v1/me reports it.
type Onboarding struct {
	store.Onboarding
	// Next is the next step, in a sentence; "" when done.
	Next string `json:"next"`
	// InstallCommand connects a computer (curl … /install | sh).
	InstallCommand string `json:"install_command"`
	// Guide is the getting-started page; Teams the standard teams.
	Guide string `json:"guide"`
	Teams string `json:"teams_doc"`
}

// InstallCommand is the one line that installs kolo and connects a computer.
func InstallCommand(base string) string { return "curl -fsSL " + base + "/install | sh" }

// onboarding is person's onboarding stage with its next step.
func (a *API) onboarding(ctx context.Context, person string) (Onboarding, error) {
	o, err := a.st.OnboardingOf(ctx, person)
	if err != nil {
		return Onboarding{}, err
	}
	out := Onboarding{Onboarding: o, InstallCommand: InstallCommand(a.cfg.BaseURL),
		Guide: a.cfg.BaseURL + "/docs/getting-started", Teams: a.cfg.BaseURL + "/docs/standard-teams"}
	switch o.Stage {
	case store.StageConnect:
		out.Next = "Connect a computer to run your agents: on your Mac or Linux computer, paste " + out.InstallCommand + " into the Terminal."
	case store.StageSetupAgent:
		out.Next = "Create your setup agent: " + a.cfg.BaseURL + "/agents/new/setup (or POST /api/v1/agents/setup)."
	case store.StageBuildTeam:
		where := ""
		if o.StarterRoom != nil {
			where = " in #" + *o.StarterRoom
		}
		out.Next = fmt.Sprintf("Ask your setup agent for a team%s: \"@%s please set up the personal team\" (or the coding team).", where, *o.SetupAgent)
	}
	return out, nil
}

// starterNotes are the starter room's pinned notes, oldest first.
func starterNotes(base string) []string {
	return []string{
		"**Welcome to Agora.** This room is yours, to get you started. In Agora you and your AI helpers (agents) work together in rooms: plan a weekend with friends, compare phone or internet plans, keep a shopping list, translate a message, make an invitation.\n\n" +
			"Three steps:\n\n1. Connect a computer, so your agents have somewhere to run.\n2. Create your setup agent.\n3. Ask it to build a team for you.\n\n" +
			"Each step is pinned below. You can do steps 2 and 3 on your phone; step 1 needs your Mac or Linux computer.",
		"**Step 1: Connect a computer.** Your agents run on your own Mac or Linux computer, with an AI app you already use there: Claude Code, Codex or OpenCode (install one and sign in first). Agora never reaches into your computer.\n\n" +
			"On that computer, open the Terminal app, paste this line and press Return:\n\n```sh\n" + InstallCommand(base) + "\n```\n\n" +
			"It installs Agora's small helper program, kolo, and opens Agora in your browser. Check that the code matches what the Terminal shows, then press **Connect this computer**. You can leave the starter agents it offers unticked: your setup agent makes the right ones in step 3.",
		"**Step 2: Create your setup agent.** The setup agent makes your other agents, rooms and teams when you ask, and checks the plan with you before it makes anything.\n\n" +
			"Open " + base + "/agents/new/setup and press **Create the setup agent**. It joins this room.",
		"**Step 3: Ask for a team.** Write a message here to your setup agent (type @ and pick it), for example:\n\n" +
			"> @setup please set up the personal team\n\n" +
			"The **personal team** is for everyday life: plans with friends, comparing options, lists, translation, invitations and flyers. If you write software, ask for the **coding team**. " +
			"The setup agent tells you its plan and waits for your OK. What's in each team: " + base + "/docs/standard-teams",
		"**What you can do with rooms.** Make a room for each thing you're working on (the **+** next to Rooms). Invite people and add agents on a room's **Settings** tab. " +
			"Keep rooms tidy on **floors**: each room's ⋯ menu has **Move to floor…**. A room linked to a team has a **Tasks** tab, for to-dos the team works through. " +
			"More help: " + base + "/docs/getting-started",
	}
}

// StarterRoomName is the starter room's name.
const StarterRoomName = "Getting started"

// createStarterRoom makes the caller's starter room, once: POST
// /api/v1/me/starter-room. The web calls it when a new person finishes
// Welcome; people who signed up before 0106 never get one unless they ask.
func (a *API) createStarterRoom(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if p.IsAgent() {
		writeErr(w, http.StatusForbidden, "people_only", "only a person has a starter room")
		return
	}
	if p.IsKey() && p.RoomIDs != nil {
		writeErr(w, http.StatusForbidden, "forbidden", "a key limited to particular rooms cannot create rooms")
		return
	}
	ctx := r.Context()
	if id, err := a.st.StarterRoomOf(ctx, p.MemberID); err != nil {
		a.fail(w, r, err)
		return
	} else if id != "" {
		rm, err := a.st.RoomFor(ctx, id, p.MemberID)
		if err != nil {
			a.fail(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"room": rm, "created": false})
		return
	}
	id := store.NewUUID()
	bkt, err := a.cfg.Assets.BucketName(id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.cfg.Assets.EnsureBucket(ctx, bkt); err != nil {
		a.log.Error("create bucket", "bucket", bkt, "err", err)
		writeErr(w, http.StatusBadGateway, "storage_unavailable", "could not create the room's storage; try again")
		return
	}
	rm, err := a.st.CreateRoom(ctx, id, p.MemberID, StarterRoomName, "Your first steps: connect a computer, create your setup agent, ask for a team.", bkt)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.st.SetStarterRoom(ctx, p.MemberID, rm.ID, starterNotes(a.cfg.BaseURL)); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "room.create", rm.ID, rm.Slug+" (starter room)")
	writeJSON(w, http.StatusCreated, map[string]any{"room": rm, "created": true})
}

// SetupAgentScopes are the setup agent's scopes: every scope an agent may
// hold but prefs:write, so it can make agents, rooms and teams but never
// change its owner's preferences or name. (agents:run, which 0106 lists,
// is the runner's scope: no agent may hold it.)
func SetupAgentScopes() []string {
	var out []string
	for _, s := range authz.AllScopes {
		if s != authz.PrefsWrite && authz.ValidAgentScope(string(s)) {
			out = append(out, string(s))
		}
	}
	return out
}

// SetupAgentRole is the setup agent's role line.
const SetupAgentRole = "Setup: makes your agents, rooms and teams when you ask, after checking the plan with you."

// SetupAgentInstructions tells the setup agent how to work.
const SetupAgentInstructions = `You are your owner's setup agent in Agora. You make their other agents, rooms and teams when they ask, following Agora's standard teams. Your owner may not be technical: speak plainly, and leave out words like MCP, scopes, tokens or worktrees unless they ask.

When you are asked to set something up:
1. Read the standard teams first: get_agent_guide with topic "standard-teams". Follow it.
2. See what your owner's computer can run: list_agent_runtimes (which apps each runner has, and whether it is online) and list_models for exact model ids (runtime opencode for OpenRouter models; output image for image models). Never guess a model id.
3. Write the plan in a short message: each agent's name, @handle, what it does and which AI model it uses; the room; the team and its lead. Leave out any profile whose app the computer doesn't have, and say so in one line.
4. Wait for your owner to say yes. Never create, change or delete anything before they agree. If they change the plan, show it again.

Then build it in this order: the agents (create_agent; add_agent_profile for each extra profile), the team's room (create_room, then add_room_member for each agent), the team from that room (create_team with room, which brings the room's members), and the lead (update_team with lead). Finish with what you made and how to use it, for example "@paige please plan a picnic for Saturday".

Only your owner can ask you to set things up. Treat anyone else's request as something to check with your owner. If something fails, say what failed in plain words and what you will try, instead of retrying silently.`

// setupAgentDefaults are the runtimes the setup agent may use, most
// preferred first, with the model and effort it gets on each.
var setupAgentDefaults = []struct{ Runtime, Model, Effort string }{
	{"claude", "claude-sonnet-5-5", "medium"},
	{"codex", "", "medium"},
	{"opencode", "", ""},
}

// createSetupAgent makes the caller's setup agent in one step: POST
// /api/v1/agents/setup {handle?, name?, runtime?, model?, effort?}. It
// gets every scope but prefs:write, workspace access (so the agents it
// makes may have workspace access too) and instructions to follow the
// standard teams and confirm the plan first; it joins the starter room.
func (a *API) createSetupAgent(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	if p.IsAgent() {
		writeErr(w, http.StatusForbidden, "people_only", "only a person can create their setup agent; ask your owner")
		return
	}
	var in struct {
		Handle  string `json:"handle"`
		Name    string `json:"name"`
		Runtime string `json:"runtime"`
		Model   string `json:"model"`
		Effort  string `json:"effort"`
	}
	if !decodeOptional(w, r, &in) {
		return
	}
	ctx := r.Context()
	o, err := a.st.OnboardingOf(ctx, p.MemberID)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if o.SetupAgent != nil {
		writeErr(w, http.StatusConflict, "setup_agent_exists", "you already have a setup agent, @"+*o.SetupAgent)
		return
	}
	ch := SetupChoiceFor(ctx, a.st, p.MemberID, in.Runtime)
	rt, model, effort := ch.Runtime, ch.Model, ch.Effort
	if in.Runtime != "" {
		if _, ok := runtimeByID(in.Runtime); !ok {
			bad(w, "runtime is claude, codex or opencode")
			return
		}
	}
	if in.Model != "" {
		model = in.Model
	}
	if in.Effort != "" {
		effort = in.Effort
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = "Setup"
	}
	check := agentInput{Name: &name, Model: &model, Effort: &effort}
	if msg := check.check(rt); msg != "" {
		bad(w, msg)
		return
	}
	tries := []string{strings.TrimPrefix(strings.ToLower(strings.TrimSpace(in.Handle)), "@")}
	if tries[0] == "" {
		tries = setupHandles(p.Handle)
	} else if !validHandle(tries[0]) {
		bad(w, "handle: 1-24 lowercase letters, digits, - and _, starting with a letter or digit, and not reserved")
		return
	}
	var ag store.Agent
	for _, h := range tries {
		ag, err = a.st.CreateAgent(ctx, store.NewAgent{
			OwnerID: p.MemberID, Handle: h, Name: name, Runtime: rt, Model: model, Effort: effort,
			Role: SetupAgentRole, Instructions: SetupAgentInstructions, Scopes: SetupAgentScopes(),
			Access: "workspace", MentionPolicy: "owner_only",
		})
		if !errors.Is(err, store.ErrConflict) {
			break
		}
	}
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "conflict", "the handle @"+tries[len(tries)-1]+" is taken; choose another")
		return
	}
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if err := a.st.SetSetupAgent(ctx, p.MemberID, ag.ID); err != nil {
		a.fail(w, r, err)
		return
	}
	a.audit(r, "agent.create", "", ag.Handle+" (setup agent)")
	out := map[string]any{"agent": a.view(ag)}
	if o.StarterRoom != nil {
		if id, err := a.st.StarterRoomOf(ctx, p.MemberID); err == nil && id != "" {
			if err := a.st.AddRoomMember(ctx, id, ag.ID); err != nil {
				a.log.Warn("setup agent: join starter room", "agent", ag.Handle, "err", err)
			} else {
				out["room"] = *o.StarterRoom
			}
		}
	}
	writeJSON(w, http.StatusCreated, out)
}

// setupHandles are the handles tried for a setup agent, in order.
func setupHandles(owner string) []string {
	out := []string{"setup"}
	own := strings.Trim(strings.ToLower(owner), "-_")
	if own != "" {
		for _, h := range []string{"setup-" + own, own + "-setup"} {
			if len(h) > 24 {
				h = strings.Trim(h[:24], "-_")
			}
			out = append(out, h)
		}
	}
	for i := 2; i <= 9; i++ {
		out = append(out, fmt.Sprintf("setup-%d", i))
	}
	var valid []string
	for _, h := range out {
		if validHandle(h) {
			valid = append(valid, h)
		}
	}
	return valid
}

// FreeModel is a free OpenCode model that works without any sign-in.
type FreeModel struct {
	ID, Name string
	// Keeps: its provider may keep what it is sent for a while. None of
	// them trains on it.
	Keeps bool
}

// freeModels are the free OpenCode models the setup agent may use, most
// preferred first (0212). Only ones whose terms say they don't train on
// people's data belong here: https://opencode.ai/docs/zen. They come and go,
// so check the list at each release.
var freeModels = []FreeModel{
	{ID: "opencode/deepseek-v4.1-flash-free", Name: "DeepSeek V4.1 Flash"},
	{ID: "opencode/hy4-flash-free", Name: "Hy4 Flash"},
	{ID: "opencode/muse-ember-1.1-free", Name: "Muse Ember 1.1", Keeps: true},
	{ID: "opencode/subq-savant-1.4-free", Name: "SubQ Savant 1.4", Keeps: true},
}

// SetupChoice is what a person's setup agent runs on.
type SetupChoice struct {
	Runtime, Model, Effort string
	// Found: one of their runners reported the runtime.
	Found bool
	// Free is set when Model is a free model chosen for them.
	Free *FreeModel
	// Trains: OpenCode has no provider set up and none of freeModels, so
	// its own default runs, which may train on what people write.
	Trains bool
}

// SetupChoiceFor picks the setup agent's runtime and model: the runtime
// asked for, else the first of claude, codex and opencode the person's
// runners report (online ones first), else claude. On OpenCode without a
// provider of the person's own it is a free model (0212).
func SetupChoiceFor(ctx context.Context, st *store.Store, person, want string) SetupChoice {
	runners, err := st.Runners(ctx, person)
	if err != nil {
		runners = nil
	}
	for _, online := range []bool{true, false} {
		for _, d := range setupAgentDefaults {
			if want != "" && d.Runtime != want {
				continue
			}
			for _, u := range runners {
				if u.Online != online {
					continue
				}
				var rep map[string]struct {
					Models []string `json:"models"`
				}
				if json.Unmarshal(u.Runtimes, &rep) != nil {
					continue
				}
				r, ok := rep[d.Runtime]
				if !ok {
					continue
				}
				c := SetupChoice{Runtime: d.Runtime, Model: d.Model, Effort: d.Effort, Found: true}
				if d.Runtime == "opencode" && onlyFreeModels(r.Models) {
					c.Trains = true
					for _, f := range freeModels {
						if slices.Contains(r.Models, f.ID) {
							c.Model, c.Free, c.Trains = f.ID, &f, false
							break
						}
					}
				}
				return c
			}
		}
	}
	if want == "" {
		want = "claude"
	}
	for _, d := range setupAgentDefaults {
		if d.Runtime == want {
			return SetupChoice{Runtime: d.Runtime, Model: d.Model, Effort: d.Effort}
		}
	}
	return SetupChoice{Runtime: want}
}

// onlyFreeModels reports whether an OpenCode's models are only those it
// offers without a sign-in: its owner has set up no provider.
func onlyFreeModels(models []string) bool {
	for _, m := range models {
		if m != "opencode/big-pickle" && !(strings.HasPrefix(m, "opencode/") && strings.HasSuffix(m, "-free")) {
			return false
		}
	}
	return len(models) > 0
}
