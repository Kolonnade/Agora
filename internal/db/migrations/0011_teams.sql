-- Teams own tasks. A team is a set of members (people and agents); every
-- member sees and works the team's tasks. A room may be linked to one team,
-- and then its Tasks tab shows that team's tasks. A task is still announced
-- as a message in a room (tasks.room_id), which holds its thread, but who
-- may see and act on it is decided by tasks.team_id.

CREATE TABLE teams (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    slug        text NOT NULL UNIQUE,
    name        text NOT NULL,
    owner_id    uuid NOT NULL REFERENCES members(id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE team_members (
    team_id    uuid NOT NULL REFERENCES teams(id) ON DELETE CASCADE,
    member_id  uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    role       text NOT NULL DEFAULT 'member' CHECK (role IN ('owner', 'member')),
    joined_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (team_id, member_id)
);
CREATE INDEX team_members_member ON team_members (member_id);

-- At most one team per room; a team may have many rooms.
ALTER TABLE rooms ADD COLUMN team_id uuid REFERENCES teams(id) ON DELETE SET NULL;
CREATE INDEX rooms_team ON rooms (team_id) WHERE team_id IS NOT NULL;

ALTER TABLE tasks ADD COLUMN team_id uuid REFERENCES teams(id) ON DELETE CASCADE;

-- Existing tasks: one team per room that has tasks, named after the room,
-- owned by the room's owner, with the room's members, linked to the room.
-- teams.slug is its own namespace, so the room's slug is free to reuse.
CREATE TEMP TABLE room_team ON COMMIT DROP AS
    SELECT r.id AS room_id, gen_random_uuid() AS team_id
    FROM rooms r WHERE EXISTS (SELECT 1 FROM tasks t WHERE t.room_id = r.id);

INSERT INTO teams (id, slug, name, owner_id, created_at)
    SELECT rt.team_id, r.slug, r.name, r.owner_id, r.created_at
    FROM room_team rt JOIN rooms r ON r.id = rt.room_id;

INSERT INTO team_members (team_id, member_id, role, joined_at)
    SELECT rt.team_id, rm.member_id, rm.role, rm.joined_at
    FROM room_team rt JOIN room_members rm ON rm.room_id = rt.room_id;

UPDATE rooms r SET team_id = rt.team_id FROM room_team rt WHERE rt.room_id = r.id;
UPDATE tasks t SET team_id = rt.team_id FROM room_team rt WHERE rt.room_id = t.room_id;

ALTER TABLE tasks ALTER COLUMN team_id SET NOT NULL;
CREATE INDEX tasks_team ON tasks (team_id, status);
