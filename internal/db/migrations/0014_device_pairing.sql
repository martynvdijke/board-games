-- Device pairing updates: store the hashed 6-character user code, record a
-- denied state instead of deleting rows, and track how a session was created.
ALTER TABLE device_authorizations ADD COLUMN denied_at TEXT;
ALTER TABLE sessions ADD COLUMN auth_method TEXT NOT NULL DEFAULT '';
