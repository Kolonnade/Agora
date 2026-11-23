-- Deleting an artifact waits, as deleting a room does (0077).
--
-- Deleting an artifact makes it pending_delete with delete_at set
-- (ARTIFACT_DELETE_AFTER_DAYS, by default the same as rooms): it is gone
-- from lists, search, cards and content links at once, and its owner can
-- restore it until then, with its versions, files and grants as they were.
-- The server's deletion worker moves artifacts past delete_at to 'deleting'
-- and removes every object, then the bucket, then the rows.

ALTER TABLE artifacts
    ADD COLUMN status                text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'pending_delete', 'deleting')),
    ADD COLUMN delete_at             timestamptz,
    ADD COLUMN deleted_by            uuid REFERENCES members(id) ON DELETE SET NULL,
    ADD COLUMN deletion_requested_at timestamptz;

CREATE INDEX artifacts_pending_delete ON artifacts (delete_at) WHERE status = 'pending_delete';
