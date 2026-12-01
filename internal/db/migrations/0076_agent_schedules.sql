-- Schedules (0126): an agent runs in a room at set local times, with a
-- fixed prompt, managed through kolo. The clock is on the owner's runners:
-- each installs every schedule of its owner's agents as a native OS job
-- (launchd, systemd) that asks the server when a slot comes. The server
-- decides: the first eligible fire for a slot queues a run with reason
-- 'schedule', bound to that runner; every other fire is told not to run.
--
-- times are local wall-clock times ("07:15") in tz, so a DST change keeps
-- 07:15 at 07:15. days is a 7-bit mask of weekdays, bit 0 Sunday (127:
-- every day). active_since is when the schedule last became active with
-- its current times (created, resumed, retimed): slots before it are never
-- counted as missed.
CREATE TABLE agent_schedules (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id      uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    room_id       uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    name          text NOT NULL CHECK (length(name) BETWEEN 1 AND 80),
    prompt        text NOT NULL CHECK (length(prompt) BETWEEN 1 AND 8000),
    times         text[] NOT NULL CHECK (cardinality(times) BETWEEN 1 AND 24),
    days          int NOT NULL DEFAULT 127 CHECK (days BETWEEN 1 AND 127),
    tz            text NOT NULL,
    enabled       boolean NOT NULL DEFAULT true,
    active_since  timestamptz NOT NULL DEFAULT now(),
    created_by    uuid REFERENCES members(id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX agent_schedules_agent ON agent_schedules (agent_id, created_at);

-- A schedule's fires: one row per slot a runner fired and the server
-- accepted (the run it queued), or a failure a runner reported for a slot
-- it could not fire (kolo would not start, the network was down). The
-- run's outcome is read from agent_runs. Refused fires (another runner
-- won, the schedule changed) are not kept.
CREATE TABLE schedule_fires (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    schedule_id   uuid NOT NULL REFERENCES agent_schedules(id) ON DELETE CASCADE,
    slot_at       timestamptz NOT NULL,
    runner_key_id uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    runner        text NOT NULL DEFAULT '',
    run_id        uuid REFERENCES agent_runs(id) ON DELETE SET NULL,
    error         text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now()
);
-- One accepted fire per slot: the first runner wins.
CREATE UNIQUE INDEX schedule_fires_slot ON schedule_fires (schedule_id, slot_at) WHERE error = '';
CREATE INDEX schedule_fires_recent ON schedule_fires (schedule_id, slot_at DESC);

-- The schedule that fired a run, and the runner the run is bound to (the
-- one that fired it): only that runner claims it.
ALTER TABLE agent_runs
    ADD COLUMN schedule_id uuid REFERENCES agent_schedules(id) ON DELETE SET NULL,
    ADD COLUMN bound_runner_key_id uuid REFERENCES api_keys(id) ON DELETE SET NULL;

-- A scheduled run's reason. Added without restating the list: other
-- migrations add values too.
DO $$
DECLARE def text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO def FROM pg_constraint
        WHERE conname = 'agent_runs_reason_check' AND conrelid = 'agent_runs'::regclass;
    IF def IS NOT NULL AND position('''schedule''' IN def) = 0 THEN
        EXECUTE 'ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_reason_check';
        EXECUTE 'ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_reason_check ' ||
            replace(def, 'ARRAY[', 'ARRAY[''schedule''::text, ');
    END IF;
END $$;
