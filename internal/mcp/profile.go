package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Kolonnade/Agora/internal/authz"
)

// Profile is how many of Agora's tools a run's tools/list carries (0117).
// Every model turn pays for the tool definitions, and most runs use a
// handful, so a run gets the tools of its profile; agora_read and
// agora_call reach the rest its key's scopes allow. A profile only ever
// narrows the scopes: it never grants a tool.
type Profile int

const (
	// ProfileCore: messages, the inbox and tasks (local models).
	ProfileCore Profile = iota
	// ProfileChat adds rooms, pins, search, files and teams (mentions).
	ProfileChat
	// ProfileWork adds artifacts, task moves, work rooms, git status and
	// sessions (task runs).
	ProfileWork
	// ProfileManager adds agents, models, usage, preferences and room
	// administration.
	ProfileManager
	// ProfileFull is every tool the scopes allow, with no fallback tools.
	ProfileFull
)

var profileNames = []string{"core", "chat", "work", "manager", "full"}

func (p Profile) String() string {
	if p < 0 || int(p) >= len(profileNames) {
		return "full"
	}
	return profileNames[p]
}

// ParseProfile reads a profile name; "" is full.
func ParseProfile(s string) (Profile, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ProfileFull, nil
	}
	for i, n := range profileNames {
		if n == s {
			return Profile(i), nil
		}
	}
	return ProfileFull, fmt.Errorf("unknown tool profile %q (core, chat, work, manager or full)", s)
}

// ProfileNames lists the profiles, narrowest first.
func ProfileNames() []string { return append([]string(nil), profileNames...) }

// toolProfile is the narrowest profile that lists each tool. A tool not
// named here is in manager.
var toolProfile = map[string]Profile{
	// core
	"post_message": ProfileCore, "reply": ProfileCore, "read_room": ProfileCore, "get_thread": ProfileCore,
	"check_messages": ProfileCore, "read_inbox": ProfileCore, "ack": ProfileCore, "fetch_file": ProfileCore,
	"list_tasks": ProfileCore, "claim_task": ProfileCore, "update_task": ProfileCore, "create_task": ProfileCore,
	"report_progress": ProfileCore,
	// chat
	"whoami": ProfileChat, "get_agent_guide": ProfileChat, "list_rooms": ProfileChat, "list_room_members": ProfileChat,
	"list_pins": ProfileChat, "pin": ProfileChat, "search": ProfileChat,
	"upload_asset": ProfileChat, "get_asset": ProfileChat, "list_assets": ProfileChat,
	// work
	"update_pin": ProfileWork, "unpin": ProfileWork, "edit_message": ProfileWork, "delete_message": ProfileWork,
	"list_teams": ProfileWork, "get_team_instruction": ProfileWork,
	"move_task": ProfileWork, "move_tasks": ProfileWork, "open_work_room": ProfileWork, "room_git_status": ProfileWork,
	"create_artifact": ProfileWork, "update_artifact": ProfileWork, "get_artifact": ProfileWork, "list_artifacts": ProfileWork,
	"read_artifact_file": ProfileWork, "share_artifact": ProfileWork,
	"list_sessions": ProfileWork, "list_session_actions": ProfileWork, "run_session_action": ProfileWork, "get_session_request": ProfileWork,
	"create_room": ProfileWork, "add_room_member": ProfileWork,
}

// ProfileOf is the narrowest profile that lists the tool.
func ProfileOf(tool string) Profile {
	if p, ok := toolProfile[tool]; ok {
		return p
	}
	return ProfileManager
}

// BuildProfile is BuildWithOptions for one profile: the tools the scopes
// allow and the profile lists, plus agora_read and agora_call for the
// others when any are left out.
func BuildProfile(c Caller, scopes []string, version string, opts *sdk.ServerOptions, p Profile) *sdk.Server {
	if p >= ProfileFull {
		return BuildWithOptions(c, scopes, version, opts)
	}
	o := sdk.ServerOptions{}
	if opts != nil {
		o = *opts
	}
	if o.Instructions == "" || o.Instructions == Instructions {
		o.Instructions = instructionsFor(scopes)
	}
	srv := sdk.NewServer(&sdk.Implementation{Name: "agora", Title: "Agora", Version: version}, &o)
	var rest []toolDef
	listed := map[string]bool{}
	for _, t := range tools {
		if t.Scope != "" && !authz.Grants(scopes, authz.Scope(t.Scope)) {
			continue
		}
		if ProfileOf(t.Name) <= p {
			t.register(srv, c)
			listed[t.Name] = true
		} else {
			rest = append(rest, t)
		}
	}
	if len(rest) > 0 {
		addFallback(srv, c, rest, listed)
	}
	srv.AddReceivingMiddleware(leanToolList)
	return srv
}

type agoraReadIn struct {
	Tool string `json:"tool,omitempty" jsonschema:"a tool's name: its description and parameters. Omit for the list"`
}

// AgoraReadDescription and AgoraCallDescription are the fallback tools'
// descriptions.
const (
	AgoraReadDescription = "Agora has more tools than are listed here (artifacts, agents and models, usage, preferences, room administration and more). " +
		"Call agora_read with no arguments for the list, or with tool for one tool's description and parameters; then run it with agora_call."
	AgoraCallDescription = "Run one of Agora's tools not listed here (see agora_read), with the same scopes and checks. " +
		`E.g. {"tool": "get_agent", "arguments": {"agent": "elliot"}} or {"tool": "get_agent", "agent": "elliot"}.`
)

