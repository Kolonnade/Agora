package mcp

func init() {
	passthrough("list_agents", "List hosted agents you can see: your own (or your owner's, if you are an agent) and shared ones, with runtime, model, effort, rooms and whether a runner is online.", "rooms:read",
		func(none) (string, string, any, error) { return "GET", "/api/v1/agents", nil, nil })

	type agentRef struct {
		Agent string `json:"agent" jsonschema:"the agent's handle (e.g. elliot) or id"`
	}
	passthrough("get_agent", "One hosted agent's settings, rooms and runner status.", "rooms:read",
		func(in agentRef) (string, string, any, error) {
			return "GET", "/api/v1/agents/" + esc(trimAt(in.Agent)), nil, need("agent", in.Agent)
		})

	passthrough("list_agent_activity", "What hosted agents are doing right now. For each of your agents (or your owner's, if you are an agent): its state (running, queued, idle, offline or disabled), the run in progress (room, thread, trigger, start time, runner and worker), queued runs and why each waits (no_slot: the runner is at its concurrency; agent_busy: the agent is already running; no_runner; claiming: about to start), and the last finished run (done, NO_REPLY, failed, cancelled). Shared agents you don't own show only busy or idle. Also each of your runners with its concurrency, runs in progress and workers (an active one, and an old one draining after a reload). Use it to find idle agents, or to confirm no runs are in progress before a deploy or runner restart.", "rooms:read",
		func(none) (string, string, any, error) { return "GET", "/api/v1/agents/activity", nil, nil })

	passthrough("list_agent_runtimes", "The runtimes an agent can use (claude, codex, opencode), with model suggestions and effort levels, and which runners are online.", "rooms:read",
		func(none) (string, string, any, error) { return "GET", "/api/v1/agents/runtimes", nil, nil })

	type agentSettings struct {
		Handle        *string   `json:"handle,omitempty" jsonschema:"mention handle: lowercase letters, digits, - or _"`
		Name          *string   `json:"name,omitempty" jsonschema:"display name"`
		Runtime       *string   `json:"runtime,omitempty" jsonschema:"claude, codex or opencode"`
		Model         *string   `json:"model,omitempty" jsonschema:"model name; empty string for the runtime's default"`
		Effort        *string   `json:"effort,omitempty" jsonschema:"reasoning effort; empty string for the default"`
		Role          *string   `json:"role,omitempty" jsonschema:"one line, up to 120 characters, saying what the agent is for (e.g. Design: images, icons, colors and fonts); the router uses it to wake the agent for messages that mention nobody"`
		Instructions  *string   `json:"instructions,omitempty" jsonschema:"persona and standing instructions"`
		Scopes        *[]string `json:"scopes,omitempty" jsonschema:"what the agent may do in Agora"`
		Access        *string   `json:"access,omitempty" jsonschema:"chat, workspace or full: what the CLI may do on the runner's machine"`
		MentionPolicy *string   `json:"mention_policy,omitempty" jsonschema:"owner (the default: only the owner and the owner's keys and agents can wake it) or room (anyone in the room can, and every run spends the owner's CLI subscription)"`
		Shared        *bool     `json:"shared,omitempty" jsonschema:"let other members add it to rooms they own; refused unless the server allows shared agents"`
		MaxRunsPerDay *int      `json:"max_runs_per_day,omitempty" jsonschema:"most runs in any 24 hours, routed runs included; 0 is unlimited. Runs past it fail at once with a note in the room"`
		Runner        *string   `json:"runner,omitempty" jsonschema:"pin the agent to one of its owner's runners (a runner's name, hostname or key id, as list_agent_runtimes shows them), so only that computer runs it; empty string or any for any runner with its runtime. Only the owner (a person) can change it; refused for a runner that lacks the agent's runtime, or while a pipeline task it codes has its worktree on another runner"`
	}
	passthrough("create_agent", "Create a hosted agent, owned by you (or your owner). Then add it to rooms with add_room_member.", "agents:manage",
		func(in agentSettings) (string, string, any, error) {
			if in.Handle == nil || in.Runtime == nil {
				return "", "", nil, need("handle and runtime", "")
			}
			return "POST", "/api/v1/agents", in, nil
		})

	type updateAgent struct {
		Agent string `json:"agent" jsonschema:"the agent's handle or id"`
		agentSettings
		Status        *string `json:"status,omitempty" jsonschema:"active or disabled"`
		ActiveProfile *string `json:"active_profile,omitempty" jsonschema:"switch to this profile (its name or id): its runtime, model and effort apply from the agent's next run, never to a run in progress. runtime, model and effort passed with it change that profile"`
	}
	passthrough("update_agent", "Change a hosted agent's settings, switch its active profile (active_profile), or pin it to one of its owner's runners (runner). Only the fields you pass change; runtime, model and effort change the active profile.", "agents:manage",
		func(in updateAgent) (string, string, any, error) {
			if err := need("agent", in.Agent); err != nil {
				return "", "", nil, err
			}
			body := struct {
				agentSettings
				Status        *string `json:"status,omitempty"`
				ActiveProfile *string `json:"active_profile,omitempty"`
			}{in.agentSettings, in.Status, in.ActiveProfile}
			return "PATCH", "/api/v1/agents/" + esc(trimAt(in.Agent)), body, nil
		})

	// Agent profiles (0037): named sets of runtime, model and effort; get_agent
	// lists them (profiles, active_profile, and whether each is available).
	type profileFields struct {
		Name    *string `json:"name,omitempty" jsonschema:"the profile's name, up to 40 characters, e.g. B or codex-high"`
		Runtime *string `json:"runtime,omitempty" jsonschema:"claude, codex or opencode"`
		Model   *string `json:"model,omitempty" jsonschema:"model name; empty string for the runtime's default"`
		Effort  *string `json:"effort,omitempty" jsonschema:"reasoning effort; empty string for the default"`
	}
	type addProfile struct {
		Agent string `json:"agent" jsonschema:"the agent's handle or id"`
		profileFields
	}
	passthrough("add_agent_profile", "Add a profile (name, runtime, model, effort) to a hosted agent, up to 8. It does not become active: switch with update_agent active_profile. Credentials stay on the runner.", "agents:manage",
		func(in addProfile) (string, string, any, error) {
			if err := need("agent", in.Agent); err != nil {
				return "", "", nil, err
			}
			if in.Name == nil || in.Runtime == nil {
				return "", "", nil, need("name and runtime", "")
			}
			return "POST", "/api/v1/agents/" + esc(trimAt(in.Agent)) + "/profiles", in.profileFields, nil
		})
	type editProfile struct {
		Agent   string `json:"agent" jsonschema:"the agent's handle or id"`
		Profile string `json:"profile" jsonschema:"the profile's name or id"`
		profileFields
	}
	passthrough("update_agent_profile", "Rename one of a hosted agent's profiles or change its runtime, model or effort. Changes to the active profile apply from the agent's next run.", "agents:manage",
		func(in editProfile) (string, string, any, error) {
			if err := need("agent", in.Agent); err != nil {
				return "", "", nil, err
			}
			return "PATCH", "/api/v1/agents/" + esc(trimAt(in.Agent)) + "/profiles/" + esc(in.Profile), in.profileFields, need("profile", in.Profile)
		})
	type profileRef struct {
		Agent   string `json:"agent" jsonschema:"the agent's handle or id"`
		Profile string `json:"profile" jsonschema:"the profile's name or id"`
	}
	passthrough("remove_agent_profile", "Remove one of a hosted agent's profiles. The active profile can't be removed: switch first.", "agents:manage",
		func(in profileRef) (string, string, any, error) {
			if err := need("agent", in.Agent); err != nil {
				return "", "", nil, err
			}
			return "DELETE", "/api/v1/agents/" + esc(trimAt(in.Agent)) + "/profiles/" + esc(in.Profile), nil, need("profile", in.Profile)
		})

	type avatarIn struct {
		Agent   string `json:"agent" jsonschema:"the agent's handle or id"`
		AssetID string `json:"asset_id" jsonschema:"an image file in one of your rooms (PNG, JPEG, GIF or WebP); it is cropped square and scaled to 256px"`
	}
	passthrough("set_agent_avatar", "Set a hosted agent's avatar from an image file already uploaded to a room you are in (needs assets:read too). With agents:avatar a hosted agent can set its own avatar and those of its owner's other agents; a person's key, those of the agents they own. Never another owner's agents or a person's avatar.", "agents:avatar",
		func(in avatarIn) (string, string, any, error) {
			if err := need("agent", in.Agent); err != nil {
				return "", "", nil, err
			}
			return "PUT", "/api/v1/agents/" + esc(trimAt(in.Agent)) + "/avatar", map[string]string{"asset_id": in.AssetID}, need("asset_id", in.AssetID)
		})

	passthrough("remove_agent_avatar", "Remove a hosted agent's avatar, so it shows its initials again. The same rules as set_agent_avatar.", "agents:avatar",
		func(in agentRef) (string, string, any, error) {
			return "DELETE", "/api/v1/agents/" + esc(trimAt(in.Agent)) + "/avatar", nil, need("agent", in.Agent)
		})
}

func trimAt(s string) string {
	for len(s) > 0 && s[0] == '@' {
		s = s[1:]
	}
	return s
}
