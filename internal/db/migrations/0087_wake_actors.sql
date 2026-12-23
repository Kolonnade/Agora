-- Who a rule's wake comes from (0220). A status, reviewer or assignment
-- wakes an agent only when the member who set it may wake that agent
-- (its wake policy), so each keeps who set it:
--   assigned_by   who set the assignee
--   reviewer_by   who set the reviewer
--   status_by     who last changed the status (NULL: the server's rules)
--   text_by       who last wrote the title or body, or assigned the task
--                 as it was
-- status_note_by (0025) is who wrote the status note. NULL is unknown:
-- it counts as the agent's owner's side only on a team of the owner alone.
ALTER TABLE tasks ADD COLUMN assigned_by uuid REFERENCES members(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN reviewer_by uuid REFERENCES members(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN status_by uuid REFERENCES members(id) ON DELETE SET NULL;
ALTER TABLE tasks ADD COLUMN text_by uuid REFERENCES members(id) ON DELETE SET NULL;

-- A rule's run: wake_by is the member whose change woke it, shown as its
-- request's author; wake_mixed says the request also quotes someone the
-- agent's owner doesn't answer for, so it is shown as from Agora instead.
ALTER TABLE agent_runs ADD COLUMN wake_by uuid REFERENCES members(id) ON DELETE SET NULL;
ALTER TABLE agent_runs ADD COLUMN wake_mixed boolean NOT NULL DEFAULT false;
