-- Warm terminals (0180): the live runtime processes a runner keeps warm,
-- one per agent, room and scope, as its heartbeat reports them, so the
-- agent's page can say "warm in N rooms". warm_stops are the owner's Stop
-- requests from that page, handed to the runner in its next heartbeat's
-- answer and cleared there.
ALTER TABLE runners ADD COLUMN IF NOT EXISTS warm jsonb NOT NULL DEFAULT '[]';
ALTER TABLE runners ADD COLUMN IF NOT EXISTS warm_stops jsonb NOT NULL DEFAULT '[]';
