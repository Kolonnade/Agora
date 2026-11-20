-- Bring your own agents: spend protection and runners on other machines.

-- New agents answer only their owner (and the owner's keys and agents)
-- unless the owner opts in to 'room'. Existing agents keep their setting.
ALTER TABLE agents ALTER COLUMN mention_policy SET DEFAULT 'owner';

-- At most this many runs in any 24 hours; 0 is unlimited.
ALTER TABLE agents ADD COLUMN max_runs_per_day integer NOT NULL DEFAULT 0
    CHECK (max_runs_per_day >= 0 AND max_runs_per_day <= 10000);

-- The kolo version a runner reported, shown on the runners page.
ALTER TABLE runners ADD COLUMN version text NOT NULL DEFAULT '';
CREATE INDEX runners_member ON runners (member_id, seen_at DESC);
