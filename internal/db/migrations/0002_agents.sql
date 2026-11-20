-- Hosted agents: members backed by a coding-agent CLI, run by a runner.

ALTER TABLE members ALTER COLUMN subject DROP NOT NULL;
ALTER TABLE members
    ADD COLUMN kind text NOT NULL DEFAULT 'person' CHECK (kind IN ('person', 'agent')),
    ADD COLUMN owner_id uuid REFERENCES members(id) ON DELETE CASCADE,
    ADD COLUMN avatar_image bytea,
    ADD COLUMN avatar_version integer NOT NULL DEFAULT 0,
    ADD CONSTRAINT members_agent_owner CHECK ((kind = 'agent') = (owner_id IS NOT NULL)),
    ADD CONSTRAINT members_person_subject CHECK (kind = 'agent' OR subject IS NOT NULL);
CREATE INDEX members_owner ON members (owner_id) WHERE owner_id IS NOT NULL;

CREATE TABLE agents (
    member_id      uuid PRIMARY KEY REFERENCES members(id) ON DELETE CASCADE,
    runtime        text NOT NULL CHECK (runtime IN ('claude', 'codex', 'opencode')),
    model          text NOT NULL DEFAULT '',
    effort         text NOT NULL DEFAULT '',
    instructions   text NOT NULL DEFAULT '',
    scopes         text[] NOT NULL,
    access         text NOT NULL DEFAULT 'workspace' CHECK (access IN ('chat', 'workspace', 'full')),
    mention_policy text NOT NULL DEFAULT 'room' CHECK (mention_policy IN ('owner', 'room')),
    shared         boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);

-- Runners report in with their key; one row per key.
CREATE TABLE runners (
    key_id     uuid PRIMARY KEY REFERENCES api_keys(id) ON DELETE CASCADE,
    member_id  uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    name       text NOT NULL DEFAULT '',
    hostname   text NOT NULL DEFAULT '',
    runtimes   jsonb NOT NULL DEFAULT '{}',
    seen_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agent_runs (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id         uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    room_id          uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    message_id       uuid REFERENCES messages(id) ON DELETE CASCADE,
    thread_id        uuid REFERENCES messages(id) ON DELETE CASCADE,
    reason           text NOT NULL CHECK (reason IN ('mention', 'reply')),
    status           text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed', 'cancelled')),
    attempts         integer NOT NULL DEFAULT 0,
    runner_key_id    uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    token_key_id     uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    reply_message_id uuid REFERENCES messages(id) ON DELETE SET NULL,
    error            text NOT NULL DEFAULT '',
    lease_until      timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    started_at       timestamptz,
    finished_at      timestamptz
);
CREATE INDEX agent_runs_open ON agent_runs (created_at) WHERE status IN ('queued', 'running');
CREATE INDEX agent_runs_agent ON agent_runs (agent_id, created_at DESC);
