-- How many times a task went back from needs_review to open. Agent hand-offs
-- in a task's thread are capped by this instead of the hop limit.

ALTER TABLE tasks ADD COLUMN review_rounds integer NOT NULL DEFAULT 0;
