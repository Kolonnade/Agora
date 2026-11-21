-- Work rooms and idle tasks (0023).
--
-- A team's PM may open a work room for a batch of the team's tasks: a room
-- linked to the team, owned by the team's owner, with the batch's agents in
-- it. rooms.opened_by records who opened it and work_room_tasks the tasks it
-- was opened for, so it can be retired once they are all finished (0024).
--
-- A claimed task records when it was claimed and carries a short status
-- note from whoever works it. When the agent that claimed it has had no run
-- queued or running, and nobody has noted or written anything in the
-- task's thread, for the team's idle_minutes, the server wakes the PM with
-- a check naming the task; idle_state is what the task looked like then, so
-- the PM is not woken again for it until something changes.

ALTER TABLE teams
    -- How long a claimed task's agent must be idle before the PM is woken
    -- about it. 0 turns idle checks off.
    ADD COLUMN idle_minutes integer NOT NULL DEFAULT 30 CHECK (idle_minutes BETWEEN 0 AND 1440);

ALTER TABLE tasks
    ADD COLUMN claimed_at timestamptz,
    ADD COLUMN status_note text NOT NULL DEFAULT '',
    ADD COLUMN status_note_at timestamptz,
    ADD COLUMN status_note_by uuid REFERENCES members(id) ON DELETE SET NULL,
    ADD COLUMN idle_state text NOT NULL DEFAULT '',
    ADD COLUMN idle_woke_at timestamptz;

-- Tasks claimed before this migration: the last change is the best guess.
UPDATE tasks SET claimed_at = updated_at WHERE status = 'claimed';

CREATE INDEX tasks_claimed ON tasks (team_id) WHERE status = 'claimed';

ALTER TABLE rooms ADD COLUMN opened_by uuid REFERENCES members(id) ON DELETE SET NULL;

CREATE TABLE work_room_tasks (
    room_id  uuid NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
    task_id  uuid NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    added_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (room_id, task_id)
);
CREATE INDEX work_room_tasks_task ON work_room_tasks (task_id);
