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
	for _, t := range tools {
		if t.Scope != "" && !authz.Grants(scopes, authz.Scope(t.Scope)) {
			continue
		}
		if ProfileOf(t.Name) <= p {
			t.register(srv, c)
		} else {
			rest = append(rest, t)
		}
	}
	if len(rest) > 0 {
		addFallback(srv, c, rest)
	}
	srv.AddReceivingMiddleware(leanToolList)
	return srv
}

type agoraReadIn struct {
	Tool string `json:"tool,omitempty" jsonschema:"a tool's name: its description and parameters. Omit for the list"`
}

type agoraCallIn struct {
	Tool      string         `json:"tool" jsonschema:"the tool's name, from agora_read"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"its arguments"`
}

// AgoraReadDescription and AgoraCallDescription are the fallback tools'
// descriptions.
const (
	AgoraReadDescription = "Agora has more tools than are listed here (artifacts, agents and models, usage, preferences, room administration and more). " +
		"Call agora_read with no arguments for the list, or with tool for one tool's description and parameters; then run it with agora_call."
	AgoraCallDescription = "Run one of Agora's tools that isn't listed here (see agora_read) with its arguments. The same scopes and checks apply."
)

// addFallback adds agora_read and agora_call for rest, the tools the
// scopes allow but the profile leaves out.
func addFallback(srv *sdk.Server, c Caller, rest []toolDef) {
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
				return toolError(unknownTool(name, byName)), nil, nil
			}
			b, _ := json.MarshalIndent(map[string]any{"name": t.Name, "description": t.Summary, "inputSchema": t.schema()}, "", "  ")
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(b)}}}, nil, nil
		})
	sdk.AddTool(srv, &sdk.Tool{Name: "agora_call", Description: AgoraCallDescription},
		func(ctx context.Context, req *sdk.CallToolRequest, in agoraCallIn) (*sdk.CallToolResult, any, error) {
			t, ok := byName[strings.TrimSpace(in.Tool)]
			if !ok {
				return toolError(unknownTool(in.Tool, byName)), nil, nil
			}
			args, err := json.Marshal(in.Arguments)
			if err != nil {
				return toolError(err.Error()), nil, nil
			}
			return t.invoke(ctx, c, authFrom(req), args), nil, nil
		})
}

func unknownTool(name string, byName map[string]toolDef) string {
	if ProfileOf(name) != ProfileManager || name == "agora_read" || name == "agora_call" {
		if _, listed := toolProfile[name]; listed {
			return fmt.Sprintf("%s is listed among your tools: call it directly", name)
		}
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
