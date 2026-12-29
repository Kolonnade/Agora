-- A merge takes the commit that was built and reviewed, and no other.
--
-- A build job records what it was compared with: main's commit then, and the
-- repository and branch. A merge job gets the same from the build that was
-- reviewed. review_job_id is that build, for a task under review; a task that
-- goes back to work has none. Tasks in review now have none either: they are
-- built and reviewed once more.
ALTER TABLE task_jobs
    ADD COLUMN main_sha text NOT NULL DEFAULT '',
    ADD COLUMN repo_remote text NOT NULL DEFAULT '',
    ADD COLUMN repo_branch text NOT NULL DEFAULT '';

ALTER TABLE tasks
    ADD COLUMN review_job_id uuid REFERENCES task_jobs (id) ON DELETE SET NULL;
