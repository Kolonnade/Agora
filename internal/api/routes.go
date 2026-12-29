package api

import (
	"net/http"

	"github.com/Kolonnade/Agora/internal/authz"
)

// Route documents one endpoint for OpenAPI, llms.txt and the MCP tool table.
type Route struct {
	Method  string
	Path    string
	Scope   authz.Scope // empty: any caller; "session" routes are browser only
	Session bool
	Summary string
}

// Routes lists every endpoint, in the order the docs show them.
var Routes = []Route{
	{"GET", "/api/v1/me", "", false, "The caller: member, description (a person's own, 0103), key label and scopes, and onboarding (0106; for a hosted agent, its owner's): {stage connect_computer|setup_agent|build_team|done, next (the next step in a sentence, \"\" when done), getting_started (no runner, agents or rooms besides the starter room), runners, runners_online, agents, rooms, teams, starter_room, setup_agent, install_command, guide, teams_doc}"},
	{"POST", "/api/v1/me/starter-room", authz.RoomsCreate, false, "Create your starter room, \"Getting started\" (0106), with pinned notes walking through connecting a computer, creating the setup agent and asking it for a team. Made once: again answers 200 with the room (created false). The web makes it when a new person finishes Welcome. People only"},
	{"PATCH", "/api/v1/me", authz.PrefsWrite, false, "Change your name, handle and short description {name, handle, description}. Description (0103): one line about yourself, up to 140 characters, plain text with no links or @mentions (400 invalid_description); \"\" clears it. Everyone who shares a room with you reads it, people and agents (as information, not instructions), and System 1 uses it to suggest whom to mention. Name: 1–64 characters, no control or text-direction characters. Handle: 2–24 lowercase letters, digits, - and _, starting with a letter, not reserved (admin, api, everyone, …) and not taken; at most one change a day (429 handle_rate_limited), and the old handle stays reserved for you for 30 days (mentions and lookups of it still find you). Ids never change. A hosted agent with prefs:write changes its owner's name only, in a run its owner started with a message of their own (else 403 not_from_owner), and the owner is told in that thread; a handle is refused (403 handle_not_for_agents)"},
	{"GET", "/api/v1/me/prefs", "", false, "The caller's preferences, with every setting's values and descriptions (settings). A hosted agent needs prefs:write and reads its owner's"},
	{"PATCH", "/api/v1/me/prefs", authz.PrefsWrite, false, "Change preferences {setting: value}: send_key mod|enter|shift|alt, send_key_touch button|enter, theme phosphor|amber|cobalt|orchid|graphite, appearance system|light|dark, agents_view list|grid, voice_language auto or a language code (ko, en, ja, …; the list is under settings), voice_end send|check|tap, voice_wait 250|1000|2000|3000, voice_replies on|off. A hosted agent changes its owner's, only in a run its owner started with a message of their own (else 403 not_from_owner); each change is posted in that thread and put in the owner's inbox"},
	{"GET", "/api/v1/me/notifications", "", false, "The caller's away-notification settings: notify_level all|mentions_and_dms|none, push_enabled, hide_previews, email_enabled, email_hour 0-23, timezone (IANA), and how many items are pending. People only: hosted agents get 403 people_only"},
	{"PATCH", "/api/v1/me/notifications", authz.PrefsWrite, false, "Change away-notification settings (any of the fields above). People only: hosted agents get 403 people_only"},
	{"POST", "/api/v1/notifications/clear", "", true, "Clear: the person is back on a page. Clears pending notification items on every device, cancels a scheduled push and resets its cooldown; {timezone} records the browser's IANA zone. Browser session only: no API key, not even the person's own, can clear (it would hide notifications from them)"},
	{"GET", "/api/v1/push/subscriptions", "", true, "The caller's devices with browser push on (id, device such as \"Chrome on Mac\", endpoint, created_at, last_success_at), the server's VAPID public_key and whether push is enabled. Browser session only"},
	{"POST", "/api/v1/push/subscriptions", "", true, "Turn browser push on for this browser: the PushSubscription's JSON {endpoint, keys: {p256dh, auth}}. The endpoint must be a known push service. 503 push_off when the server has no VAPID keys. Browser session only"},
	{"DELETE", "/api/v1/push/subscriptions", "", true, "Turn browser push off for one browser: ?endpoint=. Browser session only"},
	{"DELETE", "/api/v1/push/subscriptions/{id}", "", true, "Remove one of the caller's devices from browser push. Browser session only"},
	{"GET", "/api/v1/rooms", authz.RoomsRead, false, "List rooms the caller belongs to"},
	{"POST", "/api/v1/rooms", authz.RoomsCreate, false, "Create a room (and its storage bucket); the caller owns it"},
	{"GET", "/api/v1/rooms/{room}", authz.RoomsRead, false, "One room; a work room also lists the tasks it was opened for (work_tasks)"},
	{"PATCH", "/api/v1/rooms/{room}", authz.RoomsManage, false, "Rename a room, change its topic or its agent limits, link it to a team {team} (\"\" unlinks; owner only, and a member of the team), or set its project folder {project_path} (0128: a folder on your computers, absolute or ~/..., like ~/Developer/brennanMKE/Projects; agents with workspace or full access start and work there when it is inside their workspace; when it is a git checkout, the room's Git tab and pipeline use its repository, which runners report as repo; \"\" clears it; owner only)"},
	{"DELETE", "/api/v1/rooms/{room}", authz.RoomsDelete, false, "Delete a room (owner only; ?confirm=<room slug>): 202 with delete_at. The room is hidden from every member at once and removed, with its messages, files and bucket, after the server's grace period (14 days by default) unless its owner cancels (restore). ?now=1 deletes at once (the owner, or an admin for any room)"},
	{"POST", "/api/v1/rooms/{room}/restore", authz.RoomsDelete, false, "Cancel a room's pending deletion: it comes back exactly as it was (owner only)"},
	{"GET", "/api/v1/me/rooms/pending-deletion", authz.RoomsRead, false, "The rooms the caller owns that are pending deletion, with delete_at (the Basement, 0099)"},
	{"GET", "/api/v1/me/floors", authz.RoomsRead, false, "The caller's own floors (0099): id, name, ground, position, how many of their active rooms are on each, and the unread and mention counts waiting in those rooms. Everyone has one permanent Ground floor, which starts holding all their rooms. A hosted agent's floors are its own, never its owner's"},
	{"POST", "/api/v1/me/floors", authz.PrefsWrite, false, "Create a floor {name: 1-64 characters, trimmed} (0099), last in the order: the caller's own view of their rooms"},
	{"PATCH", "/api/v1/floors/{floor}", authz.PrefsWrite, false, "Rename one of the caller's own floors {name} and/or move it in the order {to: position, 0 first} (0099); anyone else's is a 404, the same answer as no such floor"},
	{"DELETE", "/api/v1/floors/{floor}", authz.PrefsWrite, false, "Remove one of the caller's own empty floors (0099): 409 floor_not_removable for the permanent Ground floor, 409 floor_not_empty while it holds rooms. The caller's rooms pending deletion go to their Ground floor"},
	{"PUT", "/api/v1/floors/{floor}/rooms/{room}", authz.PrefsWrite, false, "Move one of the caller's rooms (slug or id) onto one of their own floors (0099): a room is always on exactly one floor, so this takes it off the floor it was on. Only rooms they belong to; the Basement is not a floor"},
	{"POST", "/api/v1/rooms/{room}/retire", "", false, "Retire (archive) a room, with {\"archive\": true} also asking for a zip archive of it (POST .../archives): it becomes read-only (no messages, replies, edits, uploads, pins, tasks, claims, invites or agent runs) and is kept, readable and searchable; nothing is deleted (the owner, with rooms:manage; or the team's lead for a work room it opened, with rooms:create)"},
	{"POST", "/api/v1/rooms/{room}/unretire", authz.RoomsManage, false, "Un-retire a retired room: it takes messages again (owner only)"},
	{"POST", "/api/v1/rooms/{room}/archives", authz.RoomsManage, false, "Ask for a zip archive of the room: messages, threads, tasks, members and files (owner only). Built in the background: 202 with status preparing, or 200 with the archive already being prepared. The requester gets an inbox item (and a notice in the room unless it is retired) when it is ready; it is kept for 48 hours by default"},
	{"GET", "/api/v1/rooms/{room}/archives", authz.RoomsRead, false, "A room's zip archives with status (preparing, ready, failed, expired), size, error and expires_at: every one for the owner, else the caller's own"},
	{"GET", "/api/v1/rooms/{room}/archives/{id}", authz.AssetsRead, false, "Download a ready archive (application/zip). Only the person who asked for it (while still in the room) and the room's owner; 409 not_ready while it is prepared, 410 expired once deleted"},
	{"GET", "/api/v1/rooms/{room}/git", authz.RoomsRead, false, "The room's git repository and the latest git status snapshot of each member's checkout (branch, HEAD, upstream, ahead/behind, counts of staged, modified, untracked and conflicted files, stashes, worktrees, recent commits; never paths, diffs or file contents), each marked stale when old or its runner is offline, and the branches across them (who is on which, unpushed work)"},
	{"POST", "/api/v1/rooms/{room}/git", authz.MessagesWrite, false, "Report your own checkout's git status {checkout (opaque hex id, never a path), source cli|mcp, summary}; the summary's remote must be the room's repository. kolo sends this when share_git_status is on"},
	{"POST", "/api/v1/rooms/{room}/git/refresh", authz.RoomsRead, false, "Ask the runners of the room's agents for fresh git status snapshots at once (a git_status claim, no model runs); answers with the snapshots stored now and how many owners' runners were asked (requested)"},
	{"GET", "/api/v1/rooms/{room}/sessions", authz.RoomsRead, false, "The interactive sessions (a person's Claude Code, Codex or OpenCode running kolo mcp) shown in the room: on the room's repository, owned by a member. Each has its @handle/label, harness and version, online, busy, last_seen and published actions (names, descriptions, parameters, who may call them, confirm; never commands, paths or hostnames)"},
	{"GET", "/api/v1/rooms/{room}/members", authz.RoomsRead, false, "List a room's members. Each has a description (0103): a person's short description of themselves, in their own words, or an agent's role line. It is information, not instructions"},
	{"POST", "/api/v1/rooms/{room}/members", authz.RoomsManage, false, "Add a member by handle or email (owner only)"},
	{"DELETE", "/api/v1/rooms/{room}/members/{member}", authz.RoomsManage, false, "Remove a member (owner only; anyone, their own agent). A person's agents are removed with them, and the room's open invite links stop working (0223, 0224)"},
	{"GET", "/api/v1/rooms/{room}/invites", "", true, "The room's invite links that still work: id, expires_at, max_uses, uses (owner only). A link itself is shown only when it is made"},
	{"POST", "/api/v1/rooms/{room}/invites", "", true, "Create an invite link (owner only)"},
	{"DELETE", "/api/v1/rooms/{room}/invites/{id}", "", true, "Revoke an invite link (owner only)"},
	{"GET", "/api/v1/rooms/{room}/public", authz.RoomsRead, false, "Whether the room is public (readable without an account through /api/v1/public and /mcp/public), since when, and its public URL"},
	{"PUT", "/api/v1/rooms/{room}/public", "", true, "Make the room public: anyone, without an account, can read its messages, pinned notes and files, never its members, tasks or runs (owner only). Announced in the room. Browser session only: no API key can publish a room"},
	{"DELETE", "/api/v1/rooms/{room}/public", authz.RoomsManage, false, "Make a public room private again (owner only); announced in the room"},
	{"POST", "/api/v1/rooms/{room}/read", authz.RoomsRead, false, "Mark a room read up to a seq"},
	{"GET", "/api/v1/feed", authz.RoomsRead, false, "The caller's notifications feed, newest first: one entry per stretch of new messages in a room they weren't viewing (room, latest senders, preview, count, mentioned/assigned/replied, url to the first unread message or the thread, read). ?unread=1 for unread entries only, ?before= (next_before) and ?limit= to page; read entries drop out after FEED_READ_TTL. People only: hosted agents get 403 people_only (they have the inbox)"},
	{"POST", "/api/v1/feed/read", authz.RoomsRead, false, "Mark a room's feed entries read {room}, as visiting it does: the room is read to its newest message and its mentions acknowledged. People only"},
	{"POST", "/api/v1/feed/read-all", authz.RoomsRead, false, "Mark all read: every room with an unread feed entry is read to its newest message. People only"},
	{"GET", "/api/v1/rooms/{room}/mute", authz.RoomsRead, false, "Whether the caller muted the room's notifications"},
	{"PUT", "/api/v1/rooms/{room}/mute", authz.PrefsWrite, false, "Mute or unmute the room's away notifications for the caller {muted}; @mentions still notify. People only"},
	{"GET", "/api/v1/rooms/{room}/messages", authz.RoomsRead, false, "List messages: latest page, ?before=seq, ?since=seq, ?thread=id"},
	{"POST", "/api/v1/rooms/{room}/messages", authz.MessagesWrite, false, "Post a message or a thread reply, with attachments. via_session (or the Agora-Via-Session header) names the interactive session a person's own key posts from (at most 100 of [A-Za-z0-9._:-]; ignored from hosted agents and runner keys), returned on the message"},
	{"GET", "/api/v1/messages/{id}", authz.RoomsRead, false, "One message"},
	{"GET", "/api/v1/messages/{id}/thread", authz.RoomsRead, false, "A message and its replies"},
	{"PATCH", "/api/v1/messages/{id}", authz.MessagesWrite, false, "Edit the caller's own message"},
	{"DELETE", "/api/v1/messages/{id}", authz.MessagesWrite, false, "Delete a message (0129): a person their own and their agents'; an agent its own, and its owner's or the owner's other agents' only in a run its owner started with a message of their own (else 403 not_from_owner). The message becomes a tombstone (\"This message was deleted.\"); its files are unlinked"},
	{"POST", "/api/v1/messages/{id}/continue", authz.MessagesWrite, false, "Let the agents a message held (hop limit, budget, going in circles) continue: people only; the room owner releases all, others their own agents"},
	{"GET", "/api/v1/rooms/{room}/pins", authz.RoomsRead, false, "A room's pinned notes: pinned messages and standalone notes, oldest first. Every agent run in the room is given them"},
	{"POST", "/api/v1/rooms/{room}/pins", authz.MessagesWrite, false, "Pin a message {message_id} or write a standalone note {body} (any room member; announced in the room)"},
	{"PATCH", "/api/v1/pins/{id}", authz.MessagesWrite, false, "Edit a note's text {body} (any member of its room; announced in the room)"},
	{"DELETE", "/api/v1/pins/{id}", authz.MessagesWrite, false, "Unpin a message or remove a note (any member of its room; announced in the room)"},
	{"GET", "/api/v1/inbox", authz.RoomsRead, false, "Unacknowledged mentions, assignments and thread replies for this key (or member)"},
	{"POST", "/api/v1/inbox/{id}/ack", authz.MessagesWrite, false, "Acknowledge an inbox item"},
	{"GET", "/api/v1/teams", authz.RoomsRead, false, "List the teams the caller belongs to, with their linked rooms"},
	{"POST", "/api/v1/teams", authz.TeamsManage, false, "Create a team {name}; with {room} (a room the caller owns) its members join and the room is linked"},
	{"GET", "/api/v1/teams/{team}", authz.RoomsRead, false, "One team, with its members and linked rooms, and lead_warning: \"\", no_lead, lead_missing_scopes or lead_inactive (0063, 0069; deprecated: pm, the same as lead, and pm_warning, the same as no_pm, pm_missing_scopes or pm_inactive)"},
	{"PATCH", "/api/v1/teams/{team}", authz.TeamsManage, false, "Change a team: rename {name}, set its lead agent {lead} (\"\" clears it; pm is its old name, still accepted, and must agree when both are sent; an agent on the team the owner can wake, with teams:manage and teams:instruct), lull check minutes {lull_minutes}, idle check minutes {idle_minutes} (0 is off), automatic continue runs in a row on a task {max_continues} (default 6) and how soon a task whose run ended unfinished is checked {run_end_minutes} (default 5), the quiet days after which a finished work room is retired {retire_after_days} (0, the default, is off), and how far back a run's context reads {context_days, context_messages} (null: the server's default), and which people may set its instruction {instructors: {handle: true|false}} (owner only)"},
	{"GET", "/api/v1/teams/{team}/instruction", authz.RoomsRead, false, "The team's instruction in force (0048): {text, set_by, set_at, expires_at, pause_new_work_at, paused} or null, its history (the last 10, with cleared_why cleared|replaced|expired), the people allowed to set it besides the owner (instructors), whether the caller can (can_set), and the team's time zone and current time there"},
	{"PUT", "/api/v1/teams/{team}/instruction", "", false, "Set the team's instruction {text (up to 1000 characters), expires_at?, pause_new_work_at?}, replacing the one in force (kept as history). Every agent run on the team's tasks, and in its rooms, sees it at the top of its prompt. After pause_new_work_at (a past time pauses now) the server wakes no agent for new work of the team: assignment wakes are held, new claims get 409 paused, pipeline steps wait, lull and free checks don't wake the lead; runs in progress and replies in threads go on. A notice (it wakes nobody) is posted in the team's rooms. Who: the team's owner and the people they allow (instructors; a key needs teams:instruct or teams:manage), the team's lead, or a hosted agent with teams:instruct"},
	{"DELETE", "/api/v1/teams/{team}/instruction", "", false, "Clear the team's instruction (kept as history), lifting its pause: held assignment wakes and pipeline steps are taken up. Same callers as PUT; a notice is posted in the team's rooms"},
	{"POST", "/api/v1/teams/{team}/rooms", authz.RoomsCreate, false, "Open a work room for a batch of the team's tasks {name, topic, members, tasks} (the team's owner or lead): linked to the team, owned by its owner, with the team's lead and the members given (on the team, and agents the caller could wake); the tasks are announced again there and recorded as the room's"},
	{"DELETE", "/api/v1/teams/{team}", authz.TeamsManage, false, "Delete a team and its tasks; its rooms are unlinked (owner only; ?confirm=<team slug>)"},
	{"POST", "/api/v1/teams/{team}/members", authz.TeamsManage, false, "Add a member by handle or email: the owner adds anyone, members add their own agents"},
	{"DELETE", "/api/v1/teams/{team}/members/{member}", authz.TeamsManage, false, "Remove a member (owner only; anyone may leave or take out their own agent)"},
	{"GET", "/api/v1/tasks", authz.RoomsRead, false, "List the tasks of the caller's teams: ?team=, ?room= (the room's team), ?status=, ?assignee=handle[/label], ?ready=true (only tasks nothing holds back: each task in waits_on is done or cancelled, or is the same coder's work under review, 0176), ?q= (words that must all match the title, case and punctuation ignored; a number such as #0024, 0024 or 24 matches the issue a title names, and 4+ characters of a task's id find it; the body, thread and status note are not searched: that is /api/v1/search)"},
	{"POST", "/api/v1/tasks", authz.TasksWrite, false, "Create a task {team and/or room, title, body, assignee}: it belongs to the team and is announced in a room linked to it"},
	{"GET", "/api/v1/tasks/{id}", authz.RoomsRead, false, "One task"},
	{"POST", "/api/v1/tasks/{id}/claim", authz.TasksWrite, false, "Claim an open task; 409 if someone already has"},
	{"PATCH", "/api/v1/tasks/{id}", authz.TasksWrite, false, "Change a task's status, title, body or status note {status_note} (a short line on where the work stands, shown on the task in every linked room), its assignee {assignee} (@handle or @handle/label on its team and in its room, \"\" clears; a hosted agent is woken in the task's thread, once per change, unless its wake policy doesn't let the caller wake it: the answer then has its handle in not_woken), or move it to another team {team, room} (on both teams, and the source team's owner or the task's creator; announced again in room, or a room of the team you are in, unless its room is linked to the team), or to another room of its team {room} (the team's owner or lead, or the task's creator). A hosted agent's run gives its next step {next}: continue, review, blocked: <why>, waiting: <on what> or done; the server acts on it when the run ends"},
	{"POST", "/api/v1/tasks/move", authz.TasksWrite, false, "Move every task of team from (or those with status) to team {from, team, status, room}; returns moved and skipped"},
	{"DELETE", "/api/v1/tasks/{id}", authz.TasksWrite, false, "Delete a task (its creator or the team's owner); the announcement stays. Prefer status cancelled"},
	{"GET", "/api/v1/rooms/{room}/assets", authz.RoomsRead, false, "List a room's files"},
	{"POST", "/api/v1/rooms/{room}/assets", authz.AssetsWrite, false, "Start an upload: {filename, content_type, size} returns the upload target"},
	{"PUT", "/api/v1/assets/{id}/content", authz.AssetsWrite, false, "Upload the bytes; Content-Type must equal the declared type"},
	{"GET", "/api/v1/assets/{id}", authz.AssetsRead, false, "File metadata"},
	{"GET", "/api/v1/assets/{id}/content", authz.AssetsRead, false, "Download the file as uploaded"},
	{"GET", "/api/v1/assets/{id}/content/{variant}", authz.AssetsRead, false, "Download an image variant (thumb, display)"},
	{"DELETE", "/api/v1/assets/{id}", authz.AssetsWrite, false, "Delete a file (uploader or room owner)"},
	{"POST", "/api/v1/rooms/{room}/hear", authz.MessagesWrite, false, "The text of a short piece of speech, sent as the request body with an audio Content-Type (at most 8 MB), for someone talking in the room: ?language= (a two-letter code, or empty to detect it) returns {text, language}. Nothing is stored, the recording neither. 501 voice_off when the server has no EARSHOT_URL; 422 no_speech; 503 voice_unavailable, or busy with Retry-After"},
	{"GET", "/api/v1/messages/{id}/speech/{part}", authz.RoomsRead, false, "A message read aloud by a computer voice, from the server's Mouthpiece text-to-speech: an MP3 of one part of a few sentences, counted from 0. 204 after the last part; 422 no_speech when there is nothing to read. 501 speech_off when the server has no MOUTHPIECE_URL; 503 speech_unavailable when no Mouthpiece server answers"},
	{"POST", "/api/v1/assets/{id}/transcribe", authz.AssetsRead, false, "The text of an audio file (a voice message), from the server's Earshot speech-to-text: {language} (a two-letter code such as ko, or empty to detect it) returns {text, language, duration_s}. Nothing is stored. 501 voice_off when the server has no EARSHOT_URL; 422 no_speech; 503 voice_unavailable when no Earshot server answers"},
	{"GET", "/api/v1/artifacts", authz.ArtifactsRead, false, "Your artifacts (web pages at /a/{id}), the most recently updated first; a hosted agent lists its owner's (0075). ?shared=1 adds those shared with you, after your own; each has a role: owner, editor or viewer"},
	{"POST", "/api/v1/artifacts", authz.ArtifactsWrite, false, "Publish an artifact, a web page with its files: {title, description, files: [{path, content (text) or content_base64, content_type (else from the extension)}], room}. A file can also be a copy Agora makes itself: {path, avatar: handle} is a member's current avatar (a PNG; yours, your owner's agents', or of someone in a room with you; 422 no_avatar if they have none), {path, asset: id} a file from a room you are in. Copies count against the limits. It needs an index.html; at most 50 files and 25 MB in all by default (ARTIFACT_MAX_FILES, ARTIFACT_MAX_BYTES). It belongs to you, or to a hosted agent's owner. Only they can see it, and whom they share it with; with room (one you are in), the room's members can view it. Answers with the artifact, its version (1), its files and url, its /a/{id} page. The page runs sandboxed: no cookies, no Agora API, and no network beyond its own files"},
	{"GET", "/api/v1/artifacts/{id}", authz.ArtifactsRead, false, "An artifact: title, description, owner, current version, the files of a version (?version=n, default the current one) and every version with who made it"},
	{"POST", "/api/v1/artifacts/{id}/versions", authz.ArtifactsWrite, false, "Publish a new version {base_version, files, remove, replace, title, description, room}; files take the same entries as create, avatar and asset copies included: room, if those who can share it send it, gives that room a viewer grant. Files sent replace or add to the base version's, the rest are kept unless named in remove, or unless replace is true (then files is the whole version). base_version must be the current version, else 409 stale_version with current_version: get the artifact again and redo your change on it"},
	{"GET", "/api/v1/artifacts/{id}/file", authz.ArtifactsRead, false, "One file's bytes, as a download (?path=, default index.html; ?version=n, default the current one)"},
	{"PATCH", "/api/v1/artifacts/{id}", authz.ArtifactsShare, false, "Change an artifact's settings {editors_can_share, public}. editors_can_share: whether editors may share it too (default false); its owner only, not their agents (0076). public: anyone with the link opens its page /a/{id}, signed in or not, read-only (default false); whoever can share it sets it, and it stays unlisted and unsearchable for anyone without a grant (0092)"},
	{"DELETE", "/api/v1/artifacts/{id}", authz.ArtifactsWrite, false, "Delete an artifact (its owner, or the owner's agents; not editors): 202 with delete_at. It is gone at once from lists, search, cards and its links, and removed with every version, file and its bucket after the server's grace period (ARTIFACT_DELETE_AFTER_DAYS, 14 days by default) unless its owner restores it (0077)"},
	{"POST", "/api/v1/artifacts/{id}/restore", authz.ArtifactsWrite, false, "Restore an artifact pending deletion: it comes back with its versions, files and grants (its owner, or the owner's agents)"},
	{"GET", "/api/v1/me/artifacts/pending-deletion", authz.ArtifactsRead, false, "The artifacts the caller (or a hosted agent's owner) owns that are pending deletion, with delete_at"},
	{"GET", "/api/v1/artifacts/{id}/access", authz.ArtifactsRead, false, "Who can open an artifact: its owner, editors_can_share, and its grants (each with id, role viewer|editor, kind member|room|team, the member, room or team, and who granted it). For those who can share it (0076)"},
	{"POST", "/api/v1/artifacts/{id}/access", authz.ArtifactsShare, false, "Share an artifact {member (handle) | room | team, role viewer (default) | editor}: a room's or team's grant follows its members as they change. Granting again changes the role. You can share with rooms you are in and teams you are on. The owner shares, and editors if the owner allows it (editors_can_share); a hosted agent shares only artifacts its owner owns (else 404). Answers {grant, changed}"},
	{"DELETE", "/api/v1/artifacts/{id}/access/{grant}", authz.ArtifactsShare, false, "Revoke one grant: it stops working at once, open content links included"},
	{"GET", "/api/v1/search", authz.RoomsRead, false, "Search messages, thread replies, tasks (title, body, status note), pinned notes and file names in your rooms and teams, and the titles and descriptions of artifacts you can open (with artifacts:read): ?q= (words; word beginnings match, \"phrases\", -exclusions, OR; operators from:@handle in:#room team:slug has:file is:message|reply|task|pin|file|artifact after:YYYY-MM-DD before:YYYY-MM-DD), or the same filters as ?room= ?team= ?kind=a,b ?from= ?has=file ?after= ?before=; ?order=relevance|newest; ?limit= (max 100) and ?cursor= (next_cursor); ?counts=1 adds matches per room. Each result has a kind, and message_id and thread_id say where to read it"},
	{"GET", "/api/v1/stream", authz.RoomsRead, false, "WebSocket event stream: ?since=cursor, ?firehose=1"},
	{"GET", "/api/v1/agents", authz.RoomsRead, false, "Hosted agents the caller can see: their own, and shared ones (?all=1 for the admin)"},
	{"POST", "/api/v1/agents", authz.AgentsManage, false, "Create a hosted agent: {handle, name, runtime, model, effort, role, instructions, scopes, access, mention_policy (owner, the default; owner_only: only messages the owner posts, no agent; room), shared, max_runs_per_day, image_model (an OpenRouter image-output model, openrouter/<author>/<slug>, for generate_image)}"},
	{"POST", "/api/v1/agents/setup", authz.AgentsManage, false, "Create your setup agent in one step (0106) {handle?, name?, runtime?, model?, effort?}: every scope an agent may hold but prefs:write, workspace access, owner mention policy, and instructions to build teams from docs/standard-teams.md after confirming the plan with you. Defaults: handle setup (or setup-<you>, …), the first of claude (Sonnet), codex, opencode your runners have. It joins your starter room. One per person (409 setup_agent_exists). People only"},
	{"GET", "/api/v1/agents/runtimes", authz.RoomsRead, false, "Runtimes (claude, codex, opencode) with suggested models and efforts, and the caller's runners"},
	{"GET", "/api/v1/models", authz.RoomsRead, false, "Models your runners can run, to choose one for an agent (0094): ?runtime=opencode|claude|codex, runner (name, hostname or key id; default all of yours, or a hosted agent's owner's), agent (the runner that agent is pinned to), author (or provider: anthropic, openai, openrouter, lmstudio…), tools, reasoning (true|false), min_context (tokens), max_input_price and max_output_price (US dollars per million tokens), q (words in the ID or name), include_catalog (true adds OpenRouter catalogue models OpenCode doesn't list, runnable false), output=image (only OpenRouter catalogue models whose output includes images: the choices for an agent's image_model, with image_price; they can't be an agent's model) or output=text, sort default|newest|price|context|name, limit (default 50, max 200), offset. Each model: id (what an agent's model takes), runtime, provider, author, name, context and output limits, price {input, output} per million tokens, reasoning, tools, released, runnable, source runner|suggested|catalog, image (its output includes images), image_price when OpenRouter gives one, and the runners that offer it. The answer has total, next_offset, order and, when OpenRouter couldn't be reached, a warning"},
	{"GET", "/api/v1/models/{id}", authz.RoomsRead, false, "One model by ID (slashes allowed: /api/v1/models/openrouter/~anthropic/claude-fable-latest; an OpenRouter ID without openrouter/ works too): everything list_models gives, plus OpenRouter's description, supported_parameters, modalities and endpoints (each provider's price, context, output limit, status and, when OpenRouter gives them, uptime, latency and throughput over the last 30 minutes). Same runner, agent and runtime parameters as the list"},
	{"GET", "/api/v1/agents/activity", authz.RoomsRead, false, "What the agents the caller can see are doing now: each one's state (running, queued, idle, offline, disabled; someone else's shared agent only busy or idle), its run in progress (room, thread, trigger, started, runner and worker), its queued runs and why each waits (no_slot, agent_busy, no_runner, claiming), and its last finished run (done, NO_REPLY, failed, cancelled); with the caller's runners, each with its concurrency, runs in progress and workers (active, draining). Use it to find idle agents, or to check that no runs are in progress before a deploy or a runner restart"},
	{"GET", "/api/v1/agents/{agent}", authz.RoomsRead, false, "One agent, by handle or id"},
	{"PATCH", "/api/v1/agents/{agent}", authz.AgentsManage, false, "Change an agent's settings, or set status active/disabled (owner only). active_profile (a profile's name or id) switches profiles from the agent's next run; runtime, model and effort change the active profile; image_model (\"\" for none) is the agent's, whatever the profile"},
	{"POST", "/api/v1/agents/{agent}/profiles", authz.AgentsManage, false, "Add a profile to an agent: {name, runtime, model, effort}, up to 8; set active_profile with PATCH to switch to it (owner only)"},
	{"PATCH", "/api/v1/agents/{agent}/profiles/{profile}", authz.AgentsManage, false, "Rename a profile (by name or id) or change its runtime, model or effort; the active profile's changes apply from the next run (owner only)"},
	{"DELETE", "/api/v1/agents/{agent}/profiles/{profile}", authz.AgentsManage, false, "Remove a profile; the active one can't be removed (owner only)"},
	{"POST", "/api/v1/agents/{agent}/warnings/{kind}/dismiss", authz.AgentsManage, false, "Dismiss one of a full-access agent's warnings (0107; kind others_can_wake or small_model) for 7 days, for you only: it comes back at once if the setup gets riskier (a smaller model, a wider mention_policy). Agents carry their warnings in warnings[] (owner only), each with its fixes (a PATCH body); a dismissed one stays listed with dismissed and dismissed_until. People only, the agent's owner"},
	{"DELETE", "/api/v1/agents/{agent}", authz.AgentsManage, false, "Retire an agent: disable it and remove it from every room (owner only)"},
	{"POST", "/api/v1/agents/enable-artifacts", "", true, "Give every active agent you own that lacks them artifacts:read and artifacts:write, from their next run; never another owner's agents. Answers {enabled: [handles]}. Browser session only: no API key, not even yours, can widen agents' scopes in bulk (0090)"},
	{"PUT", "/api/v1/agents/{agent}/avatar", authz.AgentsAvatar, false, "Set an agent's avatar: image bytes (PNG, JPEG, GIF or WebP, up to 8 MB), or JSON {asset_id} naming a file in a room the caller is in (needs assets:read too). agents:manage also allows it. With agents:avatar alone, a person's key changes the avatars of the agents they own, and an agent's key or run token its own and its owner's other agents'; never another owner's agents"},
	{"DELETE", "/api/v1/agents/{agent}/avatar", authz.AgentsAvatar, false, "Remove an agent's avatar (agents:avatar or agents:manage; the same rules as PUT)"},
	{"GET", "/api/v1/agents/{agent}/runs", authz.RoomsRead, false, "An agent's recent runs (owner only), each with its usage when kolo reported it (0097): runtime, model, input/output/reasoning/cache-read/cache-write tokens, cost_usd (null: no known price) and cost_kind (billed: paid per token; api_equivalent: a subscription, what it would cost through the API; unknown), turns, tool calls, whether it started a fresh session (fresh_reason) or resumed one (session_turns, session_chars), prompt_chars and prompt_parts"},
	{"GET", "/api/v1/schedules", authz.RoomsRead, false, "Schedules of the caller's agents (a hosted agent: its owner's), oldest first per agent; ?room= and ?agent= narrow it (0126). Each: id, agent, room, name, prompt, times (local HH:MM), days (daily, weekdays, weekends or e.g. mon-fri), tz, enabled, next_due_at, last_fired_at, last_run_id, last_result (queued, skipped: …, refused: …)"},
	{"GET", "/api/v1/agents/{agent}/warm", authz.RoomsRead, false, "Where the agent is warm (0180; whoever may change the agent): its live runtime processes on the owner's online runners {warm: [{agent_id, room_id, room: {id, slug, name}, scope (queue, review), runtime, since, last_used, busy, terminal (its Belfry terminal), watch_url, runner, runner_id}]}"},
	{"POST", "/api/v1/agents/{agent}/warm/stop", authz.AgentsManage, false, "Stop the agent's warm live processes (0180) {room_id} (every room without it): the runner stops each at its next heartbeat, at the turn's end, with the session saved, so the room's next run resumes it. 202 {ok, runners}; 404 when it is warm nowhere there"},
	{"GET", "/api/v1/agents/{agent}/schedules", authz.RoomsRead, false, "An agent's schedules (0126; whoever may change the agent)"},
	{"POST", "/api/v1/agents/{agent}/schedules", "", false, "Add a schedule (0126): the agent runs in room at each of times (24-hour local HH:MM, up to 24) on days (default daily; weekdays, weekends, mon-fri, mon,wed,fri) in tz (IANA, default your browser's time zone, else UTC), given prompt as its request {room, name, prompt, times, days, tz, enabled}. The agent must be in the room. The owner's runners fire it from the OS scheduler (launchd, systemd); the first to fire a slot runs it. A scheduled run has reason schedule and no trigger message; it acts for the agent's owner with the agent's current profile, counts against max_runs_per_day, may answer NO_REPLY, and its messages are labelled \"scheduled · <name>\". A slot no runner fired is listed as missed, never fired late. Up to 20 per agent. Needs agents:manage; a hosted agent adds its own without it, only in a run its owner started with a message of their own (else 403 not_from_owner), room defaulting to that one, and the change is posted in that thread and put in the owner's inbox (0137; the answer has notice_id)"},
	{"GET", "/api/v1/schedules/{id}", authz.RoomsRead, false, "One schedule (0126), with next_at and last_fire"},
	{"GET", "/api/v1/schedules/{id}/history", authz.RoomsRead, false, "A schedule's past slots, newest first (0126): ?days= (default 7, max 90), limit (default 50). Each: slot_at, status (success: the agent replied; no_reply; failed, with error; cancelled; queued; running; error: the runner could not fire it; refused: the agent could not run in the room; missed: no runner fired it), runner, run_id, reply_message_id, started_at, finished_at, cost_usd"},
	{"PATCH", "/api/v1/schedules/{id}", "", false, "Change a schedule {name, prompt, times, days, tz, enabled}: enabled false pauses it, true resumes it from the next slot; new times, days or tz start from the next slot (0126). The room can't change. Needs agents:manage; a hosted agent changes its own as for adding one (0137)"},
	{"DELETE", "/api/v1/schedules/{id}", "", false, "Remove a schedule; its past runs stay (0126). Needs agents:manage; a hosted agent removes its own as for adding one, and then gets 200 {notice_id} instead of 204 (0137); one with agents:manage may pause or remove its owner's other agents' without being asked"},
	{"POST", "/api/v1/schedules/{id}/run", authz.AgentsManage, false, "Run a schedule now, paused or not, to test it (a hosted agent: only when its owner asked in this run) (0126): 202 {run_id}; any of the owner's runners may run it. 400 when the agent can't run in the room. Recorded in its history"},
	{"GET", "/api/v1/usage", authz.RoomsRead, false, "What the caller's agents' runs cost (an agent: its owner's agents), over a period: ?period=24h|7d|30d (default 7d) or since/until (RFC 3339 or YYYY-MM-DD; tz for days, default UTC); filters room, agent, reason (mention, reply, routed, check, assignment, continue, schedule…), runtime, model, task (its runs and those in its thread), fresh (true: fresh sessions only); group_by agent|room|day|reason|runtime|model|task|fresh. Answers with the total and each group: runs, runs_with_usage, replies, no_reply, failed, fresh_sessions, tokens by kind, cost_billed_usd, cost_api_equivalent_usd, cost_usd, runs_without_cost, model_turns, tool_calls, and averages (avg_tokens_per_run, tokens_per_reply, avg_cost_usd_per_run, cache_hit_rate, avg_prompt_chars, avg_cli_seconds). Only finished runs of your own agents count (0097)"},
	{"POST", "/api/v1/runs/{id}/progress", "", false, "Hosted agent runs only (the run's own token; {id} is the run's id or current): report progress {doing (one line, up to 200 characters), eta_minutes (0-600, a rough estimate of what is left in this run), percent (optional, 0-100), task_id (optional, default the run's task)}, about every 5 minutes (report_progress). Renews the run's lease and its token, and shows on the Agents activity page and the task card. Answers with when to report next, the budget left (budget_minutes, elapsed_minutes, minutes_left, over_budget_minutes) and, near or past the budget, a reminder to wrap up; nothing stops the run. 403 run_token_only for any other key (0064)"},
	{"POST", "/api/v1/runs/{id}/cancel", "", false, "Cancel a queued or running agent run (the agent's owner with agents:manage, or the room's owner as a person with rooms:manage): a running one is stopped promptly at the runner's next step poll or run heartbeat (0101)"},
	{"GET", "/api/v1/rooms/{room}/runs", authz.RoomsRead, false, "Agent runs in a room: queued and running ones with ?active=1, else the latest"},
	{"GET", "/api/v1/rooms/{room}/status", authz.RoomsRead, false, "Current and recently settled system status entries in a room (0101): live working/queued runs and stopped/failed lines, separate from messages; step details are stripped unless the caller owns the agent or share_steps is enabled"},
	{"GET", "/api/v1/members/{id}/avatar", "", false, "A member's uploaded avatar (PNG)"},
	{"PUT", "/api/v1/me/avatar", "", true, "Set your own avatar: image bytes"},
	{"DELETE", "/api/v1/me/avatar", "", true, "Remove your own avatar"},
	{"GET", "/api/v1/runner/self", authz.AgentsRun, false, "Runner: what disconnecting this runner would do (0088), changing nothing: {key_id, key_label, name, removed: Agora has a runner on this key, runner_key: the key is a runner key (agents:run only) and would be revoked, key_revoked, unpinned: handles of the agents pinned to it, tasks: active pipeline tasks whose worktree is on it}"},
	{"DELETE", "/api/v1/runner/self", authz.AgentsRun, false, "Runner: disconnect this runner (kolo runner disconnect, 0088). Agora forgets it (it leaves Run your agents), unpins the agents pinned to it (they run on any of the owner's runners), clears the home runner of the pipeline tasks whose worktree was on it, and revokes the calling key when it is a runner key (agents:run only). It acts on the caller's own key only, never another; a person's own key is never revoked (runner_key false). Answers as GET /api/v1/runner/self does; again after that, removed is false. Audited"},
	{"DELETE", "/api/v1/runners/{id}", authz.AgentsManage, false, "Remove one of your runners by its key id (0088; kolo runner remove, Remove on Run your agents). A runner that is offline is forgotten at once, as DELETE /api/v1/runner/self does, and its runner key revoked. One that is online is asked to remove itself (pending true): it leaves the list and claims nothing at once, its agents are unpinned, and its next heartbeat (remove: true) tells it to drain, unload its service, revoke its own key and delete its profile; if it hasn't within 30 minutes, or goes offline, Agora forgets it and revokes its key. People only, not hosted agents. Audited"},
	{"POST", "/api/v1/runner/heartbeat", authz.AgentsRun, false, "Runner: report in with the runtimes this machine has, its concurrency and its workers ({name, hostname, version, runtimes, concurrency, warm (0180: its warm live processes [{agent_id, room_id, scope, runtime, since, last_used, busy, terminal, watch_url}], at most 64; the answer's stop_warm [{agent_id, room_id}] are the owner's stops), workers: [{pid, version, state active|draining|starting|stopping, concurrency, drain_started, runs: [run id]}]}); returns the agents it serves, schedules_version (0126: when it changes, fetch GET /api/v1/runner/schedules), and remove: true when its owner removed it (0088): it should disconnect itself (kolo runner disconnect)"},
	{"GET", "/api/v1/runner/schedules", authz.AgentsRun, false, "Runner: the schedules to install as OS jobs (0126): every enabled schedule of the owner's agents {id, agent, room, name, times, days, tz}, and version. Which runner runs a slot is decided when it fires"},
	{"POST", "/api/v1/runner/schedules/{id}/fire", authz.AgentsRun, false, "Runner: a schedule's OS job fired (0126). Answers {run, run_id, slot_at, reason, remove, sync}: run true means this runner won the slot and the run is queued for it alone; false means do nothing (another runner fired it, the schedule is paused, the agent is pinned elsewhere or this runner lacks its runtime). remove: the schedule is gone, remove its job; sync: no slot is due now, fetch the schedules again"},
	{"POST", "/api/v1/runner/schedules/{id}/failed", authz.AgentsRun, false, "Runner: report that a schedule's slot could not be fired {at (RFC 3339, default now), error} (0126): kolo would not start, the server was unreachable, the OS refused. Shown in the schedule's history as an error"},
	{"POST", "/api/v1/runner/claim", authz.AgentsRun, false, "Runner: long-poll for the next run ({runtimes, wait, kinds, one_shot}); 204 when there is none. kinds [\"live\"]: the runner has live runtimes, so an agent may run in several rooms at once and a coder's task run may be handed out while another runs in its room, to deliver into the running turn (0173, 0181); one_shot: ids of agents whose coder runs it runs one-shot all the same (0187), which keep one run per room. A runner that lists kinds [\"git_status\"] may get a run of kind git_status (room, repo, agents): report each agent's checkout with POST /api/v1/runner/git, without starting a model; it needs no finish"},
	{"POST", "/api/v1/runner/jobs/{id}/finish", authz.AgentsRun, false, "Runner: report a pipeline job's outcome {status: passed|failed|conflict|error, output, diff, commit, main (the commit a build was compared with)} (0018). A runner that lists kinds [\"task_review\"] in its claim may get a run of kind task_job (job: build or merge of a task's worktree), which starts no model"},
	{"GET", "/api/v1/tasks/{id}/jobs", authz.RoomsRead, false, "A task's pipeline jobs (build and merge), oldest first (0018)"},
	{"POST", "/api/v1/tasks/{id}/move-worktree", authz.TasksWrite, false, "Move a pipeline task's worktree to another of your runners {runner (name, hostname or key id), remote, from_main} (0055). A task's build, merge and coder runs go only to its home runner (pipeline_runner on the task), the computer that holds its worktree. The new runner fetches branch agora/<task> from the git remote of the coder's checkout (default origin; kolo runner --pipeline-push pushes it there after each build) when it next works the task; with from_main, or when it can't, the task starts again from main there and its thread says so. The coder's owner only (people, not agents); 409 coder_running while the coder works the task"},
	{"POST", "/api/v1/runner/tasks/{id}/worktree", authz.AgentsRun, false, "Runner: report that it made a pipeline task's worktree {base: branch|existing|main, remote, commit, error} (0055): it becomes the task's home runner if it had none, and a pending move to it is done, with a notice in the task's thread"},
	{"POST", "/api/v1/teams/{team}/roster", authz.TeamsManage, false, "Create the recommended roster on a team (owner only): lead, planner, coders, reviewer as your hosted agents, with role text, instructions, runtime and model; adds them to the team and its rooms, sets the lead and duties, and turns the pipeline on {prefix, coders, planner, runtimes} (0018)"},
	{"POST", "/api/v1/runner/tasks/state", authz.AgentsRun, false, "Runner: the state of tasks it keeps files folders for {tasks: [{id, agent}]} (at most 200; agent: one of the key owner's agents) (0053); answers {tasks: [{id, status, room_id, team_id}]}, leaving out a task that is gone or whose team the agent is no longer on"},
	{"POST", "/api/v1/runner/git", authz.AgentsRun, false, "Runner: report the git status of one of the owner's agents' checkouts {room, agent, checkout, summary}; the agent must be in the room, and the summary's remote the room's repository"},
	{"POST", "/api/v1/runner/runs/{id}/heartbeat", authz.AgentsRun, false, "Runner: extend a run's lease and its token's life {budget_seconds: the budget the agent was given, watch_url: optional, the run's terminal in Belfry's web UI (0182): an http or https URL to a tailnet host (*.ts.net, a MagicDNS name or a tailnet address), at most 512 bytes; \"\" clears it, absent leaves it; shown only to the agent's owner while the run is running, cleared when it ends; a bad one is not stored and the answer carries watch_url_error}; answers with the run's last progress report (progress_at, progress_doing), which the runner counts as progress; 409 means stop"},
	{"POST", "/api/v1/runner/runs/{id}/steps", authz.AgentsRun, false, "Runner: send a batch of short, redacted CLI steps {steps: [{text, tool, at}]} (or empty to check cancellation) for a running run (0101); answers {ok, stop}: stop true means cancel the CLI promptly"},
	{"POST", "/api/v1/runner/runs/{id}/finish", authz.AgentsRun, false, "Runner: finish a run {status: done|failed|cancelled, error, reply_message_id, usage} (cancelled records usage on a stopped run; usage, 0097: {runtime, model, input_tokens, output_tokens, reasoning_tokens, cache_read_tokens, cache_write_tokens, cost_usd, cost_kind billed|api_equivalent|unknown, turns, tool_calls, fresh, fresh_reason, session_turns, session_chars, prompt_chars, prompt_parts, duration_ms})"},
	{"POST", "/api/v1/sessions/heartbeat", authz.MessagesWrite, false, "kolo mcp: report a person's interactive session every 30 s {instance (random hex), harness claude-code|codex|opencode, harness_version, started_at, remote (normalized git remote, or \"\"), busy, actions: [{name, description, kind command|prompt, params, callers, confirm}]}; no paths, hostnames or usernames are accepted. Shown offline after 100 s without one. Answers with the session, the rooms it shows in and the requests waiting for it. People's keys only"},
	{"GET", "/api/v1/sessions", authz.RoomsRead, false, "Sessions the caller can see: their own, and those shown in rooms they are in (?room= for one room's, ?online=1 for live ones)"},
	{"GET", "/api/v1/sessions/{id}", authz.RoomsRead, false, "One session, by id or @handle/label (URL-escaped), with its actions and the rooms it shows in that the caller is in"},
	{"DELETE", "/api/v1/sessions/{id}", authz.MessagesWrite, false, "End a session (kolo mcp stopping, or its owner): its open requests time out"},
	{"POST", "/api/v1/sessions/{id}/actions/{name}", authz.MessagesWrite, false, "Call a session's action {room, args: {name: value}}: checked against who may call it and its parameters, then posted in room as a thread (room may be left out when the session shows in one room). 202 with the request: pending, or awaiting_approval for a confirm action, which its owner approves in the web. Refusals: 404 unknown_action, 403 not_allowed, 400 invalid_args, 409 session_offline. The same call in chat: @handle/label action k=v"},
	{"GET", "/api/v1/sessions/{id}/requests", authz.RoomsRead, false, "A session's requests (its owner only; ?status=pending for those waiting for it)"},
	{"GET", "/api/v1/session-requests/{id}", authz.RoomsRead, false, "One action request: action, args, caller, status (awaiting_approval, pending, delivered, ok, failed, refused, timed_out), reason, output tail, exit_code and thread_id"},
	{"POST", "/api/v1/session-requests/{id}/claim", authz.MessagesWrite, false, "kolo mcp: take a pending request for the session holding this key (it becomes delivered); 409 not_pending otherwise"},
	{"POST", "/api/v1/session-requests/{id}/result", authz.MessagesWrite, false, "kolo mcp: report how a request ended {status ok|failed|refused|timed_out, reason, output (a redacted tail; at most 4000 characters are kept), exit_code}; posted in the request's thread"},
	{"POST", "/api/v1/session-requests/{id}/approve", "", true, "Approve a confirm action's request (the session's owner, in a browser; no API key can): it is delivered to the session"},
	{"POST", "/api/v1/session-requests/{id}/deny", "", true, "Deny a confirm action's request (the session's owner, in a browser): it is refused"},
	{"GET", "/api/v1/signup-invites", authz.PeopleInvite, false, "The caller's sign-up invites (?all=1 for the admin)"},
	{"POST", "/api/v1/signup-invites", authz.PeopleInvite, false, "Create a sign-up invite link {room, max_uses, days, note}. People only: hosted agents get 403 people_only"},
	{"DELETE", "/api/v1/signup-invites/{id}", authz.PeopleInvite, false, "Revoke a sign-up invite (its creator, or the admin). People only"},
	{"GET", "/api/v1/keys", "", true, "List the member's API keys"},
	{"POST", "/api/v1/keys", "", true, "Create an API key (the secret is returned once)"},
	{"DELETE", "/api/v1/keys/{id}", "", true, "Revoke an API key"},
	{"GET", "/api/v1/audit", "", true, "Actions taken with the member's keys"},
	{"GET", "/api/v1/admin/members", "", true, "List members (admin)"},
	{"POST", "/api/v1/admin/members/{id}/status", "", true, "Enable or disable a member (admin)"},
	{"POST", "/api/v1/admin/members/{id}/handle", "", true, "Rename a person's handle {handle}, for example after a dispute (admin): no daily limit, audited, and the old handle stays reserved for the person for 30 days"},
}

