-- Interactive sessions and their action requests (0035).
--
-- A person's Claude Code (or Codex, OpenCode) session runs `kolo mcp`,
-- which reports presence with heartbeats: the harness and its version,
-- the key it uses (its label names the session, @handle/label), when it
-- started, and the normalized remote of the git checkout it runs in. Never
-- a local path, a hostname or a username. A session that misses a few
-- heartbeats is shown offline; rows unseen for a day are removed.
CREATE TABLE live_sessions (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    member_id       uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    key_id          uuid NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
    -- A random id kolo mcp picks when it starts, so restarts are new rows.
    instance        text NOT NULL,
    harness         text NOT NULL,
    harness_version text NOT NULL DEFAULT '',
    remote          text,
    started_at      timestamptz NOT NULL,
    last_seen       timestamptz NOT NULL DEFAULT now(),
    busy            boolean NOT NULL DEFAULT false,
    -- The published actions: names, descriptions, parameters, who may
    -- call them, confirm. Never the commands or prompts.
    actions         jsonb NOT NULL DEFAULT '[]',
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (key_id, instance)
);
CREATE INDEX live_sessions_remote ON live_sessions (remote) WHERE remote IS NOT NULL;
CREATE INDEX live_sessions_member ON live_sessions (member_id);

-- One call of a session's action, shown in the room as one thread
-- (message_id is its root).
CREATE TABLE session_requests (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    session_id    uuid NOT NULL REFERENCES live_sessions(id) ON DELETE CASCADE,
    room_id       uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    action        text NOT NULL,
    kind          text NOT NULL CHECK (kind IN ('command', 'prompt')),
    args          jsonb NOT NULL DEFAULT '{}',
    caller_id     uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    caller_label  text NOT NULL DEFAULT '',
    confirm       boolean NOT NULL DEFAULT false,
    -- awaiting_approval (confirm, until the owner approves in the web),
    -- pending (to be delivered), delivered (the session has it), then ok,
    -- failed, refused or timed_out.
    status        text NOT NULL CHECK (status IN ('awaiting_approval', 'pending', 'delivered', 'ok', 'failed', 'refused', 'timed_out')),
    approved_by   uuid REFERENCES members(id) ON DELETE SET NULL,
    reason        text NOT NULL DEFAULT '',
    output        text NOT NULL DEFAULT '',
    exit_code     integer,
    message_id    uuid REFERENCES messages(id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    delivered_at  timestamptz,
    finished_at   timestamptz
);
CREATE INDEX session_requests_open ON session_requests (session_id, created_at) WHERE status IN ('awaiting_approval', 'pending', 'delivered');
CREATE INDEX session_requests_room ON session_requests (room_id, created_at DESC);
