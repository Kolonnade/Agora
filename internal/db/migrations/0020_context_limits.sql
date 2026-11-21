-- Recent activity only (0025).
--
-- A run's context reads only messages newer than the team's context_days and
-- at most context_messages of them (whichever is smaller); NULL takes the
-- server's default (CONTEXT_DAYS, CONTEXT_WINDOW). 0 days turns the age
-- limit off. Older history stays in the room and agents can read it with
-- their tools.
ALTER TABLE teams
    ADD COLUMN context_days integer CHECK (context_days BETWEEN 0 AND 365),
    ADD COLUMN context_messages integer CHECK (context_messages BETWEEN 1 AND 200);

-- The hand-off chain is followed from a message to the run whose token
-- posted it (messages.via_key_id = agent_runs.token_key_id), then to the
-- message that woke that run, so it does not depend on the age limit.
CREATE INDEX agent_runs_token ON agent_runs (token_key_id) WHERE token_key_id IS NOT NULL;
