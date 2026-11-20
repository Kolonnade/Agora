-- Invite-only sign-up (docs/invites.md).

-- A link that lets new people create an account, optionally joining a room.
-- Only the hash of its code is stored, like a room invite's.
CREATE TABLE signup_invites (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    token_hash  bytea NOT NULL UNIQUE,
    created_by  uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    room_id     uuid REFERENCES rooms(id) ON DELETE SET NULL,
    note        text NOT NULL DEFAULT '',
    max_uses    integer NOT NULL DEFAULT 1 CHECK (max_uses >= 1),
    uses        integer NOT NULL DEFAULT 0,
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX signup_invites_creator ON signup_invites (created_by, created_at DESC);

-- An address someone typed on an invite page: the identity provider lets it
-- create an account while the approval is unexpired and its invite still
-- valid. Exactly one of invite_id (a sign-up invite) and room_invite_id (a
-- room invite link) is set.
CREATE TABLE signup_approvals (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email           text NOT NULL,
    invite_id       uuid REFERENCES signup_invites(id) ON DELETE CASCADE,
    room_invite_id  uuid REFERENCES invites(id) ON DELETE CASCADE,
    expires_at      timestamptz NOT NULL,
    used_at         timestamptz,
    member_id       uuid REFERENCES members(id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    CHECK ((invite_id IS NULL) <> (room_invite_id IS NULL))
);
CREATE INDEX signup_approvals_email ON signup_approvals (email, expires_at DESC) WHERE used_at IS NULL;
