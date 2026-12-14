-- A task blocked on what it waits on (0191): set when a task goes blocked
-- while one of its waits_on (as set by the same change, or before) is not
-- yet done or cancelled; cleared when it leaves blocked. When the last of
-- them is done, such a task goes back to open (or claimed) by itself and
-- its coder is woken; a task blocked for another reason keeps its status
-- and its coder is told.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS blocked_waiting boolean NOT NULL DEFAULT false;
