-- What happens when a task run ends (0060).
--
-- A coder ends each run with a next step (continue, review, blocked,
-- waiting, done), given with update_task's `next` or as the last line of
-- its final message. The server reads it when the run finishes and decides
-- once what to do; Laya (System 1) decides when the step is missing or
-- unclear.
--
-- agent_runs:
--   task_worker  the run's agent had claimed the run's task when the run
--                started (so a run that sets its task back to open is
--                still the task's worker when it ends)
--   next_step    the next step the agent gave during the run (update_task)
--   end_action   what the server did when the run ended: continue, review,
--                blocked, waiting, done, wake_pm, notify_owner, leave, none
--                ('' : no decision, not a task run)
--   end_reason   one line on why
--   end_by       who decided: agent (its step), status (the task's status),
--                laya, fallback (Laya unsure or down), limit (a cap)
ALTER TABLE agent_runs
    ADD COLUMN task_worker boolean NOT NULL DEFAULT false,
    ADD COLUMN next_step text NOT NULL DEFAULT '',
    ADD COLUMN end_action text NOT NULL DEFAULT '',
    ADD COLUMN end_reason text NOT NULL DEFAULT '',
    ADD COLUMN end_by text NOT NULL DEFAULT '';
CREATE INDEX agent_runs_task ON agent_runs (task_id, agent_id, created_at DESC) WHERE task_id IS NOT NULL;

-- A task whose last run ended unfinished with nothing queued (Laya chose
-- leave, or a limit held the continue): the idle check looks at it after
-- the team's run_end_minutes, not its idle_minutes. run_end_agent_id is
-- the agent whose run it was (the task may be open again). Cleared by the
-- next status change.
ALTER TABLE tasks
    ADD COLUMN run_end_agent_id uuid REFERENCES members(id) ON DELETE SET NULL,
    ADD COLUMN run_end_at timestamptz;

-- max_continues: automatic continue runs in a row on one task before the
-- PM is woken instead. run_end_minutes: the short idle recheck.
ALTER TABLE teams
    ADD COLUMN max_continues int NOT NULL DEFAULT 6 CHECK (max_continues BETWEEN 0 AND 50),
    ADD COLUMN run_end_minutes int NOT NULL DEFAULT 5 CHECK (run_end_minutes BETWEEN 0 AND 1440);

-- A continue run's reason, and the owner's inbox item when a run end
-- needs a person ('attention'). Added without restating the lists: other
-- migrations add values too.
DO $$
DECLARE def text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO def FROM pg_constraint
        WHERE conname = 'agent_runs_reason_check' AND conrelid = 'agent_runs'::regclass;
    IF def IS NOT NULL AND position('''continue''' IN def) = 0 THEN
        EXECUTE 'ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_reason_check';
        EXECUTE 'ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_reason_check ' ||
            replace(def, 'ARRAY[', 'ARRAY[''continue''::text, ');
    END IF;
    SELECT pg_get_constraintdef(oid) INTO def FROM pg_constraint
        WHERE conname = 'inbox_reason_check' AND conrelid = 'inbox'::regclass;
    IF def IS NOT NULL AND position('''attention''' IN def) = 0 THEN
        EXECUTE 'ALTER TABLE inbox DROP CONSTRAINT inbox_reason_check';
        EXECUTE 'ALTER TABLE inbox ADD CONSTRAINT inbox_reason_check ' ||
            replace(def, 'ARRAY[', 'ARRAY[''attention''::text, ');
    END IF;
END $$;
