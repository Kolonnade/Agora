-- Rooms a hosted agent creates belong to its owner (0121).
--
-- An agent's room was owned by the agent, so its person could not invite
-- anyone to it, delete, retire or rename it, and it would be orphaned with
-- the agent. Now the person owns it; created_by records the agent that
-- made it, which keeps owner rights in that room only (store.roomCols).
ALTER TABLE rooms ADD COLUMN created_by uuid REFERENCES members(id) ON DELETE SET NULL;

-- Existing agent-owned rooms move to the agent's owner.
CREATE TEMP TABLE agent_rooms ON COMMIT DROP AS
    SELECT r.id AS room_id, r.owner_id AS agent_id, m.owner_id AS person_id
    FROM rooms r JOIN members m ON m.id = r.owner_id
    WHERE m.kind = 'agent' AND m.owner_id IS NOT NULL;

UPDATE rooms r SET created_by = a.agent_id, owner_id = a.person_id
    FROM agent_rooms a WHERE r.id = a.room_id;

-- The person needs a Ground floor for rooms they are put in (0099).
INSERT INTO room_floors (member_id, name, ground, position)
    SELECT DISTINCT a.person_id, 'Ground floor', true, 0 FROM agent_rooms a
    ON CONFLICT DO NOTHING;

UPDATE room_members rm SET role = 'member'
    FROM agent_rooms a WHERE rm.room_id = a.room_id AND rm.member_id = a.agent_id;

INSERT INTO room_members (room_id, member_id, role, floor_id)
    SELECT a.room_id, a.person_id, 'owner', f.id FROM agent_rooms a
    JOIN room_floors f ON f.member_id = a.person_id AND f.ground
    ON CONFLICT (room_id, member_id) DO UPDATE SET role = 'owner';
