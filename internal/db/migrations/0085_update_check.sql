-- The daily update check (0204): one row, so every process sharing the
-- database makes one request a day between them, and a restart makes none.
CREATE TABLE IF NOT EXISTS update_check (
    only_row    boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    checked_at  timestamptz NOT NULL,
    latest      text NOT NULL DEFAULT '',
    notes_url   text NOT NULL DEFAULT ''
);
