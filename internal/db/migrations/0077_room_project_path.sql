-- A room's project folder (0128): a path on the owner's computers
-- ("~/Developer/brennanMKE/Projects") where agents working in the room
-- start and work. The runner honours it only inside the agent's workspace.
-- Empty: none.
ALTER TABLE rooms ADD COLUMN project_path text NOT NULL DEFAULT '';
