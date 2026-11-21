-- Deleting a room waits (0032).
--
-- Deleting a room no longer removes it at once. It becomes pending_delete:
-- hidden from every member, read-only, waking no agents and checked by no
-- lull, with delete_at set (14 days on by default, ROOM_DELETE_AFTER_DAYS).
-- Its owner can cancel the deletion until then, which makes it active again
-- exactly as it was. The server's deletion worker moves rooms past delete_at
-- to 'deleting' and removes their files, bucket and rows as before. The row
-- (and so the slug) stays until then. Rooms already 'deleting' when this
-- runs finish the old way.

ALTER TABLE rooms DROP CONSTRAINT rooms_status_check;
ALTER TABLE rooms ADD CONSTRAINT rooms_status_check CHECK (status IN ('active', 'pending_delete', 'deleting'));

ALTER TABLE rooms
    ADD COLUMN delete_at             timestamptz,
    ADD COLUMN deleted_by            uuid REFERENCES members(id) ON DELETE SET NULL,
    ADD COLUMN deletion_requested_at timestamptz,
    -- When the owner was sent the day-before reminder.
    ADD COLUMN deletion_reminded_at  timestamptz;

CREATE INDEX rooms_pending_delete ON rooms (delete_at) WHERE status = 'pending_delete';

-- The owner's day-before reminder is an inbox item.
ALTER TABLE inbox DROP CONSTRAINT inbox_reason_check;
ALTER TABLE inbox ADD CONSTRAINT inbox_reason_check CHECK (reason IN ('mention', 'assignment', 'reply', 'held', 'deletion'));
