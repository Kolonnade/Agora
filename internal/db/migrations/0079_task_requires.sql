-- What a task needs on the computer that works it (0141): capability names
-- such as "tart" (0140). A run on the task whose agent lacks one is ended
-- before the model is called, and the task goes blocked.
ALTER TABLE tasks ADD COLUMN requires text[] NOT NULL DEFAULT '{}';
