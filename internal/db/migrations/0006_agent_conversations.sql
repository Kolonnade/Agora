-- Agents talking to agents: who may wake an agent in each room, per-room
-- limits on agent chains, and why a message held its agent wakes.

-- Set by the agent's owner when adding it to a room. NULL falls back to the
-- agent's mention_policy.
ALTER TABLE room_members ADD COLUMN wake_policy text CHECK (wake_policy IN ('owner', 'room'));

-- NULL takes the server's defaults (3 hops, 30 deliveries per 10 minutes).
ALTER TABLE rooms
    ADD COLUMN agent_hops integer CHECK (agent_hops BETWEEN 0 AND 10),
    ADD COLUMN agent_budget integer CHECK (agent_budget BETWEEN 0 AND 200),
    ADD COLUMN route_agent_messages boolean NOT NULL DEFAULT false;

-- Why a message's agent wakes were held for a person (empty: none, or the
-- hop limit / budget, which the UI works out from hop).
ALTER TABLE messages ADD COLUMN held_reason text NOT NULL DEFAULT '';
