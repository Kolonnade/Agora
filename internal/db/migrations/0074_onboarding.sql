-- A guided start for new people (0106).
--
-- starter_room_id is the "Getting started" room Agora made for a person
-- when they finished Welcome. Only people who sign up after this have one:
-- existing members never get a starter room. setup_agent_id is the agent
-- made with "Create the setup agent", which builds the person's teams.
-- Both only point; deleting the room or the agent clears them.
ALTER TABLE members
    ADD COLUMN starter_room_id uuid REFERENCES rooms(id) ON DELETE SET NULL,
    ADD COLUMN setup_agent_id uuid REFERENCES members(id) ON DELETE SET NULL;

-- A team a hosted agent makes belongs to its owner, as its rooms do
-- (0121): the setup agent builds teams for its person, who must be able to
-- rename, lead and delete them, and whose agents the team's lull checks
-- wake. created_by records the agent, which keeps owner rights on that
-- team only (store.teamSelect). Teams agents made before this stay theirs.
ALTER TABLE teams ADD COLUMN created_by uuid REFERENCES members(id) ON DELETE SET NULL;
