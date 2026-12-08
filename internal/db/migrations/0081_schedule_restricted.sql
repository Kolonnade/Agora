-- Restricted schedules (0162): a schedule an agent made after reading a
-- connected server's content (mail and the like) in the same run. Its runs
-- start as such a run does once it has read that content (0138): they may
-- read connected servers and post in their room, but not run commands for
-- the owner, share, or change standing settings. Only the owner clears it.
ALTER TABLE agent_schedules ADD COLUMN restricted boolean NOT NULL DEFAULT false;
