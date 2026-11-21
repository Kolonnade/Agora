-- Color themes (0031). theme: one of five palettes, each with a light and
-- a dark version; appearance: which version, or the system's choice.

ALTER TABLE member_prefs
    ADD COLUMN theme      text NOT NULL DEFAULT 'phosphor' CHECK (theme IN ('phosphor', 'amber', 'cobalt', 'orchid', 'graphite')),
    ADD COLUMN appearance text NOT NULL DEFAULT 'system' CHECK (appearance IN ('system', 'light', 'dark'));
