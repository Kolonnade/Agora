-- A team's project manager (PM): one of its agents, woken when the team's
-- rooms go quiet while it has tasks waiting (a lull check). Per-team
-- settings live on teams.

ALTER TABLE teams
    -- The PM agent. NULL: no PM, no lull checks.
    ADD COLUMN pm_id uuid REFERENCES members(id) ON DELETE SET NULL,
    -- How long the team's rooms must be quiet before a lull check. 0 turns
    -- lull checks off.
    ADD COLUMN lull_minutes integer NOT NULL DEFAULT 30 CHECK (lull_minutes BETWEEN 0 AND 1440),
    -- When the last lull check was decided (asked System 1, or ruled out by
    -- code after a lull), when it last woke the PM, and what the team's
    -- waiting tasks and latest message were then: a check never wakes the
    -- PM twice for the same state.
    ADD COLUMN lull_checked_at timestamptz,
    ADD COLUMN lull_woke_at timestamptz,
    ADD COLUMN lull_state text NOT NULL DEFAULT '';

-- A lull check wakes the PM with a run of its own reason.
ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_reason_check;
ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_reason_check CHECK (reason IN ('mention', 'reply', 'routed', 'check'));
