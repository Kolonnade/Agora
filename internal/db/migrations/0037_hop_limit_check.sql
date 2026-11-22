-- System 1 at the hop limit (0036).
--
-- When a room turns this on, an agent hand-off that the hop limit would hold
-- is first judged by System 1 with the whole chain as context. Only a
-- confident "the next step of real work" lets it through, and never past
-- twice the room's hop limit (store.HopCeiling). Off by default.
ALTER TABLE rooms ADD COLUMN agent_hops_check boolean NOT NULL DEFAULT false;
