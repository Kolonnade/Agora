-- Agents whose wake a message held (hop limit, room budget or a guard stop),
-- so a person can let them continue; and an inbox item telling their owners.

ALTER TABLE messages ADD COLUMN held_agents uuid[];

ALTER TABLE inbox DROP CONSTRAINT inbox_reason_check;
ALTER TABLE inbox ADD CONSTRAINT inbox_reason_check CHECK (reason IN ('mention', 'assignment', 'reply', 'held'));
