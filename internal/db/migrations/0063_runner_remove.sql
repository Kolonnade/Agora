-- Removing a runner from the web (0088).
--
-- runners.remove_requested_at: its owner pressed Remove on Run your agents
-- while it was online. From then on it is gone from the runners list, its
-- agents are unpinned, it claims nothing, and its next heartbeat tells it to
-- remove itself (kolo runner disconnect: drain, unload its service, revoke
-- its own key, delete its profile). A runner that goes offline instead, or
-- has not done so within 30 minutes, is forgotten and its runner key revoked
-- the next time its owner's runners are listed.
ALTER TABLE runners ADD COLUMN remove_requested_at timestamptz;
