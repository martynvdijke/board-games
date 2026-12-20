-- Device authorization flow for the Android companion. The browser approves a
-- short user code while the app polls with a high-entropy device code; only
-- the hash of the device code is stored.
CREATE TABLE IF NOT EXISTS device_authorizations (
    device_code_hash TEXT PRIMARY KEY,
    user_code        TEXT NOT NULL UNIQUE,
    user_id          TEXT REFERENCES users(id) ON DELETE CASCADE,
    created_at       TEXT NOT NULL,
    expires_at       TEXT NOT NULL,
    approved_at      TEXT,
    consumed_at      TEXT,
    ip               TEXT NOT NULL DEFAULT '',
    user_agent       TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_device_authorizations_expiry ON device_authorizations(expires_at);
