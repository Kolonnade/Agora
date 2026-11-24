# Chat App: Away Notifications Spec (Web Push + Evening Email)

## Goal

Notify users about new messages when they are away from the website, without spamming them. Two channels:

1. **Web Push**: batched, rate-limited browser notifications.
2. **Evening email digest**: one summary email per evening with a link back to the site.

Returning to the website clears all pending notifications and cancels anything not yet sent.

Adapt the implementation to the existing backend, database, and job/scheduler setup in this repo. Inspect the codebase first and follow its conventions. Don't introduce a new framework if an existing one covers the need.

---

## Definitions

- **Notifiable message**: a new message the user should hear about. Default: direct messages, @mentions, and messages in channels the user belongs to, excluding messages the user sent. Make this a per-user setting (`all`, `mentions_and_dms`, `none`) with `mentions_and_dms` as the default.
- **Active**: the user has at least one open tab with a live connection (WebSocket or equivalent) **and** that tab is visible (`document.visibilityState === "visible"`). A connected but hidden tab counts as away.
- **Return**: a transition into Active (page load while authenticated, or a hidden tab becoming visible). A return triggers **Clear**.
- **Clear**: mark all of the user's pending notification items as cleared, cancel any scheduled push, reset push cooldown, and remove the user from tonight's email queue. Also close displayed push notifications on all devices (see Web Push > Clearing).

If the user is Active when a message arrives, create no notification items. The live UI handles it.

---

## Data Model

Adjust names and types to match the repo.

### `push_subscriptions`
| column | type | notes |
|---|---|---|
| id | pk | |
| user_id | fk | |
| endpoint | text, unique | from `PushSubscription` |
| p256dh | text | key |
| auth | text | key |
| user_agent | text | for the settings UI ("Chrome on Mac") |
| created_at | timestamp | |
| last_success_at | timestamp, nullable | |

### `notification_items`
One row per notifiable message per recipient while the recipient is away.
| column | type | notes |
|---|---|---|
| id | pk | |
| user_id | fk | recipient |
| message_id | fk | |
| channel_id | fk | |
| created_at | timestamp | |
| pushed_at | timestamp, nullable | set when included in a push |
| emailed_at | timestamp, nullable | set when included in an email |
| cleared_at | timestamp, nullable | set on Clear |

"Uncleared" means `cleared_at IS NULL`.

### `user_notification_state`
| column | type | notes |
|---|---|---|
| user_id | pk/fk | |
| push_due_at | timestamp, nullable | when the next batched push should fire |
| last_push_at | timestamp, nullable | start of the 1 hour cooldown |
| last_cleared_at | timestamp, nullable | |
| timezone | text | IANA name, captured from the browser via `Intl.DateTimeFormat().resolvedOptions().timeZone` |
| push_enabled | bool | default true once a subscription exists |
| email_enabled | bool | default true |
| email_hour | int | local hour for the digest, default 18 |
| notify_level | enum | `all`, `mentions_and_dms`, `none` |

---

## Web Push Rules

Constants (make them config):
- `PUSH_BATCH_DELAY = 30 seconds`
- `PUSH_COOLDOWN = 1 hour`

### On a new notifiable message for an away user
1. Insert a `notification_items` row.
2. If `push_due_at` is already set, do nothing more (a push is already scheduled and will include this message).
3. Otherwise compute the due time:
   - If `last_push_at` is null, or `now - last_push_at >= PUSH_COOLDOWN`: `push_due_at = now + PUSH_BATCH_DELAY`.
   - Else (in cooldown): `push_due_at = last_push_at + PUSH_COOLDOWN`.

### When a scheduled push fires (`push_due_at <= now`)
1. Clear `push_due_at`.
2. If the user is currently Active, do nothing (a return already cleared things or is about to).
3. Load uncleared items with `pushed_at IS NULL`. If none, do nothing.
4. Send one push summarizing them (see Payload). Set `pushed_at = now` on those items and `last_push_at = now`.

### Resulting behavior
- First message after being away: push 30 seconds later, covering every message in that window.
- If the user doesn't come back, any further messages wait until 1 hour after the last push, then go out as one push.
- If no new messages arrive, no further pushes are sent. Unread items are not re-pushed.
- A return (Clear) resets `last_push_at` to null, so the next away period starts fresh with the 30 second delay.

### Payload
One notification per user per send, not one per message. Use the `tag` field so a new push replaces the previous one on the device instead of stacking.

- Title: single message: `"<sender> in #<channel>"` (or `"<sender>"` for a DM). Multiple: `"<N> new messages"`.
- Body: single message: a truncated preview (about 120 chars). Multiple: list up to 3 senders/channels, e.g. `"Alex, Sam and 2 others in #general, #hardware"`.
- `tag`: `"unread-<user_id>"`
- `data.url`: deep link. Single channel: that channel. Multiple: the app's unread view or home.
- Respect privacy: add a per-user option to hide message previews.

Use Declarative Web Push format where supported (Safari 18.4+ iOS Home Screen apps, Safari 18.5+ macOS) with a service worker fallback for other browsers. The service worker `push` handler must always call `showNotification` (Chrome penalizes silent pushes).

### Clearing displayed notifications
On Clear, send a push with `data.type = "clear"`. The service worker handles it by calling `registration.getNotifications({ tag })` and closing each one. Exception: browsers that require a visible notification for every push (Safari) must not receive clear pushes. Skip clear pushes for those subscriptions and rely on `tag` replacement and the in-page clear below.

