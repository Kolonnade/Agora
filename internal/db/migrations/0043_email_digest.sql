-- The evening email digest (issue 0029, docs/notifications.md#evening-email).
--
-- Every 15 minutes the job looks for people with uncleared items that were
-- not emailed yet. The settings and last_digest_local_date it uses are on
-- member_notification_state (0018).
CREATE INDEX notification_items_unemailed ON notification_items (member_id) WHERE cleared_at IS NULL AND emailed_at IS NULL;
