-- The Agents page's view (0039): a list (the default) or a grid of cards
-- with large avatars. Saved per person so it follows them across devices.

ALTER TABLE member_prefs
    ADD COLUMN agents_view text NOT NULL DEFAULT 'list' CHECK (agents_view IN ('list', 'grid'));
