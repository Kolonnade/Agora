-- Dispatch checks (0142): the lead is woken when a task of its team
-- changes status and an agent of the team is free, so work keeps moving
-- in parallel and a blocked task never stalls the rest. dispatch_state is
-- the state (free agents, task statuses) the lead was last woken about.
ALTER TABLE teams ADD COLUMN dispatch_state text NOT NULL DEFAULT '';
