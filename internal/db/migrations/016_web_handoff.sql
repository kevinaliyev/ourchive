-- Website sign-in with the app: the app asks for a one-time code over a session its device key
-- opened, then opens the hub's /auth/app?code=… in the default browser, which redeems it for a web
-- session of its own. Codes are stored hashed, last 60 seconds and are used once.
CREATE TABLE IF NOT EXISTS web_handoff_codes (
    code_hash  TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    device_id  TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at INTEGER NOT NULL -- unix seconds
);
CREATE INDEX IF NOT EXISTS idx_web_handoff_user ON web_handoff_codes(user_id);

-- A browser session opened with such a code. It is tagged with the device that sent the code (so
-- revoking the device signs the browser out), but it can't ask for another code itself.
ALTER TABLE sessions ADD COLUMN web_handoff INTEGER NOT NULL DEFAULT 0;