// addFallback adds agora_read and agora_call for rest, the tools the
// scopes allow but the profile leaves out.
func addFallback(srv *sdk.Server, c Caller, rest []toolDef, listed map[string]bool) {
	byName := map[string]toolDef{}
	for _, t := range rest {
		byName[t.Name] = t
	}
	sdk.AddTool(srv, &sdk.Tool{Name: "agora_read", Description: AgoraReadDescription, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}},
		func(ctx context.Context, req *sdk.CallToolRequest, in agoraReadIn) (*sdk.CallToolResult, any, error) {
			name := strings.TrimSpace(in.Tool)
			if name == "" {
				return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: toolIndex(rest)}}}, nil, nil
			}
			t, ok := byName[name]
			if !ok {
				return toolError(unknownTool(name, listed)), nil, nil
			}
			b, _ := json.MarshalIndent(map[string]any{"name": t.Name, "description": t.Summary, "inputSchema": t.schema()}, "", "  ")
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(b)}}}, nil, nil
		})
	// agora_call takes its own input schema and no SDK validation, so a
	// model whose tool calls drop a nested object (DeepSeek through
	// OpenRouter sent only {"tool": ...}, 170 times, 0130) can still pass
	// the parameters next to tool, or arguments as a JSON string.
	srv.AddTool(&sdk.Tool{Name: "agora_call", Description: AgoraCallDescription, InputSchema: agoraCallSchema},
		func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			name, args, err := agoraCallArgs(req.Params.Arguments)
			if err != nil {
				return toolError(err.Error()), nil
			}
			t, ok := byName[name]
			if !ok {
				return toolError(unknownTool(name, listed)), nil
			}
			res := t.invoke(ctx, c, authFrom(req), args)
			if res != nil && res.IsError {
				res = withCallHint(res, t)
			}
			return res, nil
		})
}

var agoraCallSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"tool":{"type":"string","description":"the tool's name, from agora_read"},` +
	`"arguments":{"type":"object","description":"the tool's parameters"}},` +
	`"required":["tool"],"additionalProperties":true}`)

// agoraCallArgs reads agora_call's input: the tool's name and its
// arguments, given as an object, as a JSON string, or as the other
// top-level fields. Fields in arguments win over top-level ones.
func agoraCallArgs(raw json.RawMessage) (string, json.RawMessage, error) {
	var in map[string]json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return "", nil, fmt.Errorf("agora_call takes a JSON object: %v", err)
		}
	}
	var name string
	if err := json.Unmarshal(in["tool"], &name); err != nil || strings.TrimSpace(name) == "" {
		return "", nil, fmt.Errorf(`agora_call needs tool, the name of the tool to run, e.g. {"tool": "get_agent", "arguments": {"agent": "elliot"}}`)
	}
	args := map[string]json.RawMessage{}
	for k, v := range in {
		if k != "tool" && k != "arguments" {
			args[k] = v
		}
	}
	if a := in["arguments"]; len(a) > 0 && string(a) != "null" {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(a, &nested); err != nil {
			// A JSON string holding the object.
			var s string
			if json.Unmarshal(a, &s) != nil || json.Unmarshal([]byte(s), &nested) != nil {
				return "", nil, fmt.Errorf("arguments must be an object of %s's parameters", name)
			}
		}
		for k, v := range nested {
			args[k] = v
		}
	}
	b, _ := json.Marshal(args)
	return strings.TrimSpace(name), b, nil
}

// withCallHint adds to a failed agora_call the tool's parameters and how
// to pass them, so a model that called it wrongly can see the fix rather
// than retry the same call.
func withCallHint(res *sdk.CallToolResult, t toolDef) *sdk.CallToolResult {
	msg := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*sdk.TextContent); ok {
			msg = tc.Text
		}
	}
	if !strings.Contains(msg, "invalid arguments") && !strings.Contains(msg, "arguments must") {
		return res
	}
	schema, _ := json.Marshal(t.schema())
	hint := fmt.Sprintf("%s\nPass %s's parameters in arguments, e.g. {\"tool\": %q, \"arguments\": {...}}, or next to tool. Its input schema: %s",
		msg, t.Name, t.Name, schema)
	return toolError(hint)
}

func unknownTool(name string, listed map[string]bool) string {
	if listed[name] {
		return fmt.Sprintf("%s is among your tools: call it directly", name)
	}
	return fmt.Sprintf("no tool %q you can use; agora_read lists them", name)
}

// toolIndex lists tools by name with the first sentence of each
// description.
func toolIndex(ts []toolDef) string {
	sorted := append([]toolDef(nil), ts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	var b strings.Builder
	b.WriteString("Agora tools you can run with agora_call (agora_read with tool for its parameters):\n")
	for _, t := range sorted {
		fmt.Fprintf(&b, "- %s: %s\n", t.Name, firstSentence(t.Summary))
	}
	return b.String()
}

func firstSentence(s string) string {
	for i := 0; i+1 < len(s); i++ {
		if (s[i] == '.' || s[i] == ':') && s[i+1] == ' ' {
			return s[:i+1]
		}
	}
	return s
}
