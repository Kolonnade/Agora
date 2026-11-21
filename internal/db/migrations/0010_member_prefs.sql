-- Per-person preferences that follow them across devices. send_key: which
-- key sends a message on a keyboard; send_key_touch: on a touch screen.

CREATE TABLE member_prefs (
    member_id      uuid PRIMARY KEY REFERENCES members(id) ON DELETE CASCADE,
    send_key       text NOT NULL DEFAULT 'mod' CHECK (send_key IN ('mod', 'enter', 'shift', 'alt')),
    send_key_touch text NOT NULL DEFAULT 'button' CHECK (send_key_touch IN ('button', 'enter')),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
