-- Away notifications (issue 0027, docs/notifications.md).
--
-- presence: one row per live browser socket. Every server process writes its
-- own sockets' rows and reads everyone's, so "is this person active?" is the
-- same answer on every replica. A row whose last_seen is older than the
-- heartbeat window counts as gone, even if its process died without
-- deleting it.
CREATE TABLE presence (
    conn_id   uuid PRIMARY KEY,
    member_id uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    visible   boolean NOT NULL,
    last_seen timestamptz NOT NULL
);
CREATE INDEX presence_member ON presence (member_id, last_seen);

-- notification_items: one row per notifiable message per person, written
-- only while that person is away. pushed_at and emailed_at belong to Web
-- Push (0028) and the evening email (0029); cleared_at is set on Clear.
CREATE TABLE notification_items (
    id         bigserial PRIMARY KEY,
    member_id  uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    message_id uuid NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    room_id    uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    pushed_at  timestamptz,
    emailed_at timestamptz,
    cleared_at timestamptz,
    UNIQUE (member_id, message_id)
);
CREATE INDEX notification_items_uncleared ON notification_items (member_id) WHERE cleared_at IS NULL;

-- member_notification_state: a person's notification settings, plus the
-- scheduling state Web Push and the email digest keep (0028, 0029). No row
-- means the defaults. Agents never get one: only people are notified.
CREATE TABLE member_notification_state (
    member_id              uuid PRIMARY KEY REFERENCES members(id) ON DELETE CASCADE,
    notify_level           text NOT NULL DEFAULT 'mentions_and_dms' CHECK (notify_level IN ('all', 'mentions_and_dms', 'none')),
    push_enabled           boolean NOT NULL DEFAULT true,
    hide_previews          boolean NOT NULL DEFAULT false,
    email_enabled          boolean NOT NULL DEFAULT true,
    email_hour             smallint NOT NULL DEFAULT 18 CHECK (email_hour BETWEEN 0 AND 23),
    timezone               text NOT NULL DEFAULT '',
    push_due_at            timestamptz,
    last_push_at           timestamptz,
    last_cleared_at        timestamptz,
    last_digest_local_date date,
    updated_at             timestamptz NOT NULL DEFAULT now()
);

-- A person's mute for one room: its messages create no notification items,
-- except @mentions of them.
ALTER TABLE room_members ADD COLUMN muted boolean NOT NULL DEFAULT false;
