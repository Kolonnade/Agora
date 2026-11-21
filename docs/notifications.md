# Away notifications

How Agora implements [`chat-notifications-spec.md`](chat-notifications-spec.md). Issue 0027 built the foundation: presence, notification items, Clear, muted rooms, the settings and the in-tab badge. Web Push (0028) and the evening email digest (0029) read what is described here.

## How the spec maps to Agora

- **Channel = room.** Agora has no DMs.
- **Who is notified:** people only, never agents. Agents already hear through inbox items and runs. A hosted agent can't read or change notification settings, Clear, or mute rooms (`403 people_only`), even with `prefs:write`. That's unlike display preferences (`/api/v1/me/prefs`).
- **Levels** (`notify_level`):
  - `mentions_and_dms` (the default): the person's **inbox reasons**, which are an @mention of them, a task assigned to them, and a reply in a thread they started.
  - `all`: every message in rooms they belong to.
  - `none`: nothing.
- **Never notifiable:**
  - the person's own messages, including those sent with their API keys (the author is the person);
  - notices (pins, moves, retirement), which wake nobody;
  - lull checks (`Post.Check`).
- **Muted rooms** (`room_members.muted`) create no items, except @mentions of the person. A reply or assignment in a muted room doesn't notify.

## Presence

- **What the page sends:** every signed-in page has `data-notify="1"`. On a live page (room, tasks, pins, settings, team), `web/static/js/agora.js` sends `{"type":"presence","visible":bool}` over the existing WebSocket (`/api/v1/stream`): on connect (after `hello`), on every `visibilitychange`, and every 30 s as a heartbeat.
- **Where it's stored:** the stream's read side (`stream.Hub.readPresence`) writes one row per socket into `presence (conn_id, member_id, visible, last_seen)`. The row is deleted when the socket closes.
- **Who reads it:** every server process reads the same table, so several replicas agree.
- **Active** means any row for the person that is visible and seen within `store.PresenceTTL` (90 s). A socket whose heartbeats stop, for example because its process died, stops counting after 90 s even though its row remains. `PrunePresence` deletes rows older than 15 minutes whenever a socket connects.
- **What doesn't count:** API-key and agent sockets never report presence; their read side is discarded as before. Settings pages without a live socket (profile, keys and so on) don't report presence, so a person who only has one of those open counts as away.

## Notification items

`notification_items (member_id, message_id, room_id, created_at, pushed_at, emailed_at, cleared_at)`, one per person per message, unique on `(member_id, message_id)`.

- **When they're written:** in the same transaction that posts the message (`store.PostMessage` → `notifyAwayFromInbox`), after the inbox rows. A task assignment adds one for the assignee (`store.CreateTask`). One SQL statement applies every rule above, plus **only while away**: a person who is Active at that moment gets no item.
- **Deleting a message** deletes its items that weren't pushed or emailed yet. Sent ones stay as the record of what was sent. Edits are ignored.
- **Uncleared** means `cleared_at IS NULL` (`store.PendingNotifications`).

## Clear

- **Call:** `POST /api/v1/notifications/clear` with `{timezone}`. The page calls it on load and whenever it becomes visible.
- **Who may call it:** only a browser session. No API key, not even the person's own with every scope, can clear (`403 session_required`). A key isn't the person being back, just as a key's socket doesn't count as presence.
- **What it does:**
  - sets `cleared_at` on every pending item;
  - clears `push_due_at` and `last_push_at`, which cancels a scheduled push and resets the cooldown;
  - records `last_cleared_at`;
  - emits `notifications.cleared` to the person, so their other pages and devices reset their counts. 0028's service worker will close shown notifications on it.
- **Tonight's digest:** it needs no extra step, because 0029 only selects uncleared items.
- **Time zone:** the page sends `Intl.DateTimeFormat().resolvedOptions().timeZone`. It's stored only if it's a valid IANA name. A bogus value is ignored, not an error.

## Settings

`member_notification_state`, with one row per person (no row means the defaults):

| Setting | Default | Notes |
|---|---|---|
| `notify_level` | `mentions_and_dms` | `all`, `mentions_and_dms` or `none` |
| `push_enabled` | true | used once 0028 lands |
| `hide_previews` | false | |
| `email_enabled` | true | used once 0029 lands |
| `email_hour` | 18 | 0–23, in the person's local time |
| `timezone` | | IANA name |

The same row holds 0028's and 0029's scheduling state: `push_due_at`, `last_push_at`, `last_cleared_at` and `last_digest_local_date`.

- **REST:** `GET /api/v1/me/notifications` and `PATCH /api/v1/me/notifications`, which changes only the fields given.
  - A person's key can read them with any scope, and needs `prefs:write` to change them.
  - Bad values give a `400`.
- **Web:** the **Notifications** card on `/settings/profile`. The push and email controls are shown but disabled ("coming soon") until 0028 and 0029.
- **Mute:** `PUT /api/v1/rooms/{room}/mute {muted}` (needs `prefs:write`) and `GET` (needs `rooms:read`). In the web app it's the **Notifications** card on the room's Settings tab. The room has no header menu, so the Settings tab is where room actions live.

## In-tab badge

While the tab is hidden, the title shows `(N)` and the favicon gets a red dot. `N` counts messages from others in the person's rooms, plus inbox items for the room on screen. The badge icon is the site's own SVG with a circle added, as a `data:` URL, which the CSP allows. It resets when the tab becomes visible, or on `notifications.cleared`.

## Choices and limits

- Presence is a table, not `LISTEN/NOTIFY` with a TTL. That's one query per check, and durable across process restarts.
- Notification items are created inside the message transaction, so a message is never notified twice and a rolled-back post leaves no items.
- A person active on only a non-live page (profile and the like) counts as away. Adding the socket to those pages would change that.
- Tests use an injectable clock (`store.Store.Clock`):
  - `internal/stream/presence_test.go` covers visible, hidden, several tabs, a missed heartbeat, a closed tab, and keys not counting;
  - `internal/api/notifications_integration_test.go` covers levels, away vs active, muted plus mentions, assignment, deletion, Clear, settings and agents;
  - `internal/web/web_test.go` (`TestNotificationSettingsWeb`) covers the profile card and the room mute.
