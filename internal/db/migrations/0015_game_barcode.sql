-- Local per-user shelf barcode for the Android shelf scanner. It is a local
-- shelf field and is never overwritten by BoardGameGeek syncs.
ALTER TABLE user_games ADD COLUMN barcode TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_user_games_barcode_unique ON user_games(user_id, barcode) WHERE barcode <> '';
