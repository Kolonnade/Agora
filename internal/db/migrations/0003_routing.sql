-- System 1 routing: an agent's one-line role, and runs the router started.

ALTER TABLE agents ADD COLUMN role text NOT NULL DEFAULT '' CHECK (char_length(role) <= 120);

ALTER TABLE agent_runs DROP CONSTRAINT agent_runs_reason_check;
ALTER TABLE agent_runs ADD CONSTRAINT agent_runs_reason_check CHECK (reason IN ('mention', 'reply', 'routed'));
