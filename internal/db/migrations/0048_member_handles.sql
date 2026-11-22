-- Choosing and changing your handle and name (issue 0046,
-- docs/design.md#handles-and-names).
--
-- onboarded_at: when a person finished the Welcome step (chose their name
-- and handle). Until then sign-in keeps copying the provider's name; after
-- it the name is theirs. Every member that exists now keeps their handle and
-- name and is marked onboarded, so nobody is sent through Welcome by this
-- migration. Agents never onboard (the check is for kind = 'person').
ALTER TABLE members ADD COLUMN onboarded_at timestamptz;
UPDATE members SET onboarded_at = created_at;

-- member_handle_history: one row per handle change. For 30 days after a
-- change the old handle stays reserved for the person who had it: @old
-- mentions, assignments and lookups by handle resolve to them, and nobody
-- else (person or agent) can take it. changed_by is who made the change:
-- the person, or an admin.
CREATE TABLE member_handle_history (
    id          bigserial PRIMARY KEY,
    member_id   uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    old_handle  text NOT NULL,
    new_handle  text NOT NULL,
    changed_by  uuid REFERENCES members(id) ON DELETE SET NULL,
    by_admin    boolean NOT NULL DEFAULT false,
    changed_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX member_handle_history_old ON member_handle_history (old_handle, changed_at DESC);
CREATE INDEX member_handle_history_member ON member_handle_history (member_id, changed_at DESC);

-- agora_current_handle maps a handle as written (in a mention, an assignee
-- or a lookup) to the handle that should be looked up: a member's current
-- handle when h was theirs in the last 30 days and nobody holds it now,
-- else h itself.
CREATE FUNCTION agora_current_handle(h text) RETURNS text
LANGUAGE sql STABLE AS $$
    SELECT COALESCE((
        SELECT m.handle FROM member_handle_history hh JOIN members m ON m.id = hh.member_id
        WHERE hh.old_handle = h AND hh.changed_at > now() - interval '30 days'
          AND NOT EXISTS (SELECT 1 FROM members x WHERE x.handle = h)
        ORDER BY hh.changed_at DESC LIMIT 1), h)
$$;
