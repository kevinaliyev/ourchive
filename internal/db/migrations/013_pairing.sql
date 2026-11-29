-- Server pairing ("Add a server"): a headless server posts its device key for this hub and gets a
-- short code. The owner's app looks the code up, issues a server certificate and an updated device
-- list, and the server collects the certificate by signing with that key.
CREATE TABLE IF NOT EXISTS pairings (
    code_hash TEXT PRIMARY KEY,
    device_pubkey BLOB NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    user_id TEXT REFERENCES users(id) ON DELETE CASCADE,
    cert TEXT,
    completed_at TEXT,
    collected_at TEXT
);
