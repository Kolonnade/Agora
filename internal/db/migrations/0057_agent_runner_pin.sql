-- Pin an agent to one runner, and what each runner's computer is like (0067).
--
-- agents.runner_key_id: the runner (a runner is its key, runners.key_id) the
-- agent's runs go to. NULL: any of the owner's runners that has the agent's
-- runtime, as before. Only that runner claims the agent's runs; when it is
-- offline they wait. Deleting the runner's key unpins the agent.
--
-- runners.environment: what the runner reported about its computer with its
-- heartbeat: {"os", "os_version", "arch", "hardware", "cpus", "memory_mb",
-- "sandbox", "network", "tools": [...], "postgres": bool, "browser"}. No
-- secrets, environment values or user names.
--
-- runners.notes: the owner's notes for the computer (kolo config set
-- --runner-notes), up to 500 characters, shown on the Runners page and given
-- to every run on it.
ALTER TABLE agents ADD COLUMN runner_key_id uuid REFERENCES runners(key_id) ON DELETE SET NULL;
CREATE INDEX agents_runner_key ON agents (runner_key_id) WHERE runner_key_id IS NOT NULL;

ALTER TABLE runners
    ADD COLUMN environment jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN notes text NOT NULL DEFAULT '' CHECK (char_length(notes) <= 500);
