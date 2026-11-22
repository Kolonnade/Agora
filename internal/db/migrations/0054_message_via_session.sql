-- Session attribution and kolo mcp setup (0058).
--
-- via_session names the interactive session (a person's Claude Code, Codex
-- or OpenCode running kolo mcp) a message was posted from:
-- "<harness>:<presence session id>:<harness session id>", the presence id
-- empty when the session reports no presence. Set only for a person's own
-- key, at most 100 characters of [A-Za-z0-9._:-]; '' for everything else.
ALTER TABLE messages ADD COLUMN via_session text NOT NULL DEFAULT '';

-- purpose says what a connect request mints on approval: a runner key
-- (kolo connect) or a person's key for their own sessions (kolo mcp setup).
ALTER TABLE connect_requests ADD COLUMN purpose text NOT NULL DEFAULT 'runner'
    CHECK (purpose IN ('runner', 'mcp'));
