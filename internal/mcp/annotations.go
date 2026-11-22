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
	"read_inbox": true, "list_teams": true, "get_team_instruction": true, "list_tasks": true, "list_assets": true, "get_asset": true, "search": true,
	"list_agents": true, "get_agent": true, "list_agent_activity": true, "list_agent_runtimes": true,
	"room_git_status": true,
	"list_sessions":   true, "list_session_actions": true, "get_session_request": true,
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

// writeTools are the authenticated tools that change something or write to
// the caller's disk. Every tool must be in exactly one of readOnlyTools and
// writeTools (TestEveryToolClassified), so a new tool can't be left
// unchecked by accident.
var writeTools = map[string]bool{
	"ack":                  true,
	"add_agent_profile":    true,
	"add_room_member":      true,
	"claim_task":           true,
	"create_agent":         true,
	"create_room":          true,
	"create_room_archive":  true,
	"create_task":          true,
	"delete_asset":         true,
	"delete_message":       true,
	"delete_room":          true,
	"edit_message":         true,
	"fetch_file":           true,
	"move_task":            true,
	"move_tasks":           true,
	"open_work_room":       true,
	"pin":                  true,
	"post_message":         true,
	"remove_agent_avatar":  true,
	"remove_agent_profile": true,
	"remove_room_member":   true,
	"restore_room":         true,
	"retire_room":          true,
	"run_session_action":   true,
	"set_agent_avatar":     true,
	"set_prefs":            true,
	"set_team_instruction": true,
	"set_profile":          true,
	"unpin":                true,
	"unretire_room":        true,
	"update_agent":         true,
	"update_agent_profile": true,
	"update_pin":           true,
	"update_room":          true,
	"update_task":          true,
	"upload_asset":         true,
}
