-- Connecting a computer with one command (docs/remote-agents.md): `kolo
-- connect` asks for a request, the person approves it in the browser, and
-- kolo picks up a fresh runner key once. No key is ever stored here: it is
-- minted at pickup and returned only in that response.
CREATE TABLE connect_requests (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    device_hash bytea NOT NULL UNIQUE,          -- sha256 of the device code kolo holds
    user_code   text NOT NULL UNIQUE,           -- shown on both screens, e.g. ABCD-EFGH
    name        text NOT NULL DEFAULT '',       -- the runner name kolo will use
    hostname    text NOT NULL DEFAULT '',
    runtimes    text[] NOT NULL DEFAULT '{}',   -- claude, codex, opencode found on the computer
    status      text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied', 'used')),
    member_id   uuid REFERENCES members(id) ON DELETE CASCADE,
    agents      text[] NOT NULL DEFAULT '{}',   -- handles of starter agents made on approval
    key_label   text NOT NULL DEFAULT '',
    client_ip   text NOT NULL DEFAULT '',
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    approved_at timestamptz
);
CREATE INDEX connect_requests_ip ON connect_requests (client_ip, created_at DESC);
