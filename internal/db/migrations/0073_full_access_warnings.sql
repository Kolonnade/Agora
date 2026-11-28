-- Full-access warnings (0107).
--
-- mention_policy owner_only: only messages the agent's owner posts wake it,
-- never another agent (the owner's own included) and never anyone else. It
-- wins over a room's wake_policy.
ALTER TABLE agents DROP CONSTRAINT agents_mention_policy_check;
ALTER TABLE agents ADD CONSTRAINT agents_mention_policy_check CHECK (mention_policy IN ('owner', 'room', 'owner_only'));

-- A person's dismissal of one warning on one agent: it hides the warning
-- until `until` (7 days), unless the setup gets riskier than `level`, the
-- warning's level when it was dismissed.
CREATE TABLE agent_warning_dismissals (
    member_id  uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    agent_id   uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    warning    text NOT NULL CHECK (warning IN ('others_can_wake', 'small_model')),
    level      integer NOT NULL,
    until      timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (member_id, agent_id, warning)
);
