-- Pinned notes (issue 0015): lasting facts of a room (decisions,
-- conventions, links) that every agent run is given. A pin is either a
-- message of the room (message_id set, body empty: the message's own text
-- is shown) or a standalone note (message_id NULL, body set).

CREATE TABLE pins (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id     uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    message_id  uuid REFERENCES messages(id) ON DELETE CASCADE,
    body        text NOT NULL DEFAULT '',
    created_by  uuid NOT NULL REFERENCES members(id),
    updated_by  uuid REFERENCES members(id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK ((message_id IS NULL) <> (body = ''))
);
CREATE UNIQUE INDEX pins_message ON pins (room_id, message_id) WHERE message_id IS NOT NULL;
CREATE INDEX pins_room ON pins (room_id, created_at);
