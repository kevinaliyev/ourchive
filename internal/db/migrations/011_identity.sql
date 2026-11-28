-- Identity phase 2: account keys, devices, rosters, key sign-in and admin labels.
-- See docs/identity-and-devices-design.md §7.

-- Admin-only note on a member. Returned by admin endpoints only, never to the member.
ALTER TABLE users ADD COLUMN admin_label TEXT NOT NULL DEFAULT '';
-- Avatar uploaded by the app at join or on a profile update, stored per hub.
ALTER TABLE users ADD COLUMN avatar BLOB;
ALTER TABLE users ADD COLUMN avatar_type TEXT NOT NULL DEFAULT '';

-- Per-hub account keys (derived in the app from the person's master secret).
CREATE TABLE IF NOT EXISTS account_keys (
    id          TEXT PRIMARY KEY,
    user_id     TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    pubkey      BLOB NOT NULL UNIQUE,
    persona     INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL,
    revoked_at  TEXT,
    replaced_by TEXT
);
CREATE INDEX IF NOT EXISTS idx_account_keys_user ON account_keys(user_id);

-- Device keys certified by an account key. A device is recorded the first time it
-- joins, links or signs in; revoked_at is sticky.
CREATE TABLE IF NOT EXISTS devices (
    id             TEXT PRIMARY KEY,
    user_id        TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_key_id TEXT NOT NULL REFERENCES account_keys(id) ON DELETE CASCADE,
    pubkey         BLOB NOT NULL UNIQUE,
    kind           TEXT NOT NULL, -- device | server
    name           TEXT NOT NULL DEFAULT '',
    cert           BLOB NOT NULL, -- signed certificate JSON
    created_at     TEXT NOT NULL,
    last_seen_at   TEXT,
    revoked_at     TEXT
);
CREATE INDEX IF NOT EXISTS idx_devices_user ON devices(user_id);

-- The latest signed device list per user. Versions only go up.
CREATE TABLE IF NOT EXISTS rosters (
    user_id        TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    account_key_id TEXT NOT NULL REFERENCES account_keys(id) ON DELETE CASCADE,
    version        INTEGER NOT NULL,
    signed_blob    BLOB NOT NULL,
    received_at    TEXT NOT NULL
);

-- One-time sign-in challenges.
CREATE TABLE IF NOT EXISTS identity_nonces (
    nonce      TEXT PRIMARY KEY,
    expires_at INTEGER NOT NULL -- unix seconds
);

-- Admin-issued codes that let a person attach a new account key to their existing
-- account when the old key is lost.
CREATE TABLE IF NOT EXISTS relink_codes (
    id         TEXT PRIMARY KEY,
    code_hash  TEXT NOT NULL UNIQUE,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_by TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    used_at    TEXT
);

-- Sessions opened with a device key, so revoking the device ends them.
ALTER TABLE sessions ADD COLUMN device_id TEXT;
CREATE INDEX IF NOT EXISTS idx_sessions_device ON sessions(device_id);

-- Hosts link to their device once they move to device sign-in (phase 5).
ALTER TABLE nodes ADD COLUMN device_id TEXT;

-- Host health statuses (phase 6): ok | unavailable | missing | replaced | moved | changed.
ALTER TABLE mounts ADD COLUMN status TEXT NOT NULL DEFAULT 'ok';
ALTER TABLE mounts ADD COLUMN status_detail TEXT NOT NULL DEFAULT '';
ALTER TABLE mounts ADD COLUMN status_changed_at TEXT;
ALTER TABLE share_links ADD COLUMN status TEXT NOT NULL DEFAULT 'ok';
ALTER TABLE share_links ADD COLUMN status_detail TEXT NOT NULL DEFAULT '';
ALTER TABLE share_links ADD COLUMN status_changed_at TEXT;
ALTER TABLE tagged_items ADD COLUMN status TEXT NOT NULL DEFAULT 'ok';
ALTER TABLE tagged_items ADD COLUMN status_detail TEXT NOT NULL DEFAULT '';
ALTER TABLE tagged_items ADD COLUMN status_changed_at TEXT;
