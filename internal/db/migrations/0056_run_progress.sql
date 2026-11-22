-- Progress reports instead of a wall clock (0064).
--
-- A hosted agent calls report_progress (POST /api/v1/runs/{id}/progress,
-- with its run token) about every 5 minutes. Each report renews the
-- run's lease and is shown on the Agents activity page and the task card.
--
-- agent_runs:
--   progress_at       when the last report came in (NULL: none yet)
--   progress_doing    what the agent said it was doing (up to 200 chars)
--   progress_eta_at   when it expected the run to be done (report time +
--                     eta_minutes); a run 15 minutes past it is overdue
--   progress_percent  how far along it said it was (0-100), if it said
--   progress_task_id  the task the report is about: the one it named, or
--                     the run's task
--   budget_seconds    the time the runner told the agent it has for the
--                     run (sent with each run heartbeat; 0: not known)
ALTER TABLE agent_runs
    ADD COLUMN progress_at timestamptz,
    ADD COLUMN progress_doing text NOT NULL DEFAULT '',
    ADD COLUMN progress_eta_at timestamptz,
    ADD COLUMN progress_percent int CHECK (progress_percent BETWEEN 0 AND 100),
    ADD COLUMN progress_task_id uuid REFERENCES tasks(id) ON DELETE SET NULL,
    ADD COLUMN budget_seconds int NOT NULL DEFAULT 0 CHECK (budget_seconds >= 0);
CREATE INDEX agent_runs_progress_task ON agent_runs (progress_task_id) WHERE status = 'running' AND progress_task_id IS NOT NULL;
