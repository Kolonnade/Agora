-- A task's home runner (0055).
--
-- A pipeline task's worktree (0018) exists only on the computer whose runner
-- first ran the task's coder. pipeline_runner_id is that runner (a runner is
-- its key: a reload keeps it, 0040): the task's build and merge jobs and its
-- coder's runs are handed only to it. NULL: not pinned yet (any runner of
-- the owner, as before).
--
-- pipeline_move is a move the owner asked for (kolo task move-worktree) that
-- the new home runner has not made the worktree for yet: {"from": the old
-- runner's name, "remote": the git remote to fetch the branch from ("" for
-- origin), "main": restart from the main branch}. NULL when none is pending.
ALTER TABLE tasks
    ADD COLUMN pipeline_runner_id uuid REFERENCES runners(key_id) ON DELETE SET NULL,
    ADD COLUMN pipeline_move jsonb;
CREATE INDEX tasks_pipeline_runner ON tasks (pipeline_runner_id) WHERE pipeline_runner_id IS NOT NULL;

-- runner_id: the runner that claimed the job.
ALTER TABLE task_jobs ADD COLUMN runner_id uuid REFERENCES runners(key_id) ON DELETE SET NULL;
