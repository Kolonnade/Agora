-- Watch links (0182): the address of the terminal a run works in, on the
-- runner's Mac (Belfry's web UI, behind the tailnet and the owner's
-- passkey). The runner sends it with the run's heartbeat; it is shown only
-- to the agent's owner, only while the run is running, and cleared when the
-- run leaves running.
ALTER TABLE agent_runs ADD COLUMN IF NOT EXISTS watch_url text NOT NULL DEFAULT '';
