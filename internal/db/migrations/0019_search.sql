-- Search beyond messages (issue 0026): tasks, pinned notes and file names
-- get the same kind of generated tsvector as messages.search, each with a
-- GIN index. Partial words are matched with prefix queries ("deplo:*"),
-- which these indexes serve, so no extension (pg_trgm) is needed.

ALTER TABLE tasks ADD COLUMN search tsvector GENERATED ALWAYS AS (
    setweight(to_tsvector('english', title), 'A') ||
    setweight(to_tsvector('english', body), 'B') ||
    setweight(to_tsvector('english', status_note), 'C')) STORED;
CREATE INDEX tasks_search ON tasks USING gin (search);

-- Only standalone notes have a body; a pinned message is searched as the
-- message itself.
ALTER TABLE pins ADD COLUMN search tsvector GENERATED ALWAYS AS (to_tsvector('english', body)) STORED;
CREATE INDEX pins_search ON pins USING gin (search);

-- File names split into words at punctuation ("q3-report_v2.pdf" is "q3
-- report v2 pdf"), unstemmed.
ALTER TABLE assets ADD COLUMN search tsvector GENERATED ALWAYS AS (
    to_tsvector('simple', regexp_replace(filename, '[^[:alnum:]]+', ' ', 'g'))) STORED;
CREATE INDEX assets_search ON assets USING gin (search);

-- Searches with filters but no words ("from:@ana has:file") and "newest
-- first" walk a room's messages by time.
CREATE INDEX messages_room_time ON messages (room_id, created_at DESC) WHERE deleted_at IS NULL;