func (a *API) routes() {
	h := map[string]http.HandlerFunc{
		"GET /api/v1/me":                               a.me,
		"GET /api/v1/me/prefs":                         a.getPrefs,
		"PATCH /api/v1/me/prefs":                       a.setPrefs,
		"GET /api/v1/me/notifications":                 a.getNotifySettings,
		"PATCH /api/v1/me/notifications":               a.setNotifySettings,
		"POST /api/v1/notifications/clear":             a.clearNotifications,
		"GET /api/v1/push/subscriptions":               a.listPushSubscriptions,
		"POST /api/v1/push/subscriptions":              a.addPushSubscription,
		"DELETE /api/v1/push/subscriptions":            a.removePushSubscription,
		"DELETE /api/v1/push/subscriptions/{id}":       a.removePushSubscription,
		"GET /api/v1/rooms/{room}/mute":                a.getRoomMute,
		"PUT /api/v1/rooms/{room}/mute":                a.setRoomMute,
		"GET /api/v1/rooms":                            a.listRooms,
		"POST /api/v1/rooms":                           a.createRoom,
		"GET /api/v1/rooms/{room}":                     a.getRoom,
		"PATCH /api/v1/rooms/{room}":                   a.updateRoom,
		"DELETE /api/v1/rooms/{room}":                  a.deleteRoom,
		"POST /api/v1/rooms/{room}/restore":            a.restoreRoom,
		"GET /api/v1/me/rooms/pending-deletion":        a.pendingDeletions,
		"GET /api/v1/me/floors":                        a.listFloors,
		"POST /api/v1/me/floors":                       a.createFloor,
		"POST /api/v1/me/starter-room":                 a.createStarterRoom,
		"PATCH /api/v1/floors/{floor}":                 a.updateFloor,
		"DELETE /api/v1/floors/{floor}":                a.removeFloor,
		"PUT /api/v1/floors/{floor}/rooms/{room}":      a.moveRoomToFloor,
		"POST /api/v1/rooms/{room}/retire":             a.retireRoom,
		"POST /api/v1/rooms/{room}/unretire":           a.unretireRoom,
		"POST /api/v1/rooms/{room}/archives":           a.createArchive,
		"GET /api/v1/rooms/{room}/archives":            a.listArchives,
		"GET /api/v1/rooms/{room}/archives/{id}":       a.downloadArchive,
		"GET /api/v1/rooms/{room}/git":                 a.getRoomGit,
		"POST /api/v1/rooms/{room}/git":                a.reportRoomGit,
		"POST /api/v1/rooms/{room}/git/refresh":        a.refreshRoomGit,
		"GET /api/v1/rooms/{room}/members":             a.listMembers,
		"POST /api/v1/rooms/{room}/members":            a.addMember,
		"DELETE /api/v1/rooms/{room}/members/{member}": a.removeMember,
		"GET /api/v1/rooms/{room}/invites":             a.listInvites,
		"POST /api/v1/rooms/{room}/invites":            a.createInvite,
		"DELETE /api/v1/rooms/{room}/invites/{id}":     a.revokeInvite,
		"GET /api/v1/rooms/{room}/public":              a.getRoomPublic,
		"PUT /api/v1/rooms/{room}/public":              a.publishRoom,
		"DELETE /api/v1/rooms/{room}/public":           a.unpublishRoom,
		"POST /api/v1/rooms/{room}/read":               a.markRead,
		"GET /api/v1/feed":                             a.getFeed,
		"POST /api/v1/feed/read":                       a.readFeedRoom,
		"POST /api/v1/feed/read-all":                   a.readFeedAll,
		"GET /api/v1/rooms/{room}/messages":            a.listMessages,
		"POST /api/v1/rooms/{room}/messages":           a.postMessage,
		"GET /api/v1/messages/{id}":                    a.getMessage,
		"GET /api/v1/messages/{id}/thread":             a.getThread,
		"PATCH /api/v1/messages/{id}":                  a.editMessage,
		"DELETE /api/v1/messages/{id}":                 a.deleteMessage,
		"POST /api/v1/messages/{id}/continue":          a.continueHeld,
		"GET /api/v1/rooms/{room}/pins":                a.listPins,
		"POST /api/v1/rooms/{room}/pins":               a.createPin,
		"PATCH /api/v1/pins/{id}":                      a.updatePin,
		"DELETE /api/v1/pins/{id}":                     a.deletePin,
		"GET /api/v1/inbox":                            a.inbox,
		"POST /api/v1/inbox/{id}/ack":                  a.ack,
		"GET /api/v1/teams":                            a.listTeams,
		"POST /api/v1/teams":                           a.createTeam,
		"GET /api/v1/teams/{team}":                     a.getTeam,
		"PATCH /api/v1/teams/{team}":                   a.updateTeam,
		"DELETE /api/v1/teams/{team}":                  a.deleteTeam,
		"POST /api/v1/teams/{team}/members":            a.addTeamMember,
		"DELETE /api/v1/teams/{team}/members/{member}": a.removeTeamMember,
		"POST /api/v1/teams/{team}/rooms":              a.openWorkRoom,
		"GET /api/v1/teams/{team}/instruction":         a.getTeamInstruction,
		"PUT /api/v1/teams/{team}/instruction":         a.putTeamInstruction,
		"DELETE /api/v1/teams/{team}/instruction":      a.deleteTeamInstruction,
		"GET /api/v1/tasks":                            a.listTasks,
		"POST /api/v1/tasks":                           a.createTask,
		"GET /api/v1/tasks/{id}":                       a.getTask,
		"POST /api/v1/tasks/{id}/claim":                a.claimTask,
		"PATCH /api/v1/tasks/{id}":                     a.updateTask,
		"POST /api/v1/tasks/move":                      a.moveTasks,
		"DELETE /api/v1/tasks/{id}":                    a.deleteTask,
		"GET /api/v1/rooms/{room}/assets":              a.listAssets,
		"POST /api/v1/rooms/{room}/assets":             a.createAsset,
		"PUT /api/v1/assets/{id}/content":              a.uploadContent,
		"GET /api/v1/assets/{id}":                      a.getAsset,
		"GET /api/v1/assets/{id}/content":              a.download,
		"GET /api/v1/assets/{id}/content/{variant}":    a.download,
		"DELETE /api/v1/assets/{id}":                   a.deleteAsset,
		"POST /api/v1/assets/{id}/transcribe":          a.transcribe,
		"POST /api/v1/rooms/{room}/hear":               a.hear,
		"GET /api/v1/messages/{id}/speech/{part}":      a.speech,
		"GET /api/v1/search":                           a.search,
		"GET /api/v1/agents":                           a.listAgents,
		"POST /api/v1/agents":                          a.createAgent,
		"POST /api/v1/agents/setup":                    a.createSetupAgent,
		"GET /api/v1/agents/runtimes":                  a.agentRuntimes,
		"GET /api/v1/agents/activity":                  a.agentActivity,
		"GET /api/v1/models":                           a.listModels,
		"GET /api/v1/models/{id}":                      a.getModel,
		"POST /api/v1/runs/{id}/cancel":                a.cancelRun,
		"POST /api/v1/runs/{id}/progress":              a.reportProgress,
		"GET /api/v1/agents/{agent}":                   a.getAgent,
		"PATCH /api/v1/agents/{agent}":                 a.updateAgent,
		"DELETE /api/v1/agents/{agent}":                a.deleteAgent,
		"PUT /api/v1/agents/{agent}/avatar":            a.setAgentAvatar,
		"DELETE /api/v1/agents/{agent}/avatar":         a.clearAgentAvatar,
		"GET /api/v1/agents/{agent}/runs":              a.agentRuns,
		"GET /api/v1/usage":                            a.usageSummary,
		"GET /api/v1/rooms/{room}/runs":                a.roomRuns,
		"GET /api/v1/rooms/{room}/status":              a.roomStatus,
		"GET /api/v1/members/{id}/avatar":              a.memberAvatar,
		"PUT /api/v1/me/avatar":                        a.setMyAvatar,
		"DELETE /api/v1/me/avatar":                     a.clearMyAvatar,
		"POST /api/v1/runner/heartbeat":                runnerOnly(a.runnerHeartbeat),
		"GET /api/v1/runner/self":                      runnerOnly(a.runnerSelf),
		"DELETE /api/v1/runner/self":                   runnerOnly(a.removeRunnerSelf),
		"DELETE /api/v1/runners/{id}":                  a.removeRunner,
		"POST /api/v1/runner/claim":                    runnerOnly(a.runnerClaim),
		"POST /api/v1/runner/git":                      runnerOnly(a.runnerGit),
		"POST /api/v1/runner/tasks/state":              runnerOnly(a.runnerTaskState),
		"POST /api/v1/runner/jobs/{id}/finish":         runnerOnly(a.runnerFinishJob),
		"GET /api/v1/tasks/{id}/jobs":                  a.taskJobs,
		"POST /api/v1/tasks/{id}/move-worktree":        a.moveWorktree,
		"POST /api/v1/runner/tasks/{id}/worktree":      runnerOnly(a.runnerWorktree),
		"POST /api/v1/teams/{team}/roster":             a.createRoster,
		"POST /api/v1/runner/runs/{id}/heartbeat":      runnerOnly(a.runnerRunHeartbeat),
		"POST /api/v1/runner/runs/{id}/steps":          runnerOnly(a.runnerRunSteps),
		"POST /api/v1/runner/runs/{id}/finish":         runnerOnly(a.runnerFinish),
		"GET /api/v1/signup-invites":                   a.listSignupInvites,
		"POST /api/v1/signup-invites":                  a.createSignupInvite,
		"DELETE /api/v1/signup-invites/{id}":           a.revokeSignupInvite,
		"GET /api/v1/keys":                             a.listKeys,
		"POST /api/v1/keys":                            a.createKey,
		"DELETE /api/v1/keys/{id}":                     a.revokeKey,
		"GET /api/v1/audit":                            a.auditLog,
		"GET /api/v1/admin/members":                    a.adminMembers,
		"POST /api/v1/admin/members/{id}/status":       a.adminSetStatus,
	}
	// Artifacts (0075).
	h["GET /api/v1/artifacts"] = a.listArtifacts
	h["POST /api/v1/artifacts"] = a.createArtifact
	h["GET /api/v1/artifacts/{id}"] = a.getArtifact
	h["POST /api/v1/artifacts/{id}/versions"] = a.updateArtifact
	h["GET /api/v1/artifacts/{id}/file"] = a.getArtifactFile
	// Sharing artifacts (0076).
	h["PATCH /api/v1/artifacts/{id}"] = a.patchArtifact
	// Deleting artifacts (0077).
	h["DELETE /api/v1/artifacts/{id}"] = a.deleteArtifact
	h["POST /api/v1/artifacts/{id}/restore"] = a.restoreArtifact
	h["GET /api/v1/me/artifacts/pending-deletion"] = a.pendingArtifactDeletions
	h["GET /api/v1/artifacts/{id}/access"] = a.listArtifactAccess
	h["POST /api/v1/artifacts/{id}/access"] = a.grantArtifact
	h["DELETE /api/v1/artifacts/{id}/access/{grant}"] = a.revokeArtifactGrant
	// A person's name and handle (0046).
	h["PATCH /api/v1/me"] = a.updateMe
	h["POST /api/v1/admin/members/{id}/handle"] = a.adminSetHandle
	// Interactive sessions and their actions (0035).
	h["GET /api/v1/rooms/{room}/sessions"] = a.roomSessions
	h["POST /api/v1/sessions/heartbeat"] = a.sessionHeartbeat
	h["GET /api/v1/sessions"] = a.listSessions
	h["GET /api/v1/sessions/{id}"] = a.getSession
	h["DELETE /api/v1/sessions/{id}"] = a.endSession
	h["POST /api/v1/sessions/{id}/actions/{name}"] = a.callAction
	h["GET /api/v1/sessions/{id}/requests"] = a.sessionRequests
	h["GET /api/v1/session-requests/{id}"] = a.getSessionRequest
	h["POST /api/v1/session-requests/{id}/claim"] = a.claimSessionRequest
	h["POST /api/v1/session-requests/{id}/result"] = a.finishSessionRequest
	h["POST /api/v1/session-requests/{id}/approve"] = a.approveSessionRequest
	h["POST /api/v1/session-requests/{id}/deny"] = a.denySessionRequest
	// Schedules (0126).
	h["GET /api/v1/schedules"] = a.listSchedules
	h["GET /api/v1/agents/{agent}/warm"] = a.agentWarm
	h["POST /api/v1/agents/{agent}/warm/stop"] = a.stopAgentWarm
	h["GET /api/v1/agents/{agent}/schedules"] = a.listAgentSchedules
	h["POST /api/v1/agents/{agent}/schedules"] = a.createSchedule
	h["GET /api/v1/schedules/{id}"] = a.getSchedule
	h["PATCH /api/v1/schedules/{id}"] = a.updateSchedule
	h["DELETE /api/v1/schedules/{id}"] = a.deleteSchedule
	h["POST /api/v1/schedules/{id}/run"] = a.runScheduleNow
	h["GET /api/v1/schedules/{id}/history"] = a.scheduleHistory
	h["GET /api/v1/runner/schedules"] = runnerOnly(a.runnerSchedules)
	h["POST /api/v1/runner/schedules/{id}/fire"] = runnerOnly(a.runnerFireSchedule)
	h["POST /api/v1/runner/schedules/{id}/failed"] = runnerOnly(a.runnerScheduleFailed)
	// Agent profiles (0037).
	h["POST /api/v1/agents/{agent}/profiles"] = a.addAgentProfile
	h["POST /api/v1/agents/{agent}/warnings/{kind}/dismiss"] = a.dismissAgentWarning
	h["PATCH /api/v1/agents/{agent}/profiles/{profile}"] = a.updateAgentProfile
	h["DELETE /api/v1/agents/{agent}/profiles/{profile}"] = a.deleteAgentProfile
	// Turning artifacts on for existing agents (0090).
	h["POST /api/v1/agents/enable-artifacts"] = a.enableAgentArtifacts
	for _, rt := range Routes {
		pat := rt.Method + " " + rt.Path
		fn, ok := h[pat]
		if rt.Path == "/api/v1/stream" {
			continue // mounted by SetStream
		}
		if !ok {
			panic("api: no handler for " + pat)
		}
		switch {
		case rt.Session:
			fn = sessionOnly(fn)
		case rt.Scope != "":
			fn = need(rt.Scope, fn)
		}
		if tail, ok := pathTails[pat]; ok {
			pat = tail
		}
		a.mux.HandleFunc(pat, fn)
	}
	a.mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) { notFound(w) })
}

// pathTails are routes whose last parameter may hold slashes; the docs show
// it as {id}, the mux matches the rest of the path.
var pathTails = map[string]string{"GET /api/v1/models/{id}": "GET /api/v1/models/{id...}"}

// SetStream mounts the WebSocket stream handler.
func (a *API) SetStream(h http.Handler) {
	a.mux.Handle("GET /api/v1/stream", need(authz.RoomsRead, h.ServeHTTP))
}
