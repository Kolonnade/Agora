-- Room floors (0099): each person's own arrangement of the rooms they
-- belong to. Every room is always on exactly one floor, and every person
-- has one permanent Ground floor that starts holding all their rooms.
--
-- room_floors:
--   id, member_id  whose arrangement it is (floors are personal: they
--                  change nothing for anyone else)
--   name           1-64 characters, trimmed; the Ground floor is renameable
--   ground         the one permanent floor: it cannot be removed
--   position       the switcher's and the Floors page's order
--
-- room_members gains floor_id: the floor this membership sits on, one of
-- the member's own floors, never NULL -- a room is always on exactly one
-- floor. A floor is removed only once it holds no active rooms, so a
-- Basement room's floor can vanish underneath it; removing a floor then
-- re-points the member's pending-deletion rooms to their Ground floor
-- (RestoreRoom puts them back on the floor they came from, or Ground).
CREATE TABLE room_floors (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    member_id  uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    name       text NOT NULL,
    ground     boolean NOT NULL DEFAULT false,
    position   int NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX room_floors_member ON room_floors (member_id, position, created_at);
-- One Ground floor per member, ever.
CREATE UNIQUE INDEX room_floors_ground ON room_floors (member_id) WHERE ground;

ALTER TABLE room_members
    ADD COLUMN floor_id uuid REFERENCES room_floors(id);

-- A Ground floor for every member who has rooms, and every membership on
-- it: the first run looks exactly like today (one list, no floor chosen).
INSERT INTO room_floors (member_id, name, ground, position)
    SELECT DISTINCT rm.member_id, 'Ground floor', true, 0 FROM room_members rm;
UPDATE room_members rm SET floor_id = f.id
    FROM room_floors f WHERE f.ground AND f.member_id = rm.member_id;
ALTER TABLE room_members ALTER COLUMN floor_id SET NOT NULL;