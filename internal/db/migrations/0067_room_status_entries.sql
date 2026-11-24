-- Live room status entries and agent run watching/stopping (0101).
--
-- System status entries are a separate kind from messages: they have no
-- author, never wake agents, never notify, never count as unread, and never
-- appear in read_room, get_thread, search or an agent's context window.
--
-- agents.share_steps: whether room members other than the agent's owner may
-- see the live step text of its runs (default false: owner only; everyone
-- still sees that the agent is working and for how long).
--
-- agent_runs.cancelled_by: who stopped the run (so the settled status entry
-- can name them).
ALTER TABLE agents
    ADD COLUMN share_steps boolean NOT NULL DEFAULT false;

ALTER TABLE agent_runs
    ADD COLUMN cancelled_by uuid REFERENCES members(id) ON DELETE SET NULL;

CREATE TABLE room_status_entries (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    room_id    uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    thread_id  uuid REFERENCES messages(id) ON DELETE CASCADE,
    run_id     uuid UNIQUE REFERENCES agent_runs(id) ON DELETE CASCADE,
    kind       text NOT NULL,
    state      text NOT NULL CHECK (state IN ('queued', 'running', 'stopped', 'failed')),
    subject_id uuid REFERENCES members(id) ON DELETE SET NULL,
    actor_id   uuid REFERENCES members(id) ON DELETE SET NULL,
    summary    text NOT NULL DEFAULT '',
    steps      jsonb NOT NULL DEFAULT '[]'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    settled_at timestamptz
);

CREATE INDEX room_status_entries_room ON room_status_entries (room_id, updated_at DESC);
CREATE INDEX room_status_entries_settled ON room_status_entries (settled_at) WHERE settled_at IS NOT NULL;
