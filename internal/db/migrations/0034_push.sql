-- Web Push (issue 0028, docs/notifications.md#web-push).
--
-- push_subscriptions: one row per browser that turned notifications on.
-- The endpoint is the push service URL the browser gave; p256dh and auth
-- are its encryption keys. A push service answering 404 or 410 deletes the
-- row. Only people subscribe, from their browser session.
CREATE TABLE push_subscriptions (
    id              bigserial PRIMARY KEY,
    member_id       uuid NOT NULL REFERENCES members(id) ON DELETE CASCADE,
    endpoint        text NOT NULL UNIQUE,
    p256dh          text NOT NULL,
    auth            text NOT NULL,
    user_agent      text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    last_success_at timestamptz
);
CREATE INDEX push_subscriptions_member ON push_subscriptions (member_id);

-- The poller looks for due pushes every few seconds (push_due_at and
-- last_push_at live on member_notification_state, from 0018).
CREATE INDEX member_notification_state_push_due ON member_notification_state (push_due_at) WHERE push_due_at IS NOT NULL;
