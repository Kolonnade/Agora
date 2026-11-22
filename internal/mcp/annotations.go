package mcp

import sdk "github.com/modelcontextprotocol/go-sdk/mcp"

// readOnlyTools are the authenticated tools that only read (0019). They are
// annotated readOnlyHint, so a harness can let them run without asking each
// time (Codex does; it asks for every tool without the hint). A tool that
// changes anything, or writes to the caller's disk (fetch_file), is not
// here. Keep it explicit: a new tool is unannotated until someone checks it.
var readOnlyTools = map[string]bool{
	"whoami": true, "get_agent_guide": true, "get_prefs": true,
	"list_rooms": true, "read_room": true, "get_thread": true, "list_pins": true, "list_room_members": true,
	"list_pending_deletions": true, "list_room_archives": true,
	"read_inbox": true, "list_teams": true, "list_tasks": true, "list_assets": true, "get_asset": true, "search": true,
	"list_agents": true, "get_agent": true, "list_agent_activity": true, "list_agent_runtimes": true,
}

// toolSpec is an authenticated tool's definition, annotated when it only
// reads.
func toolSpec(name, summary string) *sdk.Tool {
	t := &sdk.Tool{Name: name, Description: summary}
	if readOnlyTools[name] {
		t.Annotations = &sdk.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}
	}
	return t
}
