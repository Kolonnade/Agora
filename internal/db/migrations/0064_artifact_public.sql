-- Public artifacts (0092): "Anyone with the link". A public artifact's page
-- /a/{id} opens for anyone, signed in or not, read-only. It is still not
-- listed or searchable for anyone without a grant: public means anyone who
-- has the link, not a directory. Off by default; the owner, or whoever can
-- share it, turns it on and off. An artifact pending deletion is never
-- served, public or not.
ALTER TABLE artifacts ADD COLUMN public boolean NOT NULL DEFAULT false;
