-- FCM (Firebase Cloud Messaging) device registrations. Configuration lives in
-- instance_settings; the service-account JSON is stored encrypted there.
CREATE TABLE IF NOT EXISTS push_devices (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id               TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token                 TEXT NOT NULL UNIQUE,
    platform              TEXT NOT NULL DEFAULT 'android',
    device_name           TEXT NOT NULL DEFAULT '',
    app_version           TEXT NOT NULL DEFAULT '',
    notifications_enabled INTEGER NOT NULL DEFAULT 1 CHECK (notifications_enabled IN (0, 1)),
    created_at            TEXT NOT NULL,
    last_seen_at          TEXT NOT NULL,
    disabled_at           TEXT
);

CREATE INDEX IF NOT EXISTS idx_push_devices_user ON push_devices(user_id);
CREATE INDEX IF NOT EXISTS idx_push_devices_active ON push_devices(notifications_enabled, disabled_at);
