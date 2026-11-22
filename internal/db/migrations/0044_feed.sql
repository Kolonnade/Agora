-- The in-app notifications feed (issue 0030, docs/notifications.md#feed).
--
-- feed_entries: one row per person per stretch of new messages in a room
-- they weren't viewing. A new message updates the room's unread entry (at
-- most one per person and room) or starts a new one. Reading the room (its
-- last_read_seq reaching last_seq) sets read_at; a read entry is shown for
-- FEED_READ_TTL and kept for 30 days.
CREATE TABLE feed_entries (
    id                bigserial PRIMARY KEY,
    member_id         uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    room_id           uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    first_message_id  uuid REFERENCES messages(id) ON DELETE SET NULL,
    last_message_id   uuid REFERENCES messages(id) ON DELETE SET NULL,
    first_seq         bigint NOT NULL,
    last_seq          bigint NOT NULL,
    count             integer NOT NULL DEFAULT 1,
    -- The latest senders, newest first, at most three.
    sender_ids        uuid[] NOT NULL DEFAULT '{}',
    mentioned         boolean NOT NULL DEFAULT false,
    replied           boolean NOT NULL DEFAULT false,
    assigned          boolean NOT NULL DEFAULT false,
    -- The latest thread reply addressed to the person (a mention, reply or
    -- assignment in a thread): the entry links to that thread.
    thread_id         uuid REFERENCES messages(id) ON DELETE SET NULL,
    thread_message_id uuid REFERENCES messages(id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL,
    updated_at        timestamptz NOT NULL,
    read_at           timestamptz
);
CREATE UNIQUE INDEX feed_entries_unread ON feed_entries (member_id, room_id) WHERE read_at IS NULL;
CREATE INDEX feed_entries_member ON feed_entries (member_id, updated_at DESC, id DESC);

-- Which room a visible page shows: a person viewing a room's chat gets no
-- feed entries for it.
ALTER TABLE presence ADD COLUMN room_id uuid;
