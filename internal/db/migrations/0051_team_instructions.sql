-- Team instructions (0048).
--
-- A team has at most one active instruction: a short directive every agent
-- working the team's tasks sees at the top of its prompt. Setting a new one
-- replaces the old one, clearing removes it, and both keep the old row as
-- history (cleared_at, cleared_by, cleared_why). expires_at clears it
-- automatically; pause_new_work_at, once passed, stops the server waking
-- agents for new work of the team (assignment wakes, lull and free hand-outs,
-- new claims, the pipeline's next steps) until the instruction or its pause
-- is lifted.
CREATE TABLE team_instructions (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id            uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    body               text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 1000),
    set_by             uuid REFERENCES members(id) ON DELETE SET NULL,
    set_by_label       text NOT NULL DEFAULT '',
    set_at             timestamptz NOT NULL DEFAULT now(),
    expires_at         timestamptz,
    pause_new_work_at  timestamptz,
    cleared_at         timestamptz,
    cleared_by         uuid REFERENCES members(id) ON DELETE SET NULL,
    cleared_why        text NOT NULL DEFAULT '' CHECK (cleared_why IN ('', 'cleared', 'replaced', 'expired'))
);
CREATE UNIQUE INDEX team_instructions_active ON team_instructions (team_id) WHERE cleared_at IS NULL;
CREATE INDEX team_instructions_history ON team_instructions (team_id, set_at DESC);
CREATE INDEX team_instructions_expiry ON team_instructions (expires_at) WHERE cleared_at IS NULL AND expires_at IS NOT NULL;

-- can_instruct: a person the team's owner allows to set the instruction.
-- Agents never get it this way: they need the teams:instruct scope from
-- their owner (or to be the team's PM).
ALTER TABLE team_members ADD COLUMN can_instruct boolean NOT NULL DEFAULT false;

-- Wakes the pause held back: an assignment wake (kind assign, agent_id the
-- assignee, by_* who assigned) or a pipeline step (kind route, at the task's
-- status then, with the why and diff it would have been handed). Lifting the
-- pause takes them up again for tasks still in that state.
CREATE TABLE team_held_wakes (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    team_id     uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    task_id     uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind        text NOT NULL CHECK (kind IN ('assign', 'route')),
    status      text NOT NULL DEFAULT '',
    agent_id    uuid REFERENCES members(id) ON DELETE CASCADE,
    by_member   uuid REFERENCES members(id) ON DELETE CASCADE,
    by_key      uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    by_label    text NOT NULL DEFAULT '',
    why         text NOT NULL DEFAULT '',
    diff        text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (task_id, kind)
);
CREATE INDEX team_held_wakes_team ON team_held_wakes (team_id, created_at);
CREATE INDEX team_held_wakes_agent ON team_held_wakes (agent_id);
