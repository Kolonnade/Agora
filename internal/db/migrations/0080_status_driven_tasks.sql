-- Status-driven tasks (0152–0156, docs/status-driven-tasks.md).
-- reviewer: who reviews the task now, picked by its coder at needs_review
-- (0152); reviewers: whom the lead allowed (empty: anyone in the room but
-- the coder). waits_on: tasks this one waits on (0156). rest_wakes: how
-- often the resting rule re-woke the task's owner since its status last
-- changed (0154): once, then the task is set blocked.
ALTER TABLE tasks ADD COLUMN reviewer_member_id uuid REFERENCES members(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN reviewers uuid[] NOT NULL DEFAULT '{}';
ALTER TABLE tasks ADD COLUMN waits_on uuid[] NOT NULL DEFAULT '{}';
ALTER TABLE tasks ADD COLUMN rest_wakes int NOT NULL DEFAULT 0;
-- A run woken by a fixed rule has no message (0153): wake_text is what it
-- is told, in place of a trigger. task_status is its task's status when
-- the run was claimed, so its end knows whether the run changed it.
ALTER TABLE agent_runs ADD COLUMN wake_text text NOT NULL DEFAULT '';
ALTER TABLE agent_runs ADD COLUMN task_status text NOT NULL DEFAULT '';
-- The reasons of those runs (0153): 'status', the one member a status
-- change is for; 'queue', the team's lead with the queue. Added without
-- restating the list: other migrations add values too.
DO $$
DECLARE def text;
BEGIN
    SELECT pg_get_constraintdef(oid) INTO def FROM pg_constraint
        WHERE conname = 'agent_runs_reason_check' AND conrelid = 'agent_runs'::regclass;
    IF def IS NOT NULL AND position('''status''' IN def) = 0 THEN
        EXECUTE 'ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_reason_check';
        EXECUTE 'ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_reason_check ' ||
            replace(def, 'ARRAY[', 'ARRAY[''status''::text, ''queue''::text, ');
    END IF;
END $$;
