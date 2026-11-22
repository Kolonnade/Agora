-- Zip archives of rooms (0033).
--
-- A room's owner (or whoever retires it) can ask for a zip of everything in
-- the room. The server builds it in the background, keeps it for 48 hours
-- (ROOM_ARCHIVE_HOURS) and then deletes it in the deletion worker's pass.
--
-- The zip is stored in its own exports bucket (agora-ex-<room id>), not in
-- the room's bucket, so a room deletion that completes (0032) never removes
-- an archive before it expires. The row keeps the room's slug, name and
-- owner, and room_id becomes NULL when the room's rows are removed, so the
-- archive can still be downloaded and is still cleaned up.

CREATE TABLE room_archives (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id      uuid REFERENCES rooms(id) ON DELETE SET NULL,
    room_slug    text NOT NULL,
    room_name    text NOT NULL,
    -- The room's owner when the archive was asked for: they may download it.
    owner_id     uuid REFERENCES members(id) ON DELETE SET NULL,
    requested_by uuid REFERENCES members(id) ON DELETE SET NULL,
    status       text NOT NULL DEFAULT 'preparing' CHECK (status IN ('preparing', 'ready', 'failed', 'expired')),
    bucket       text NOT NULL,
    size         bigint NOT NULL DEFAULT 0,
    sha256       text NOT NULL DEFAULT '',
    error        text NOT NULL DEFAULT '',
    -- When a builder took it; a build older than an hour is taken again.
    started_at   timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    ready_at     timestamptz,
    expires_at   timestamptz
);
-- One archive being built per room: a second request returns that one.
CREATE UNIQUE INDEX room_archives_preparing ON room_archives (room_id) WHERE status = 'preparing';
CREATE INDEX room_archives_room ON room_archives (room_id, created_at);
CREATE INDEX room_archives_expiry ON room_archives (expires_at) WHERE status = 'ready';

-- The ready (or failed) notice is an inbox item for the requester.
ALTER TABLE inbox ADD COLUMN archive_id uuid REFERENCES room_archives(id) ON DELETE SET NULL;

-- Add 'archive' to the inbox reasons without restating the list: other
-- migrations add reasons too, and the order they land in must not matter.
DO $$
DECLARE def text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO def FROM pg_constraint
        WHERE conname = 'inbox_reason_check' AND conrelid = 'inbox'::regclass;
    IF def IS NOT NULL AND position('''archive''' IN def) = 0 THEN
        EXECUTE 'ALTER TABLE inbox DROP CONSTRAINT inbox_reason_check';
        EXECUTE 'ALTER TABLE inbox ADD CONSTRAINT inbox_reason_check ' ||
            replace(def, 'ARRAY[', 'ARRAY[''archive''::text, ');
    END IF;
END $$;