Also, when any tab returns, the page calls `navigator.serviceWorker.ready.then(r => r.getNotifications())` and closes them locally, and resets the app badge (`navigator.clearAppBadge()` where supported).

### Click handling
`notificationclick`: close the notification, focus an existing tab for this origin if there is one and navigate it to `data.url`, otherwise `clients.openWindow(data.url)`.

### Subscription management
- Generate VAPID keys once and keep them in config/secrets. Use a maintained library for the backend language (e.g. `web-push` for Node, `webpush-go` for Go, `pywebpush` for Python).
- Ask for permission only from a user click (a "Turn on notifications" button), never on page load.
- On send: a `404` or `410` response means the subscription is dead. Delete it. Retry `429`/`5xx` with backoff. Update `last_success_at` on success.
- Settings page lists the user's subscriptions by device with a remove button.

### iOS
Web push on iPhone/iPad only works for sites added to the Home Screen (iOS/iPadOS 16.4+), and the permission prompt is shown only after the user opens the Home Screen icon and taps a subscribe button. Requirements:
- A valid web app manifest (`name`, `icons`, `start_url`, `display: standalone`).
- Detect iOS Safari not in standalone mode (`navigator.standalone !== true` and not `display-mode: standalone`) and show a short "Add to Home Screen to get notifications" hint with Share > Add to Home Screen instructions.
- Show the subscribe button only when running as the Home Screen app.

---

## Evening Email Digest

### Schedule
A job runs every 15 minutes (or hourly) and selects users where:
- `email_enabled` is true,
- the current local time in `timezone` has reached `email_hour` and the user has not yet received today's digest,
- the user is not Active right now,
- the user has uncleared items with `emailed_at IS NULL`.

Store the last digest date (`last_digest_local_date`) on `user_notification_state` to guarantee at most one digest per local day.

### Content
- Subject: `"You have <N> unread messages"` (or `"<N> unread messages in #<channel>"` if there is only one channel).
- Body: grouped by channel/DM, showing sender, a short preview, and time. Cap at about 20 items with "and N more".
- Include messages already sent by push. The email is the catch-up summary of everything still uncleared.
- One clear call to action button linking back to the site (unread view). Do not put auth tokens in the link. Normal login applies.
- Footer: link to notification settings and a one-click unsubscribe link (signed token, `List-Unsubscribe` and `List-Unsubscribe-Post` headers).
- Send both HTML and plain text versions.

### After sending
Set `emailed_at = now` on included items. They stay uncleared until the user returns, but are not emailed again. The next evening's digest only includes items that arrived after this one.

### Cancellation
Clear removes the user from tonight's digest automatically because the selection query only picks uncleared items. If a return happens after the digest was sent, nothing else is needed.

Use whatever transactional email provider the repo already uses. If there is none, leave a clean interface (`sendEmail(to, subject, html, text)`) and note it in the summary.

---

## Client Responsibilities

- Report presence: send `visible` / `hidden` on `visibilitychange`, plus a heartbeat (e.g. every 30s) over the existing socket. Server treats a missed heartbeat window (e.g. 90s) as disconnected.
- On page load and on becoming visible: call a `POST /notifications/clear` endpoint (or send a socket event) that performs Clear. Then close local notifications and reset the app badge.
- Send the browser's IANA timezone at login or on settings load.
- Tab title unread count and favicon badge while the tab is hidden (in-app only, no push).

---

## Edge Cases

- **Multiple tabs/devices**: Active if any tab is visible. Clear applies across all devices.
- **Server restarts**: scheduling must be durable. Store `push_due_at` in the database and have a poller pick up due rows (e.g. every 15 to 30 seconds with `SELECT ... FOR UPDATE SKIP LOCKED` or the equivalent), rather than relying on in-memory timers.
- **Concurrency**: a message arriving at the same moment the push job fires must not be lost. It is fine if it lands in the next batch.
- **Muted channels**: messages in muted channels never create items (mentions can be an exception, as in Slack).
- **Deleted/edited messages**: on delete, delete matching unsent items. Edits can be ignored.
- **User with no push subscription**: still create items so the email digest works.
- **Timezone changes / DST**: compute "local hour reached" from the IANA zone at run time, never from a stored UTC offset.

---

## Testing

- Unit test the scheduling rules with an injectable clock:
  - first message -> push at +30s including all messages in the window
  - message during cooldown -> push at `last_push_at + 1h`
  - no new messages after a push -> no further push
  - return during the 30s window -> no push sent
  - return resets cooldown
  - digest sent once per local day, skipped if cleared, skipped if Active
- Integration test the push sender against a mocked push service, including `410` cleanup.
- Manual test matrix: Chrome desktop, Firefox desktop, Safari macOS, Android Chrome, iOS Home Screen app.

---

## Deliverables

1. Migrations for the tables above.
2. Service worker (`push`, `notificationclick`, clear handling) and manifest.
3. Subscribe/unsubscribe UI and endpoints, iOS Add to Home Screen hint.
4. Presence tracking and the clear endpoint.
5. Push scheduler/poller and sender.
6. Email digest job and templates.
7. Notification settings page (notify level, push on/off, hide previews, email on/off, email hour).
8. Tests listed above.

Summarize any assumptions made about the existing stack when done.
