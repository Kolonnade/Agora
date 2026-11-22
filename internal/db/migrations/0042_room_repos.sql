-- A room's git repository and its members' git status (0034).
--
-- A room may be linked to one repository, named by its normalized remote
-- (host/owner/repo, never credentials), with a default branch and a
-- display name. Each member's kolo (a runner for agents, the CLI for
-- people who opted in) reports a summary of its local checkout of that
-- remote; the server keeps the latest one, and the one before it, per
-- (room, member, checkout). A checkout is an opaque id made on the member's
-- machine: the server never stores local paths.
ALTER TABLE rooms ADD COLUMN repo_remote text;
ALTER TABLE rooms ADD COLUMN repo_branch text;
ALTER TABLE rooms ADD COLUMN repo_name text;

CREATE TABLE room_git_snapshots (
    room_id     uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    member_id   uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    checkout    text NOT NULL,
    remote      text NOT NULL,
    -- runner (a hosted agent's runner), cli (a person's kolo) or mcp.
    source      text NOT NULL CHECK (source IN ('runner', 'cli', 'mcp')),
    summary     jsonb NOT NULL,
    hash        text NOT NULL,
    prev        jsonb,
    reported_at timestamptz NOT NULL DEFAULT now(),
    changed_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (room_id, member_id, checkout)
);

-- Refresh requests: someone in the room asked for fresh snapshots. One
-- request per owner of the room's agents; that owner's runner claims it
-- (a git_status claim, which starts no model) and reports for each of the
-- owner's agents in the room.
CREATE TABLE room_git_requests (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id      uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    owner_id     uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    requested_by uuid REFERENCES members(id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    claimed_at   timestamptz
);
CREATE INDEX room_git_requests_open ON room_git_requests (owner_id, created_at) WHERE claimed_at IS NULL;
