-- 0081: a deleted agent is marked, not just disabled, so lists can leave it
-- out. It stays a member (its messages keep their author) and stays
-- disabled; restoring it (status active) clears the mark.
ALTER TABLE members ADD COLUMN deleted_at timestamptz;

-- Agents deleted before this: Delete disabled them and removed them from
-- every room, while Disable keeps their rooms. A disabled agent in no room
-- was almost certainly deleted.
UPDATE members m SET deleted_at = m.updated_at
WHERE m.kind = 'agent' AND m.status = 'disabled'
  AND NOT EXISTS (SELECT 1 FROM room_members rm WHERE rm.member_id = m.id);
