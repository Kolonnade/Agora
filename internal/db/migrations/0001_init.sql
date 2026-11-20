-- Agora schema, version 1.

CREATE TABLE members (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    subject     text NOT NULL UNIQUE,            -- Portiko sub
    email       text NOT NULL DEFAULT '',
    name        text NOT NULL DEFAULT '',
    avatar      text NOT NULL DEFAULT '',
    handle      text NOT NULL UNIQUE,            -- @handle for mentions
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    is_admin    boolean NOT NULL DEFAULT false,  -- may disable members; the first member is admin
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE api_keys (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    member_id      uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    label          text NOT NULL,
    secret_hash    bytea NOT NULL UNIQUE,
    hint           text NOT NULL,                -- first characters, for display
    scopes         text[] NOT NULL,
    room_ids       uuid[],                       -- NULL means every room the member is in
    mention_policy text NOT NULL DEFAULT 'owner' CHECK (mention_policy IN ('owner', 'room')),
    expires_at     timestamptz,
    last_used_at   timestamptz,
    revoked_at     timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (member_id, label)
);

CREATE TABLE rooms (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    slug        text NOT NULL UNIQUE,
    name        text NOT NULL,
    topic       text NOT NULL DEFAULT '',
    owner_id    uuid NOT NULL REFERENCES members(id),
    bucket      text NOT NULL,
    status      text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'deleting')),
    last_seq    bigint NOT NULL DEFAULT 0,
    bytes_used  bigint NOT NULL DEFAULT 0,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE room_members (
    room_id       uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    member_id     uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    role          text NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'member')),
    last_read_seq bigint NOT NULL DEFAULT 0,
    joined_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (room_id, member_id)
);
CREATE INDEX room_members_member ON room_members (member_id);

CREATE TABLE invites (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id     uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    token_hash  bytea NOT NULL UNIQUE,
    created_by  uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    expires_at  timestamptz NOT NULL,
    max_uses    integer NOT NULL DEFAULT 1,
    uses        integer NOT NULL DEFAULT 0,
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE messages (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id     uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    seq         bigint NOT NULL,
    thread_id   uuid REFERENCES messages(id) ON DELETE CASCADE,
    author_id   uuid NOT NULL REFERENCES members(id),
    via_key_id  uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    via_label   text NOT NULL DEFAULT '',        -- kept after the key is deleted
    body        text NOT NULL,
    hop         integer NOT NULL DEFAULT 0,
    needs_human boolean NOT NULL DEFAULT false,
    reply_count integer NOT NULL DEFAULT 0,
    last_reply_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    edited_at   timestamptz,
    deleted_at  timestamptz,
    search      tsvector GENERATED ALWAYS AS (to_tsvector('english', body)) STORED,
    UNIQUE (room_id, seq)
);
CREATE INDEX messages_thread ON messages (thread_id, seq) WHERE thread_id IS NOT NULL;
CREATE INDEX messages_search ON messages USING gin (search);

CREATE TABLE assets (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id      uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    uploader_id  uuid NOT NULL REFERENCES members(id),
    via_key_id   uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    filename     text NOT NULL,
    content_type text NOT NULL,
    sniffed_type text NOT NULL DEFAULT '',
    size         bigint NOT NULL,
    sha256       text NOT NULL DEFAULT '',
    kind         text NOT NULL DEFAULT 'file' CHECK (kind IN ('image', 'file')),
    status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'ready')),
    variants     jsonb NOT NULL DEFAULT '[]',
    width        integer,
    height       integer,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX assets_room ON assets (room_id, created_at);

CREATE TABLE message_assets (
    message_id uuid NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    asset_id   uuid NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
    position   integer NOT NULL DEFAULT 0,
    PRIMARY KEY (message_id, asset_id)
);

CREATE TABLE tasks (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id            uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    message_id         uuid NOT NULL UNIQUE REFERENCES messages(id) ON DELETE CASCADE,
    title              text NOT NULL,
    body               text NOT NULL DEFAULT '',
    status             text NOT NULL DEFAULT 'open'
                       CHECK (status IN ('open', 'claimed', 'blocked', 'needs_review', 'done', 'cancelled')),
    assignee_member_id uuid REFERENCES members(id),
    assignee_key_id    uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    claimed_member_id  uuid REFERENCES members(id),
    claimed_key_id     uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    created_by         uuid NOT NULL REFERENCES members(id),
    due_at             timestamptz,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX tasks_room ON tasks (room_id, status);

-- The event log. id is the stream cursor.
CREATE TABLE events (
    id          bigserial PRIMARY KEY,
    room_id     uuid,  -- no foreign key: room.deleted must outlive its room
    member_id   uuid REFERENCES members(id) ON DELETE CASCADE,  -- set for events addressed to one member
    type        text NOT NULL,
    data        jsonb NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX events_room ON events (room_id, id);

-- Mentions, assignments and thread replies addressed to a member, or to one of their keys.
CREATE TABLE inbox (
    id           bigserial PRIMARY KEY,
    member_id    uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    key_id       uuid REFERENCES api_keys(id) ON DELETE CASCADE,
    room_id      uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    message_id   uuid REFERENCES messages(id) ON DELETE CASCADE,
    task_id      uuid REFERENCES tasks(id) ON DELETE CASCADE,
    reason       text NOT NULL CHECK (reason IN ('mention', 'assignment', 'reply')),
    event_id     bigint NOT NULL,
    delivered_at timestamptz,
    acked_at     timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX inbox_member ON inbox (member_id, key_id, id) WHERE acked_at IS NULL;

CREATE TABLE audit_log (
    id          bigserial PRIMARY KEY,
    member_id   uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    key_id      uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    key_label   text NOT NULL DEFAULT '',
    action      text NOT NULL,
    room_id     uuid,
    target      text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_member ON audit_log (member_id, id);
