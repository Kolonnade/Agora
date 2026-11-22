-- The agents activity page (0038). A runner reports its --concurrency and
-- its worker processes (0040: an active one, and an old one draining after
-- a reload), each with its pid, kolo version, state and runs in progress.
-- concurrency 0 means the runner did not say (a kolo from before 0038).

ALTER TABLE runners
    ADD COLUMN concurrency integer NOT NULL DEFAULT 0,
    ADD COLUMN workers     jsonb   NOT NULL DEFAULT '[]';
