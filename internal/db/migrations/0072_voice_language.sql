-- Voice messages (0120): the language a person speaks, and the language a
-- clip was transcribed in.
--
-- voice_language is the composer's default choice ('auto' lets Earshot
-- detect it, or a two-letter code from voice.Languages). A choice made in a
-- room stays on that device and overrides it there.
ALTER TABLE member_prefs ADD COLUMN voice_language text NOT NULL DEFAULT 'auto';

-- language is set when the uploader transcribes a clip: Earshot's detected
-- or chosen language, shown as a tag next to the player. Empty means the
-- clip was never transcribed. The transcript itself is not stored.
ALTER TABLE assets ADD COLUMN language text NOT NULL DEFAULT '';
