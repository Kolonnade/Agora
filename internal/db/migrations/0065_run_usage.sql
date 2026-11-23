-- What agent runs cost, and what explains it (0097).
--
-- kolo reads each run's tokens and cost from the CLI's own output (Claude
-- Code's stream-json result, Codex's exec --json turns, OpenCode's
-- step_finish events) and sends them with the run's finish, with how the
-- session and the prompt looked. NULL usage_at: the run reported none (an
-- older kolo, a run that never started a CLI).
--
-- agent_runs:
--   usage_at           when the usage was reported
--   usage_runtime      claude, codex or opencode
--   usage_model        the model that did the work ('' unknown)
--   input_tokens       fresh input (cache reads and writes not included)
--   output_tokens      output, reasoning included
--   reasoning_tokens   the reasoning part of the output
--   cache_read_tokens, cache_write_tokens
--   cost_usd           NULL: no price known
--   cost_kind          billed (paid per token: an API key, OpenRouter),
--                      api_equivalent (a subscription login: what the
--                      tokens would cost through the API) or unknown
--   model_turns, tool_calls   as the runtime reported them (0: not)
--   fresh              the run started a new CLI session
--   fresh_reason       why (no_session, instructions_changed,
--                      profile_switched, session_full, resume_failed)
--   session_turns, session_chars  a resumed session's size before the run
--   prompt_chars       the prompt kolo built (system + user)
--   prompt_parts       its parts in characters (context_messages: a count)
--   cli_ms             how long the CLI ran
ALTER TABLE agent_runs
    ADD COLUMN usage_at timestamptz,
    ADD COLUMN usage_runtime text NOT NULL DEFAULT '',
    ADD COLUMN usage_model text NOT NULL DEFAULT '',
    ADD COLUMN input_tokens bigint NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    ADD COLUMN output_tokens bigint NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    ADD COLUMN reasoning_tokens bigint NOT NULL DEFAULT 0 CHECK (reasoning_tokens >= 0),
    ADD COLUMN cache_read_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_read_tokens >= 0),
    ADD COLUMN cache_write_tokens bigint NOT NULL DEFAULT 0 CHECK (cache_write_tokens >= 0),
    ADD COLUMN cost_usd numeric(14, 6) CHECK (cost_usd >= 0),
    ADD COLUMN cost_kind text CHECK (cost_kind IN ('billed', 'api_equivalent', 'unknown')),
    ADD COLUMN model_turns int NOT NULL DEFAULT 0 CHECK (model_turns >= 0),
    ADD COLUMN tool_calls int NOT NULL DEFAULT 0 CHECK (tool_calls >= 0),
    ADD COLUMN fresh boolean,
    ADD COLUMN fresh_reason text NOT NULL DEFAULT '',
    ADD COLUMN session_turns int NOT NULL DEFAULT 0 CHECK (session_turns >= 0),
    ADD COLUMN session_chars bigint NOT NULL DEFAULT 0 CHECK (session_chars >= 0),
    ADD COLUMN prompt_chars bigint NOT NULL DEFAULT 0 CHECK (prompt_chars >= 0),
    ADD COLUMN prompt_parts jsonb,
    ADD COLUMN cli_ms bigint NOT NULL DEFAULT 0 CHECK (cli_ms >= 0);
-- Usage over a period, by room (the room's usage) and by agent.
CREATE INDEX agent_runs_usage_room ON agent_runs (room_id, usage_at) WHERE usage_at IS NOT NULL;
CREATE INDEX agent_runs_usage_agent ON agent_runs (agent_id, usage_at) WHERE usage_at IS NOT NULL;
CREATE INDEX agent_runs_reply ON agent_runs (reply_message_id) WHERE reply_message_id IS NOT NULL;
