-- Links made with `agora setup-link` on the server (docs/invites.md), for an
-- Agora that sends no email. 'setup' creates the first account; 'recover'
-- adds a way to sign in to one member's account. Only the hash is stored.
CREATE TABLE setup_links (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    kind        text NOT NULL CHECK (kind IN ('setup', 'recover')),
    token_hash  bytea NOT NULL UNIQUE,
    member_id   uuid REFERENCES members(id) ON DELETE CASCADE,
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    CHECK ((kind = 'recover') = (member_id IS NOT NULL))
);

-- An approval now comes from exactly one of three links.
ALTER TABLE signup_approvals ADD COLUMN setup_link_id uuid REFERENCES setup_links(id) ON DELETE CASCADE;
ALTER TABLE signup_approvals DROP CONSTRAINT signup_approvals_check;
ALTER TABLE signup_approvals ADD CONSTRAINT signup_approvals_one_link
    CHECK (num_nonnulls(invite_id, room_invite_id, setup_link_id) = 1);
