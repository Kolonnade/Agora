package mcp

import (
	"net/url"
	"strconv"
	"strings"
)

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

	passthrough("list_agent_activity", "What hosted agents are doing now: each of your (or your owner's) agents' state (running, queued, idle, offline or disabled), its run in progress, queued runs and why they wait, and its last run; and each runner's concurrency, runs and workers. Use it to find idle agents, or to check nothing runs before a deploy.", "rooms:read",
		func(none) (string, string, any, error) { return "GET", "/api/v1/agents/activity", nil, nil })

	// Run usage (0097).
	type usageIn struct {
		Period  string `json:"period,omitempty" jsonschema:"24h, 7d (default) or 30d; or use since/until"`
		Since   string `json:"since,omitempty" jsonschema:"start, RFC 3339 or YYYY-MM-DD"`
		Until   string `json:"until,omitempty" jsonschema:"end, RFC 3339 or YYYY-MM-DD (that day included); default now"`
		TZ      string `json:"tz,omitempty" jsonschema:"IANA time zone for dates and group_by day, default UTC"`
		Room    string `json:"room,omitempty" jsonschema:"only runs in this room (slug or id)"`
		Agent   string `json:"agent,omitempty" jsonschema:"only this agent's runs (handle)"`
		Reason  string `json:"reason,omitempty" jsonschema:"only runs woken this way: mention, reply, routed, check, assignment, continue"`
		Runtime string `json:"runtime,omitempty" jsonschema:"claude, codex or opencode"`
		Model   string `json:"model,omitempty" jsonschema:"only runs of this model"`
		Task    string `json:"task,omitempty" jsonschema:"only this task's runs (its id), those in its thread included"`
		Fresh   *bool  `json:"fresh,omitempty" jsonschema:"true: only runs that started a fresh session; false: only resumed ones"`
		GroupBy string `json:"group_by,omitempty" jsonschema:"agent, room, day, reason, runtime, model, task or fresh; default the total only"`
	}
	passthrough("get_usage", "What your (or your owner's) agents' runs cost over a period: runs, tokens, US dollars (cost_billed_usd: paid per token; cost_api_equivalent_usd: subscription runs at API prices, say API-equivalent) and averages.", "rooms:read",
		func(in usageIn) (string, string, any, error) {
			return "GET", "/api/v1/usage" + query("period", in.Period, "since", in.Since, "until", in.Until, "tz", in.TZ, "room", strings.TrimPrefix(in.Room, "#"),
				"agent", trimAt(in.Agent), "reason", in.Reason, "runtime", in.Runtime, "model", in.Model, "task", in.Task, "fresh", boolStr(in.Fresh), "group_by", in.GroupBy), nil, nil
		})

	// Schedules (0126); agents manage their own (0137).
	type schedulesIn struct {
		Agent    string `json:"agent,omitempty"`
		Room     string `json:"room,omitempty"`
		Schedule string `json:"schedule,omitempty" jsonschema:"an id: its past runs instead"`
	}
	passthrough("list_schedules", "Your agents' schedules (next run, last result), or one's past runs.", "rooms:read",
		func(in schedulesIn) (string, string, any, error) {
			if in.Schedule != "" {
				return "GET", "/api/v1/schedules/" + esc(in.Schedule) + "/history", nil, nil
			}
			return "GET", "/api/v1/schedules" + query("agent", trimAt(in.Agent), "room", strings.TrimPrefix(in.Room, "#")), nil, nil
		})

	type createScheduleIn struct {
		Agent  string   `json:"agent" jsonschema:"handle (yourself, if an agent)"`
		Room   string   `json:"room,omitempty" jsonschema:"default: this room"`
		Name   string   `json:"name"`
		Prompt string   `json:"prompt" jsonschema:"the request each run gets"`
		Times  []string `json:"times" jsonschema:"local HH:MM"`
		Days   string   `json:"days,omitempty" jsonschema:"daily, weekdays, weekends, mon-fri, mon,wed,fri"`
		TZ     string   `json:"tz,omitempty" jsonschema:"IANA; default the owner's"`
		// Restricted is set by kolo, not the agent (0162).
		Restricted bool `json:"restricted,omitempty"`
	}
	passthrough("create_schedule", "Run an agent in a room at set local times with a fixed prompt. An agent schedules only itself, when its owner asked in this run.", "",
		func(in createScheduleIn) (string, string, any, error) {
			body := map[string]any{"name": in.Name, "prompt": in.Prompt, "times": in.Times}
			if in.Restricted {
				body["restricted"] = true
			}
			for k, v := range map[string]string{"room": strings.TrimPrefix(in.Room, "#"), "days": in.Days, "tz": in.TZ} {
				if v != "" {
					body[k] = v
				}
			}
			return "POST", "/api/v1/agents/" + esc(trimAt(in.Agent)) + "/schedules", body, need("agent", in.Agent)
		})
	type updateScheduleIn struct {
		Schedule string   `json:"schedule" jsonschema:"id"`
		Name     *string  `json:"name,omitempty"`
		Prompt   *string  `json:"prompt,omitempty"`
		Times    []string `json:"times,omitempty"`
		Days     *string  `json:"days,omitempty"`
		TZ       *string  `json:"tz,omitempty"`
		Enabled  *bool    `json:"enabled,omitempty" jsonschema:"false pauses, true resumes"`
		// Restricted is set by kolo, not the agent (0162).
		Restricted bool `json:"restricted,omitempty"`
	}
	passthrough("update_schedule", "Change, pause or resume a schedule (as create_schedule).", "",
		func(in updateScheduleIn) (string, string, any, error) {
			body := map[string]any{}
			for k, v := range map[string]*string{"name": in.Name, "prompt": in.Prompt, "days": in.Days, "tz": in.TZ} {
				if v != nil {
					body[k] = *v
				}
			}
			if in.Times != nil {
				body["times"] = in.Times
			}
			if in.Enabled != nil {
				body["enabled"] = *in.Enabled
			}
			if in.Restricted {
				body["restricted"] = true
			}
			return "PATCH", "/api/v1/schedules/" + esc(in.Schedule), body, need("schedule", in.Schedule)
		})
	type scheduleRef struct {
		Schedule string `json:"schedule" jsonschema:"id"`
	}
	passthrough("delete_schedule", "Remove a schedule (as create_schedule).", "",
		func(in scheduleRef) (string, string, any, error) {
			return "DELETE", "/api/v1/schedules/" + esc(in.Schedule), nil, need("schedule", in.Schedule)
		})

	passthrough("list_agent_runtimes", "The runtimes an agent can use (claude, codex, opencode), with model suggestions and effort levels, and which runners are online.", "rooms:read",
		func(none) (string, string, any, error) { return "GET", "/api/v1/agents/runtimes", nil, nil })

	// Choosing a model (0094).
	type modelFilters struct {
		Runtime string `json:"runtime,omitempty" jsonschema:"opencode, claude or codex; default all"`
		Runner  string `json:"runner,omitempty" jsonschema:"only this runner's models (its name, hostname or key id); default all of your (or your owner's) runners"`
		Agent   string `json:"agent,omitempty" jsonschema:"only the models of the runner this agent is pinned to (its handle); all runners when it isn't pinned"`
	}
	type listModelsIn struct {
		modelFilters
		Author         string   `json:"author,omitempty" jsonschema:"who made or serves it: anthropic, openai, google, deepseek, qwen, openrouter, lmstudio…"`
		Tools          *bool    `json:"tools,omitempty" jsonschema:"true: only models that can call tools"`
		Reasoning      *bool    `json:"reasoning,omitempty" jsonschema:"true: only reasoning models; false: only others"`
		MinContext     int64    `json:"min_context,omitempty" jsonschema:"least context window in tokens, e.g. 128000"`
		MaxInputPrice  *float64 `json:"max_input_price,omitempty" jsonschema:"most US dollars per million input tokens"`
		MaxOutputPrice *float64 `json:"max_output_price,omitempty" jsonschema:"most US dollars per million output tokens"`
		Q              string   `json:"q,omitempty" jsonschema:"words that must all appear in the ID, name or author"`
		IncludeCatalog bool     `json:"include_catalog,omitempty" jsonschema:"also list OpenRouter catalogue models no runner lists yet (runnable false)"`
		Output         string   `json:"output,omitempty" jsonschema:"image: only models that output images (for image_model); text: only others"`
		Sort           string   `json:"sort,omitempty" jsonschema:"default, newest, price, context or name"`
		Limit          int      `json:"limit,omitempty" jsonschema:"models per page (default 50, max 200)"`
		Offset         int      `json:"offset,omitempty" jsonschema:"skip this many (the answer's next_offset)"`
	}
	opt := func(b *bool) string {
		if b == nil {
			return ""
		}
		return strconv.FormatBool(*b)
	}
	price := func(f *float64) string {
		if f == nil {
			return ""
		}
		if *f == 0 {
			return "0.0" // query drops "0"
		}
		return strconv.FormatFloat(*f, 'f', -1, 64)
	}
	passthrough("list_models", "Models your (or your owner's) runners can run: id (for update_agent's model), limits, prices per million tokens, tools, reasoning, runnable, runners. Use one only if runnable and tools are true; image models go in image_model.", "rooms:read",
		func(in listModelsIn) (string, string, any, error) {
			return "GET", "/api/v1/models" + query("runtime", in.Runtime, "runner", in.Runner, "agent", trimAt(in.Agent), "author", in.Author,
				"tools", opt(in.Tools), "reasoning", opt(in.Reasoning), "min_context", strconv.FormatInt(in.MinContext, 10),
				"max_input_price", price(in.MaxInputPrice), "max_output_price", price(in.MaxOutputPrice), "q", in.Q,
				"include_catalog", strconv.FormatBool(in.IncludeCatalog), "output", in.Output, "sort", in.Sort, "limit", strconv.Itoa(in.Limit), "offset", strconv.Itoa(in.Offset)), nil, nil
		})

	type getModelIn struct {
		ID string `json:"id" jsonschema:"the model's ID as list_models gives it (e.g. openrouter/~anthropic/claude-fable-latest), or an OpenRouter ID (anthropic/claude-sonnet-5.5)"`
		modelFilters
	}
	passthrough("get_model", "One model in full: list_models' fields plus OpenRouter's description, parameters, modalities and providers (price, context, limits, status, uptime, latency, throughput). For comparing a shortlist; only runnable models with tools work for an agent.", "rooms:read",
		func(in getModelIn) (string, string, any, error) {
			if err := need("id", in.ID); err != nil {
				return "", "", nil, err
			}
			segs := strings.Split(strings.Trim(strings.TrimSpace(in.ID), "/"), "/")
			for i, s := range segs {
				segs[i] = url.PathEscape(s)
			}
			return "GET", "/api/v1/models/" + strings.Join(segs, "/") + query("runtime", in.Runtime, "runner", in.Runner, "agent", trimAt(in.Agent)), nil, nil
		})

	type agentSettings struct {
		Handle        *string   `json:"handle,omitempty" jsonschema:"mention handle: lowercase letters, digits, - or _"`
		Name          *string   `json:"name,omitempty" `
		Runtime       *string   `json:"runtime,omitempty" jsonschema:"claude, codex or opencode"`
		Model         *string   `json:"model,omitempty" jsonschema:"model; empty string for the runtime's default"`
		Effort        *string   `json:"effort,omitempty" jsonschema:"reasoning effort; empty string for the default"`
		Role          *string   `json:"role,omitempty" jsonschema:"one line (120 characters) on what it is for; the router wakes it by this"`
		Instructions  *string   `json:"instructions,omitempty" jsonschema:"persona and standing instructions"`
		Scopes        *[]string `json:"scopes,omitempty" jsonschema:"what the agent may do in Agora"`
		Access        *string   `json:"access,omitempty" jsonschema:"chat, workspace or full: what the CLI may do on the runner's machine"`
		MentionPolicy *string   `json:"mention_policy,omitempty" jsonschema:"owner (default: owner, their keys and agents), owner_only (owner's own messages only) or room (anyone in the room)"`
		Shared        *bool     `json:"shared,omitempty" jsonschema:"let other members add it to their rooms"`
		ShareSteps    *bool     `json:"share_steps,omitempty" jsonschema:"let room members see its live steps (default: owner only)"`
		MaxRunsPerDay *int      `json:"max_runs_per_day,omitempty" jsonschema:"most runs in any 24 hours; 0 is unlimited"`
		ImageModel    *string   `json:"image_model,omitempty" jsonschema:"an OpenRouter image model (from list_models): adds a generate_image tool; empty string for none"`
		Runner        *string   `json:"runner,omitempty" jsonschema:"pin to one of its owner's runners (name, hostname or key id); empty string or any for any. Owner only"`
	}
	passthrough("create_agent", "Create a hosted agent, owned by you (or your owner). Then add it to rooms with add_room_member. Risky full-access setups return warnings[] with fixes: tell your owner.", "agents:manage",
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
		ActiveProfile *string `json:"active_profile,omitempty" jsonschema:"switch to this profile (name or id) from its next run; runtime, model and effort passed with it change it"`
	}
	passthrough("update_agent", "Change a hosted agent's settings, switch its active profile (active_profile), or pin it to one of its owner's runners (runner). Only the fields you pass change; runtime, model and effort change the active profile. Risky full-access setups come back as warnings[].", "agents:manage",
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
		Model   *string `json:"model,omitempty" jsonschema:"model; empty string for the runtime's default"`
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

// boolStr is a query value for an optional bool ("" when unset).
func boolStr(b *bool) string {
	if b == nil {
		return ""
	}
	return strconv.FormatBool(*b)
}

func trimAt(s string) string {
	for len(s) > 0 && s[0] == '@' {
		s = s[1:]
	}
	return s
}
