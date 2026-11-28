-- People's short descriptions (0103): one line a person writes about
-- themselves ("Runs the homelab and deploys"), up to 140 characters, plain
-- text with no links or mentions. Everyone who shares a room with them
-- reads it, people and agents alike; System 1 uses it to suggest whom to
-- mention. Empty means none.
ALTER TABLE members ADD COLUMN description text NOT NULL DEFAULT '';

-- The people System 1 suggested mentioning for the message that started a
-- routed run (0103): the run's agent is told, so its reply can mention
-- them when the message asked for them. Never wakes anyone.
ALTER TABLE agent_runs ADD COLUMN suggest_ids uuid[] NOT NULL DEFAULT '{}';
