-- Retired rooms (0024).
--
-- A room's owner (or a team's PM, for a work room it opened) may retire a
-- room: it is archived, read-only (no messages, replies, edits, uploads,
-- pins, tasks, claims, invites, agent wakes or checks) but kept, listed and
-- readable, searchable and downloadable for good. Its owner may un-retire
-- it at any time. Retiring never deletes anything: deleting a room is its
-- own action (0032). The room stays active (status) while retired.

ALTER TABLE rooms
    ADD COLUMN retired_at timestamptz,
    ADD COLUMN retired_by uuid REFERENCES members(id) ON DELETE SET NULL;

-- A work room (0023) is retired automatically once every task it was opened
-- for is done or cancelled and it has been quiet this many days. 0 is off.
ALTER TABLE teams
    ADD COLUMN retire_after_days integer NOT NULL DEFAULT 0 CHECK (retire_after_days BETWEEN 0 AND 365);
