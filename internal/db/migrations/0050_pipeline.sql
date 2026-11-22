-- The status-driven pipeline (0018).
--
-- A team with pipeline on moves each task issue → coder → build → reviewer
-- → merge by its status: the server routes each status change to the role
-- that picks it up next, and kolo runners run the build and merge jobs.

-- New statuses: needs_build (the coder is done; the runner builds and
-- tests), in_review (the build passed; a reviewer reviews), changes_requested
-- (back to the coder: a failed build, a review, a merge conflict) and
-- approved (the runner merges).
ALTER TABLE tasks DROP CONSTRAINT tasks_status_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_status_check CHECK (status IN ('open', 'claimed', 'blocked', 'needs_review',
    'needs_build', 'in_review', 'changes_requested', 'approved', 'done', 'cancelled'));

-- issue: the repository issue (issues/NNNN.md) the task resolves, one task
-- per issue per team. build_failures counts failed builds; merge_commit is
-- the commit the runner merged.
ALTER TABLE tasks
    ADD COLUMN issue text CHECK (issue ~ '^[0-9]{1,6}$'),
    ADD COLUMN build_failures integer NOT NULL DEFAULT 0,
    ADD COLUMN merge_commit text NOT NULL DEFAULT '';
CREATE UNIQUE INDEX tasks_team_issue ON tasks (team_id, issue) WHERE issue IS NOT NULL;

-- pipeline turns the routing on; free_state is what the PM was last woken
-- about when coders were free with open tasks waiting (no repeats).
ALTER TABLE teams
    ADD COLUMN pipeline boolean NOT NULL DEFAULT false,
    ADD COLUMN free_state text NOT NULL DEFAULT '';

-- A member's job on the team's pipeline. The PM stays teams.pm_id.
ALTER TABLE team_members ADD COLUMN duty text NOT NULL DEFAULT ''
    CHECK (duty IN ('', 'planner', 'coder', 'reviewer'));

-- Build and merge jobs for kolo runners: run by the runner that serves the
-- task's coder (agent_id), whose worktree holds the work.
CREATE TABLE task_jobs (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id     uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    team_id     uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    kind        text NOT NULL CHECK (kind IN ('build', 'merge')),
    agent_id    uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    owner_id    uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    status      text NOT NULL DEFAULT 'queued'
                CHECK (status IN ('queued', 'running', 'passed', 'failed', 'conflict', 'error', 'cancelled')),
    attempt     integer NOT NULL DEFAULT 0,
    output      text NOT NULL DEFAULT '',
    diff        text NOT NULL DEFAULT '',
    commit_sha  text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    claimed_at  timestamptz,
    finished_at timestamptz
);
CREATE INDEX task_jobs_queue ON task_jobs (owner_id, status, created_at);
CREATE INDEX task_jobs_task ON task_jobs (task_id, created_at);
