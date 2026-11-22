-- Agent profiles (0037).
--
-- An agent keeps several named profiles, each a runtime, model and effort,
-- and exactly one is active. agents.runtime, model and effort stay, and
-- always hold the active profile's settings, so everything that reads them
-- (claiming runs, runner online checks, the API's top-level fields) keeps
-- working. Credentials never live here: they stay on the runner.
CREATE TABLE agent_profiles (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id   uuid NOT NULL REFERENCES agents(member_id) ON DELETE CASCADE,
    name       text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40),
    runtime    text NOT NULL CHECK (runtime IN ('claude', 'codex', 'opencode')),
    model      text NOT NULL DEFAULT '',
    effort     text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX agent_profiles_name ON agent_profiles (agent_id, lower(name));

ALTER TABLE agents ADD COLUMN active_profile_id uuid REFERENCES agent_profiles(id);

-- Every existing agent gets one profile, A, holding its current settings.
INSERT INTO agent_profiles (agent_id, name, runtime, model, effort, created_at, updated_at)
    SELECT member_id, 'A', runtime, model, effort, created_at, updated_at FROM agents;
UPDATE agents g SET active_profile_id = p.id FROM agent_profiles p WHERE p.agent_id = g.member_id;
