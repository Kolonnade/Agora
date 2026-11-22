-- Assignment runs (0045).
--
-- Assigning a task to a hosted agent, at creation or by changing the
-- assignee, queues a run for it with its own reason, in the task's thread.
ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_reason_check;
ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_reason_check CHECK (reason IN ('mention', 'reply', 'routed', 'check', 'assignment'));
