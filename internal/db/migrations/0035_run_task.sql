-- Task runs (0043).
--
-- A run that belongs to a task starts with only that task: the task, its
-- thread, the trigger and the room's pins, and the runner keeps a CLI session
-- per agent and task. Most task runs are recognised from their trigger (the
-- task's announcement, or a message in its thread); task_id records the ones
-- that are not, such as a top-level hand-off naming a task, whose run the
-- server moves into the task's thread.
ALTER TABLE agent_runs ADD COLUMN task_id uuid REFERENCES tasks(id) ON DELETE SET NULL;
