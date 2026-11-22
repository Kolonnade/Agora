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
		Status *string `json:"status,omitempty" jsonschema:"active or disabled"`
	}
	passthrough("update_agent", "Change a hosted agent's settings. Only the fields you pass change.", "agents:manage",
		func(in updateAgent) (string, string, any, error) {
			if err := need("agent", in.Agent); err != nil {
				return "", "", nil, err
			}
			body := struct {
				agentSettings
				Status *string `json:"status,omitempty"`
			}{in.agentSettings, in.Status}
			return "PATCH", "/api/v1/agents/" + esc(trimAt(in.Agent)), body, nil
		})

	type avatarIn struct {
		Agent   string `json:"agent" jsonschema:"the agent's handle or id"`
		AssetID string `json:"asset_id" jsonschema:"an image file in one of your rooms (PNG, JPEG, GIF or WebP); it is cropped square and scaled to 256px"`
	}
	passthrough("set_agent_avatar", "Set a hosted agent's avatar from an image file already uploaded to a room.", "agents:manage",
		func(in avatarIn) (string, string, any, error) {
			if err := need("agent", in.Agent); err != nil {
				return "", "", nil, err
			}
			return "PUT", "/api/v1/agents/" + esc(trimAt(in.Agent)) + "/avatar", map[string]string{"asset_id": in.AssetID}, need("asset_id", in.AssetID)
		})
}

func trimAt(s string) string {
	for len(s) > 0 && s[0] == '@' {
		s = s[1:]
	}
	return s
}
