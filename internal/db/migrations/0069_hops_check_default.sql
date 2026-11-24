-- System 1 at the hop limit is on by default (0104).
--
-- At a room's hop limit, Laya judges whether the next agent hand-off is
-- the next step of real work and may continue (up to store.HopCeiling),
-- or holds it for a person, who sees Continue. It was off by default
-- (0037); it is now on for new rooms and every existing room. A room can
-- still turn it off (agent_hops_check).
ALTER TABLE rooms ALTER COLUMN agent_hops_check SET DEFAULT true;
UPDATE rooms SET agent_hops_check = true WHERE NOT agent_hops_check;
