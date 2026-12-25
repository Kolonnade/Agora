-- Hands-free voice messages (0271) and reading aloud (0272).
--
-- voice_end is what happens when the person stops talking: 'send' the words,
-- leave them to 'check', or nothing until they 'tap' (0120's recording).
-- voice_wait is how long they may think, in milliseconds. voice_replies says
-- whether the answer to a spoken message is read aloud by itself.
ALTER TABLE member_prefs ADD COLUMN voice_end text NOT NULL DEFAULT 'send';
ALTER TABLE member_prefs ADD COLUMN voice_wait text NOT NULL DEFAULT '250';
ALTER TABLE member_prefs ADD COLUMN voice_replies text NOT NULL DEFAULT 'off';
