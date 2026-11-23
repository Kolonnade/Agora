-- Finding artifacts (0078): titles and descriptions are searched like tasks
-- (0026), with a generated tsvector and a GIN index. The list page and
-- search order artifacts by when they were last updated.
ALTER TABLE artifacts ADD COLUMN search tsvector GENERATED ALWAYS AS (
    setweight(to_tsvector('english', title), 'A') ||
    setweight(to_tsvector('english', description), 'B')) STORED;
CREATE INDEX artifacts_search ON artifacts USING gin (search);
CREATE INDEX artifacts_updated ON artifacts (updated_at DESC, id);
