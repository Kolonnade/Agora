-- Pipeline jobs that nobody can run (0050).
--
-- kinds: the claim kinds a runner said it takes in its last heartbeat
-- (git_status, task_job), so the server knows whether a person has a runner
-- online that takes the pipeline's build and merge jobs (kolo runner
-- --pipeline). An older kolo reports none.
ALTER TABLE runners ADD COLUMN kinds text[] NOT NULL DEFAULT '{}';

-- job_state: the waiting jobs the team's PM was last woken about by a job
-- check, so it is woken once per state.
ALTER TABLE teams ADD COLUMN job_state text NOT NULL DEFAULT '';
