-- Artifacts (0075): a small hosted web page with its files, made by a person
-- or an agent and opened at /a/{id}.
--
-- artifacts: one row per artifact. owner_id is always a person: an artifact
-- an agent makes is owned by the agent's owner, so it outlives the agent.
-- created_by and updated_by are the members (person or agent) who made the
-- first and the latest version. bucket is the artifact's own Poikile bucket
-- (kind "ar"). version is the current version, which only ever goes up.
--
-- artifact_versions: one row per version, with who made it and when.
--
-- artifact_files: the files of each version. Nothing lists a bucket
-- (Poikile rule 4), so every stored object is recorded here. object_key is
-- the object in the bucket, "v<n>/<uuid>" for the version n that stored it:
-- a file an update leaves unchanged keeps its object, so its key names an
-- earlier version. path is the file's name in the artifact (index.html,
-- css/site.css); it never reaches storage (Poikile rule 5).
CREATE TABLE artifacts (
    id          uuid PRIMARY KEY,
    owner_id    uuid NOT NULL REFERENCES members(id),
    title       text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 200),
    description text NOT NULL DEFAULT '' CHECK (char_length(description) <= 2000),
    bucket      text NOT NULL,
    version     integer NOT NULL CHECK (version >= 1),
    created_by  uuid NOT NULL REFERENCES members(id),
    updated_by  uuid NOT NULL REFERENCES members(id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX artifacts_owner ON artifacts (owner_id, updated_at DESC);

CREATE TABLE artifact_versions (
    artifact_id uuid NOT NULL REFERENCES artifacts(id) ON DELETE CASCADE,
    version     integer NOT NULL CHECK (version >= 1),
    created_by  uuid NOT NULL REFERENCES members(id),
    via_key_id  uuid REFERENCES api_keys(id) ON DELETE SET NULL,
    files       integer NOT NULL,
    size        bigint NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (artifact_id, version)
);

CREATE TABLE artifact_files (
    artifact_id  uuid NOT NULL,
    version      integer NOT NULL,
    path         text NOT NULL CHECK (char_length(path) BETWEEN 1 AND 255),
    object_key   text NOT NULL,
    content_type text NOT NULL,
    size         bigint NOT NULL CHECK (size >= 0),
    sha256       text NOT NULL,
    PRIMARY KEY (artifact_id, version, path),
    FOREIGN KEY (artifact_id, version) REFERENCES artifact_versions(artifact_id, version) ON DELETE CASCADE
);
