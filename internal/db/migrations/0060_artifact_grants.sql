-- Sharing artifacts (0076). A grant gives one grantee a role on one
-- artifact: viewer (see it, its files and versions) or editor (also publish
-- new versions). The grantee is exactly one of a member (a person or an
-- agent), a room (whoever is in it now and later) or a team (whoever is on
-- it now and later): access is worked out from current membership on every
-- request, so leaving a room or team takes it away at once.
--
-- grantee is the one of member_id, room_id and team_id that is set, so an
-- artifact has at most one grant per grantee; granting again changes the
-- role. granted_by is who gave it (a person or an agent).
--
-- editors_can_share: the owner lets editors share the artifact too. Off by
-- default: only the owner (and their agents with artifacts:share) share.
ALTER TABLE artifacts ADD COLUMN editors_can_share boolean NOT NULL DEFAULT false;

CREATE TABLE artifact_grants (
    id          uuid PRIMARY KEY,
    artifact_id uuid NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    role        text NOT NULL CHECK (role IN ('viewer', 'editor')),
    member_id   uuid REFERENCES members(id) ON DELETE CASCADE,
    room_id     uuid REFERENCES rooms(id) ON DELETE CASCADE,
    team_id     uuid REFERENCES teams(id) ON DELETE CASCADE,
    grantee     uuid GENERATED ALWAYS AS (COALESCE(member_id, room_id, team_id)) STORED,
    granted_by  uuid NOT NULL REFERENCES members(id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CHECK (num_nonnulls(member_id, room_id, team_id) = 1),
    UNIQUE (artifact_id, grantee)
);
CREATE INDEX artifact_grants_member ON artifact_grants (member_id) WHERE member_id IS NOT NULL;
CREATE INDEX artifact_grants_room ON artifact_grants (room_id) WHERE room_id IS NOT NULL;
CREATE INDEX artifact_grants_team ON artifact_grants (team_id) WHERE team_id IS NOT NULL;
