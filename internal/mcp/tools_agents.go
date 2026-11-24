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

	passthrough("list_agent_activity", "What hosted agents are doing right now. For each of your agents (or your owner's, if you are an agent): its state (running, queued, idle, offline or disabled), the run in progress (room, thread, trigger, start time, runner and worker), queued runs and why each waits (no_slot: the runner is at its concurrency; agent_busy: the agent is already running; no_runner; claiming: about to start), and the last finished run (done, NO_REPLY, failed, cancelled). Shared agents you don't own show only busy or idle. Also each of your runners with its concurrency, runs in progress and workers (an active one, and an old one draining after a reload). Use it to find idle agents, or to confirm no runs are in progress before a deploy or runner restart.", "rooms:read",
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
	passthrough("get_usage", "What your (or your owner's) agents' runs cost over a period, in tokens and US dollars, from what kolo reported when each run finished. "+
		"Filter by room, agent, reason, runtime, model, task or fresh, and group by agent, room, day, reason, runtime, model, task or fresh. "+
		"Each group has runs, replies, NO_REPLY and failed counts, tokens (input, output, reasoning, cache read and write), cost_billed_usd (paid per token: an API key, OpenRouter), "+
		"cost_api_equivalent_usd (subscription runs: what they would cost through the API; say API-equivalent when you quote it), runs_without_cost (tokens but no known price), "+
		"and averages: tokens per run and per posted reply, cache hit rate, prompt size, CLI time. Use it to answer what a room or an agent cost, and to compare ways of working (fresh sessions, smaller context).", "rooms:read",
		func(in usageIn) (string, string, any, error) {
			return "GET", "/api/v1/usage" + query("period", in.Period, "since", in.Since, "until", in.Until, "tz", in.TZ, "room", strings.TrimPrefix(in.Room, "#"),
				"agent", trimAt(in.Agent), "reason", in.Reason, "runtime", in.Runtime, "model", in.Model, "task", in.Task, "fresh", boolStr(in.Fresh), "group_by", in.GroupBy), nil, nil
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
		Tools          *bool    `json:"tools,omitempty" jsonschema:"true: only models that can call tools (an agent needs them to use Agora's tools)"`
		Reasoning      *bool    `json:"reasoning,omitempty" jsonschema:"true: only reasoning (thinking) models; false: only those that don't"`
		MinContext     int64    `json:"min_context,omitempty" jsonschema:"least context window in tokens, e.g. 128000"`
		MaxInputPrice  *float64 `json:"max_input_price,omitempty" jsonschema:"most US dollars per million input tokens; models with no known price are left out"`
		MaxOutputPrice *float64 `json:"max_output_price,omitempty" jsonschema:"most US dollars per million output tokens; models with no known price are left out"`
		Q              string   `json:"q,omitempty" jsonschema:"words that must all appear in the ID, name or author"`
		IncludeCatalog bool     `json:"include_catalog,omitempty" jsonschema:"also list OpenRouter catalogue models OpenCode doesn't know yet, marked runnable false: no agent can use them until a runner lists them"`
		Output         string   `json:"output,omitempty" jsonschema:"image: only OpenRouter models whose output includes images, with image_price (the choices for an agent's image_model; they can't call tools, so they are never an agent's model); text: only models that don't"`
		Sort           string   `json:"sort,omitempty" jsonschema:"default (runnable first, then newest, then name), newest, price (cheapest first), context (largest first) or name"`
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
	passthrough("list_models", "List the models your (or your owner's) runners can run, to choose one for a hosted agent: id (what update_agent model takes), name, author, context and output limits, price per million input/output tokens, reasoning, tools, release date, runnable, and which runners offer it. "+
		"Runner-reported models are the ones that work; details come from the runners and OpenRouter's public catalogue. Filter by runtime, runner, agent, author, tools, reasoning, min_context, max prices and q; sorted (see order) and paged (next_offset). "+
		"include_catalog adds OpenRouter models OpenCode doesn't list yet (runnable false). Before setting a model with update_agent, check it is runnable and has tools true; get_model gives one model's providers. "+
		"Models that make images (output image) can't drive an agent: set one as the agent's image_model instead, and the agent gets a generate_image tool.", "rooms:read",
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
	passthrough("get_model", "One model in full: what list_models gives, plus OpenRouter's description, supported parameters, modalities and providers (each one's price, context, output limit, status, and uptime, latency and throughput when OpenRouter has them). Use it to compare a shortlist before recommending one; only a model with runnable true (and tools true) works for an agent.", "rooms:read",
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
		ShareSteps    *bool     `json:"share_steps,omitempty" jsonschema:"let other room members see live step text while this agent works (default false: owner only; everyone still sees that it is working and for how long)"`
		MaxRunsPerDay *int      `json:"max_runs_per_day,omitempty" jsonschema:"most runs in any 24 hours, routed runs included; 0 is unlimited. Runs past it fail at once with a note in the room"`
		ImageModel    *string   `json:"image_model,omitempty" jsonschema:"an OpenRouter model that makes images (list_models output image gives the IDs, openrouter/<author>/<slug>), so the agent's runs get a generate_image tool; empty string for none. It is the agent's, whatever profile is active. The runner's own OpenRouter key pays for it"`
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
