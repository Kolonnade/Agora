# Away notifications

How Agora tells you about messages that arrive while you are away: the in-app [notifications feed](#feed) behind the bell, [push notifications](#web-push) on your devices and an [evening email](#evening-email). Each person chooses what reaches them on their profile's **Notifications** card, and can mute a room on its **Settings** tab. The rest of this page is how it works, for the curious and for people running a server.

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
- **Where it's stored:** the stream's read side (`stream.Hub.readPresence`) writes one row per socket into `presence (conn_id, member_id, visible, last_seen)`. The row is deleted when the socket closes. When the server itself cut the page off to make it catch up (its `LISTEN` connection dropped, or the page fell behind), the row stays for 10 more seconds, so a person whose page is reconnecting doesn't count as away.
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
  - emits `notifications.cleared` to the person, so their other pages and devices reset their counts and close the push notifications they show;
  - when any cleared item had been pushed, sends a silent "clear" push to the person's devices ([Web Push](#web-push)).
- **Tonight's digest:** it needs no extra step, because the evening email only selects uncleared items.
- **Time zone:** the page sends `Intl.DateTimeFormat().resolvedOptions().timeZone`. It's stored only if it's a valid IANA name. A bogus value is ignored, not an error.

## Settings

`member_notification_state`, with one row per person (no row means the defaults):

| Setting | Default | Notes |
|---|---|---|
| `notify_level` | `mentions_and_dms` | `all`, `mentions_and_dms` or `none` |
| `push_enabled` | true | push to the person's devices ([Web Push](#web-push)) |
| `hide_previews` | false | |
| `email_enabled` | true | the [evening email](#evening-email); also turned off by its unsubscribe link |
| `email_hour` | 18 | 0–23, in the person's local time |
| `timezone` | | IANA name |

The same row holds the push and email scheduling state: `push_due_at`, `last_push_at`, `last_cleared_at` and `last_digest_local_date`.

- **REST:** `GET /api/v1/me/notifications` and `PATCH /api/v1/me/notifications`, which changes only the fields given.
  - A person's key can read them with any scope, and needs `prefs:write` to change them.
  - Bad values give a `400`.
- **Web:** the **Notifications** card on `/settings/profile`. The push switch is shown when the server has VAPID keys; the email switch is enabled when the server has SMTP, and otherwise disabled with "This server has no email set up".
- **Mute:** `PUT /api/v1/rooms/{room}/mute {muted}` (needs `prefs:write`) and `GET` (needs `rooms:read`). In the web app it's the **Notifications** card on the room's Settings tab. The room has no header menu, so the Settings tab is where room actions live.

## In-tab badge

While the tab is hidden, the title shows `(N)` and the favicon gets a red dot. `N` counts messages from others in the person's rooms, plus inbox items for the room on screen. The badge icon is the site's own SVG with a circle added, as a `data:` URL, which the CSP allows. It resets when the tab becomes visible, or on `notifications.cleared`.

## Web Push

Issue 0028. Off unless the server has a VAPID key pair ([configuration](configuration.md#web-push)).

### Subscriptions

`push_subscriptions (member_id, endpoint unique, p256dh, auth, user_agent, created_at, last_success_at)`, one row per browser.

- **Turning it on:** the **Push notifications** card on `/settings/profile` has a **Turn on notifications** button. Permission is asked only from that click, never on page load. The click registers the service worker (`/sw.js`), subscribes with the server's public key (`data-push-key`), and posts the subscription to `POST /api/v1/push/subscriptions`.
- **The API:** `GET`, `POST` and `DELETE /api/v1/push/subscriptions` (`?endpoint=`) and `DELETE /api/v1/push/subscriptions/{id}` are browser-session only. A key, even the person's own, gets `403 session_required`, because a key is never a browser that shows notifications. Without VAPID keys, `POST` gives `503 push_off`.
- **Endpoints are checked:** the server POSTs to the endpoint, so it must be `https://` on a known push service: `*.googleapis.com` and `*.google.com` (Chrome and Chromium browsers; Chrome for Testing gave `jmt17.google.com`), `*.push.services.mozilla.com`, `*.push.apple.com` and `*.notify.windows.com`. Keys must be a P-256 point and a 16-byte secret.
- **The same browser** posting again replaces its row, and another person signing in on it takes the subscription over. A person may have 20 devices.
- **The settings list** names each device from its User-Agent ("Chrome on Mac", "Safari on iPhone") with a **Remove** button, and the script marks "(this device)". **Turn off on this device** unsubscribes the browser and deletes its row.
- **iOS:** web push works only in the Home Screen app (iOS 16.4+). On iPhone or iPad outside it (`navigator.standalone` and `display-mode: standalone` both false) the card shows "Add Agora to your Home Screen" with the Share → Add to Home Screen steps instead of the button. The web app manifest (`/manifest.webmanifest`: `name`, `icons`, `start_url`, `display: standalone`) and an `apple-touch-icon` make that install work.

### Scheduling

`push_due_at` and `last_push_at` live on `member_notification_state`. `PUSH_BATCH_DELAY` (30s) and `PUSH_COOLDOWN` (1h) are config; tests set `Store.PushDelay` and `Store.PushCooldown` and move `Store.Clock`.

- **A new item** (`store.schedulePush`, in the message's transaction, for each person who got an item and has push on and a subscription):
  - if a push is already due, nothing changes: it will carry the new item;
  - otherwise it is due at now + 30s, or at `last_push_at` + 1h while that cooldown runs.
- **The poller** (`push.Service.Run`, every `PUSH_POLL_EVERY` in every server process) claims due rows with `SELECT … FOR UPDATE SKIP LOCKED` (`store.ClaimDuePushes`), so two processes never take the same person, and a restart loses nothing: the schedule is rows, not timers. For each claimed person, in one transaction:
  - `push_due_at` is cleared;
  - an Active person is skipped (they're back, and Clear does the rest);
  - their uncleared items with `pushed_at IS NULL`, outside rooms pending deletion, get `pushed_at = now`, and `last_push_at = now`. No such items means no push.
- **Sending** happens after that commit, one push per device. A message that arrives meanwhile isn't in this batch; it schedules the next one, after the cooldown. A crash between the commit and the send loses that one push (at most once), never repeats it.
- **Clear** resets `push_due_at` and `last_push_at`, so a push in its 30 second window is never sent, and the next time away starts fresh with the 30 second delay.

### Sending

`internal/push` decides what is sent to whom, and [Kampanile](https://github.com/Kolonnade/Kampanile)'s `push` package encrypts and sends it (VAPID, `aes128gcm`), with `TTL` 24 h and `Topic: agora-unread`, so a push service holding an undelivered push for an offline device replaces it with the newer one.

- `201`/`2xx` sets `last_success_at`.
- `404` or `410` deletes the subscription.
- `429`, `5xx` and network errors are retried up to 4 attempts, with backoff from 1 s doubling, or `Retry-After` when longer (up to a minute).

### Payload

One notification per send, in the Declarative Web Push format, which Safari 18.4+ (iOS Home Screen apps) and 18.5+ (macOS) show without running the service worker:

```json
{"web_push": 8030,
 "notification": {"title": "Alex in #general", "body": "…", "navigate": "https://agora.example/r/general?at=<id>#m-<id>",
                  "tag": "unread-<member_id>", "lang": "en", "data": {"url": "…"}},
 "app_badge": 1}
```

- **Title:** `"<sender> in #<room>"` for one message, `"<N> new messages"` for several.
- **Body:** about 120 characters of the message on one line, or `"Alex, Sam and 2 others in #general, #hardware"`. With `hide_previews` a single message reads "New message".
- **Link:** the message in its room (or thread); the room when several messages share it; home when several rooms are involved (the sidebar shows which are unread).
- **Tag:** `unread-<member_id>`, so each push replaces the last on the device.

### Service worker

`/sw.js` (from Kampanile's `web` package, with Agora's icon, tag and app badge set in `internal/web/web.go`) is served from the root with `Cache-Control: no-cache` and `Service-Worker-Allowed: /`, so its scope is the whole site. It has no `fetch` handler: pages always come from the network.

- `push` always calls `showNotification` with `payload.notification`, except for `{"type": "clear", tag}`, which closes the notifications with that tag and clears the app badge.
- `notificationclick` focuses an open Agora tab and navigates it to `data.url` (a tab the worker doesn't control is asked by `postMessage`, and Kampanile's subscribe module moves it), or opens a new window. Links outside Agora's origin are replaced by its home page.
- **Clear pushes skip Safari** (`*.push.apple.com` endpoints), which must show a notification for every push; there the next push replaces the old one by its tag, and the page closes it on return. Clear pushes are sent only when a cleared item had been pushed, because Chrome limits silent pushes.
- **On return** (load or visible) and on `notifications.cleared`, the page closes the notifications its registration shows and calls `navigator.clearAppBadge()`. It never registers the worker itself; only the button does.
- **The page's half** is Kampanile's subscribe module, an ES module at `/kampanile/subscribe.js` (`no-cache` with an `ETag`). `web/static/js/push.js`, a small module on every page, imports it and hands it to `agora.js`, a plain script, as `window.agoraPush`; `agora.js` waits for it with `withPush`. The Turn on button calls its `subscribe()` directly in the click, because Safari allows the permission prompt only then.

### Content Security Policy

Nothing new is needed: the worker, the subscribe module and the manifest are same-origin, so `default-src 'self'` (and `script-src 'self'`, which `worker-src` falls back to and which the subscribe module needs) covers them, and the pages stay free of inline code (`TestPagesHaveNoInlineCode`, `TestPushProfileCard`).

## Evening email

Issue 0029. At most one email a day, at the hour the person chose, listing what is still waiting for them. It uses the SMTP server of the built-in sign-in (`PORTIKO_SMTP_*` and `PORTIKO_EMAIL_FROM`, [configuration](configuration.md#sign-in-embedded-or-external)), so it is off without `PORTIKO_EMBEDDED=1` and `PORTIKO_SMTP_HOST`, and the settings card says "This server has no email set up". Mail to `PORTIKO_TEST_MAIL_DOMAINS` is logged, never sent, as Portiko does with sign-in codes.

### Who gets one, and when

The job (`digest.Service.Run`) runs every 15 minutes in every server process. A person is due when all of these hold:

- `email_enabled` is on;
- their local time, worked out from their IANA `timezone` at run time, has reached `email_hour`. DST is handled because no offset is stored: on the night the clocks go forward, an hour that is skipped (02:00 in New York) is reached at 03:00; when they go back, the repeated hour sends once. No time zone recorded means UTC;
- `last_digest_local_date` is before their local today;
- they aren't Active;
- they have uncleared items with `emailed_at IS NULL`, in rooms that aren't pending deletion and that they still belong to.

Only people are mailed, never agents, and only at an address that parses as one plain address. Agora's addresses come from its sign-in, where Portiko verifies each one with an emailed code before it's used (and it always reports `email_verified`).

`store.DigestCandidates` finds the people due, giving anyone with items but no settings row a row with the defaults. `store.ClaimDigest` then takes each person's row with `SELECT … FOR UPDATE SKIP LOCKED` (so two processes never take the same person), checks every rule again, sets `emailed_at` on the items and `last_digest_local_date` to today, and sends **inside that transaction**. A send that fails rolls everything back, and the next run tries again (still at most once that local day). The only way to get two emails is a crash between the SMTP server accepting the message and the commit. That's the opposite trade from push, where losing one notification is better than repeating it: here a lost day's summary is worse than a rare duplicate.

Coming back (Clear) before the hour cancels the email, because it only picks uncleared items. Items stay uncleared after the email until the person returns, but are never emailed again: the next evening lists only what came after. Items already pushed are included.

### Content

- **Subject:** `You have 4 unread messages`, or `3 unread messages in #general` when they are all in one room.
- **Body:** the messages grouped by room (rooms in the order of their first message), each with the sender (`Sam Okafor · via bench-bot` for a message sent with a key), the time in the person's zone (`15:02` today, `Thu 19 Nov 15:02` earlier) and a preview of about 160 characters on one line. With `hide_previews` there is no preview. At most 20 are listed, then "And 5 more messages."; every one is marked emailed.
- **Button:** `Open #general` to the room when there is one room, otherwise `Open Agora` to home, where the sidebar shows what's unread. Links carry no token; normal sign-in applies.
- **Footer:** the time zone, a link to the notification settings and a **Turn off this email** link.
- **Formats:** HTML (inline styles, the Phosphor light colors) and plain text, as `multipart/alternative`. Names, room names and message text are untrusted: the HTML is escaped by `html/template`, and control and invisible formatting characters (bidi overrides) are removed.

### Unsubscribe

The link is `/unsubscribe/<token>`. The token is the member id and an HMAC-SHA256 over it, with a key derived from `COOKIE_KEY` (`digest.UnsubscribeKey`), so it needs no table and survives restarts. It can only turn the evening email off. It never signs anyone in.

- **Headers:** `List-Unsubscribe: <https://…/unsubscribe/<token>>` and `List-Unsubscribe-Post: List-Unsubscribe=One-Click` (RFC 8058), plus `Auto-Submitted: auto-generated`.
- **`GET`** shows a page with one button, **Turn off the evening email**, and changes nothing, because mail scanners open links.
- **`POST`** turns `email_enabled` off. That's either the page's button or the mail client's one-click request (body `List-Unsubscribe=One-Click`, answered with `200` and a line of text). It needs no session and no same-origin check, because the request comes from the mail provider and the token is the authority.
- A tampered or truncated token gets the 404 page "This unsubscribe link does not work." The page and its responses are `no-store` with `Referrer-Policy: no-referrer`.

## Feed

Issue 0030. The in-app view of what happened in rooms you weren't looking at; push and email are for when you're away. Read entries stay in view for 10 minutes (the request said "so even red messages show up", read as "read messages"; to confirm with offwhite).

### Entries

`feed_entries (member_id, room_id, first/last_message_id, first/last_seq, count, sender_ids, mentioned, replied, assigned, thread_id, thread_message_id, created_at, updated_at, read_at)`, with at most one unread entry per person and room (a partial unique index).

- **When they're written:** in the message's transaction (`store.PostMessage` → `feedMessage`), after the inbox rows. Each room member who is a person and isn't viewing the room gets the room's unread entry extended (count, last message, latest senders, flags) or a new one started. A task assignment flags the entry that holds its announcement (`feedAssigned`).
- **Viewing** is a visible, live page showing the room's chat: the page adds `"room": <room id>` to its presence report (`presence.room_id`), unless it shows an older stretch of the room (opened at a search result). It doesn't depend on being away, so someone active in another room still gets an entry.
- **Left out:** the person's own messages (including their keys'), notices (pins, moves, retirement), agents, and muted rooms, except @mentions of the person. The notify level doesn't apply: it's for push and email.
- **An entry shows** the room, the latest senders (newest first, up to three), a one-line preview of the newest message (`push.Preview`, about 120 characters; message text is untrusted and always escaped), the count, the time, and whether the person was mentioned, assigned a task or replied to.
- **Its link** opens the room at the stretch's first unread message (`/r/<room>?at=<id>#m-<id>`), or the thread when a reply, mention or assignment in a thread addressed the person (`/r/<room>/t/<root>?at=<id>#tm-<id>`).
- Entries of rooms pending deletion or that the person left are hidden. Retired rooms keep theirs.

### Read

- **Reading follows `last_read_seq`:** `store.MarkRead` (opening the room or thread, the live page's read marker, `POST /api/v1/rooms/{room}/read`) marks the room's entries read up to there, and emits `feed.read {room_id, ids, unread}` to the person, so every page and device updates the bell and the list, and the sidebar refreshes.
- **It also clears that room's pending notification items** up to there, so neither a push nor the evening email tells the person about messages they've seen.
- **Clear doesn't read the feed.** Coming back clears notification items; only visiting a room reads its entry.
- **Mark all read** (`POST /api/v1/feed/read-all`) reads every room with an unread entry to its newest message and acknowledges its mentions, so the sidebar's counts agree.

### Clearing from view

- A read entry stays, shown as read, for `FEED_READ_TTL` (default 10m; `Store.FeedReadTTL` in tests, with `Store.Clock`) and then leaves the list. The page and panel drop it on time too (`data-hide-at`).
- Unread entries never leave. Read entries are deleted 30 days after reading (`store.FeedKeep`), when the person's feed is next listed.

### API

People only: hosted agents get `403 people_only` (they have the inbox). A person's own key needs `rooms:read`, and sees only its rooms.

- `GET /api/v1/feed`: `{entries, unread, next_before}`, newest first by last activity. `?unread=1`, `?limit=` (50, at most 100) and `?before=<next_before>`.
- `POST /api/v1/feed/read {room}`: as visiting the room. `POST /api/v1/feed/read-all`: Mark all read. Both return the new `unread`.
- Live: `feed.updated {id, room, room_id, new, count, sender, unread}` and `feed.read {room_id, ids, unread}`, addressed to the person (browser sessions only, like other personal events).

### Web

- **The bell** sits in the sidebar head with the unread count (`aria-label="Notifications, 3 unread"`, `title="Notifications"`). It's a link to `/notifications`.
- **On wide screens** (over 800px), agora.js opens the panel beside the sidebar instead, filled from `/notifications/list` (the same `feed-list` template as the page). Escape, the close button or a click outside closes it and returns focus to the bell.
- **On phones**, and without script, the bell goes to the page, which has All and Unread filters, Mark all read (a plain form), and Older for paging.
- **Live updates:** `feed.updated` and `feed.read` set the bell's count and reload an open panel or the page. A new entry is announced in a polite `role="status"` region ("New activity in #room from Alex.").

## Choices and limits

- Presence is a table, not `LISTEN/NOTIFY` with a TTL. That's one query per check, and durable across process restarts.
- Notification items are created inside the message transaction, so a message is never notified twice and a rolled-back post leaves no items.
- A person active on only a non-live page (profile and the like) counts as away. Adding the socket to those pages would change that.
- Tests use an injectable clock (`store.Store.Clock`):
  - `internal/stream/presence_test.go` covers visible, hidden, several tabs, a missed heartbeat, a closed tab, and keys not counting; `resync_test.go` covers staying active while the page reconnects;
  - `internal/api/notifications_integration_test.go` covers levels, away vs active, muted plus mentions, assignment, deletion, Clear, settings and agents;
  - `internal/web/web_test.go` (`TestNotificationSettingsWeb`) covers the profile card and the room mute;
  - `internal/push/push_test.go` covers the push schedule (the first push after the batch delay, pinned at 2 minutes in these tests, with everything in the window, the cooldown, no repeat push, returning in the window, returning resetting the cooldown, a message during a send, two pollers) and the sender against a mock push service that decrypts each push (`410`/`404` cleanup, retries and `Retry-After`, clear pushes skipping Safari), and that payloads stay byte-identical (`testdata/payloads.json`). The sender, payload format and endpoint check have their own tests in Kampanile;
  - `internal/api/push_integration_test.go` and `internal/web/push_test.go` cover the subscription endpoints, the profile card, `/sw.js` and the manifest;
  - `internal/digest/digest_test.go` covers the evening email with a fake mailer: once per local day, skipped when cleared, when Active or with email off, time zones and DST, hidden previews, agents and unusable addresses, grouping and the cap, a failed send being retried, two processes, and that unsubscribe links in emails already sent keep verifying (tampered tokens are tested in Kampanile). `smtp_test.go` sends one through the real SMTP sender to an in-process SMTP server (`internal/mail/mailtest`), or to a local catcher such as Mailpit with `AGORA_TEST_SMTP=127.0.0.1:1025`;
  - `internal/mail/mail_test.go` covers the MIME message and header injection; `internal/web/digest_test.go` covers the settings card's email switch and the unsubscribe page, including the one-click `POST`;
  - the feed: `internal/api/feed_integration_test.go` covers viewing vs not, grouping per room and paging, own messages, notices and agents, mutes with the mention exception, thread replies and assignments, reading on visit and on other devices (with the room's notification items cleared, and Clear not reading), Mark all read and the 10-minute disappearance with the clock; `internal/stream/feed_test.go` covers the room in presence and the live `feed.updated` and `feed.read`; `internal/web/feed_test.go` covers the bell, the panel's markup, the page, its list partial, escaping and Mark all read.
