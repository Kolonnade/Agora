-- 0019: public rooms. A room is public only while it has a row here: its
-- owner published it, from a browser session. Nothing is public by default,
-- and every existing room stays private. Anyone, without an account, can
-- read a public room's messages, pinned notes and files through
-- /api/v1/public and the public MCP at /mcp/public; never its members,
-- tasks, runs, inbox or anything else.
CREATE TABLE public_rooms (
    room_id      uuid PRIMARY KEY REFERENCES rooms(id) ON DELETE CASCADE,
    published_by uuid REFERENCES members(id) ON DELETE SET NULL,
    published_at timestamptz NOT NULL DEFAULT now()
);
