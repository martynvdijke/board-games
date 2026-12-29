CREATE TABLE IF NOT EXISTS players (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_players_user_name ON players(user_id, name COLLATE NOCASE);

CREATE TABLE IF NOT EXISTS player_aliases (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    player_id  INTEGER NOT NULL REFERENCES players(id) ON DELETE CASCADE,
    alias      TEXT NOT NULL COLLATE NOCASE,
    created_at TEXT NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_player_aliases_user_alias ON player_aliases(user_id, alias COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_player_aliases_player ON player_aliases(player_id);

ALTER TABLE play_players ADD COLUMN player_id INTEGER REFERENCES players(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS idx_play_players_player ON play_players(player_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_play_players_play_player ON play_players(play_id, player_id) WHERE player_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS player_merges (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id          TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_player_id INTEGER NOT NULL,
    target_player_id INTEGER NOT NULL,
    source_name      TEXT NOT NULL,
    target_name      TEXT NOT NULL,
    moved_rows       INTEGER NOT NULL DEFAULT 0,
    created_at       TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_player_merges_user ON player_merges(user_id, created_at DESC);

-- Backfill one canonical player per distinct trimmed, case-insensitive name
-- per user. The display name is the lexicographically first existing spelling
-- so the result is deterministic. Near-duplicates (Bob vs Bobby) remain
-- separate players and are left for the user to merge explicitly.
INSERT INTO players(user_id, name, created_at, updated_at)
SELECT p.user_id,
       MIN(TRIM(pp.name)) AS display_name,
       strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
       strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
FROM play_players pp
JOIN plays p ON p.id = pp.play_id
WHERE TRIM(pp.name) <> ''
GROUP BY p.user_id, lower(TRIM(pp.name))
ORDER BY p.user_id, lower(TRIM(pp.name));

INSERT INTO player_aliases(user_id, player_id, alias, created_at)
SELECT user_id, id, name, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
FROM players
ORDER BY id;

-- Link every row in its name group. If legacy imported data has two rows for
-- the same play/name group, link the lowest-id row only so the partial unique
-- index on (play_id, player_id) can never fail the migration.
UPDATE play_players
SET player_id = (
    SELECT pa.player_id
    FROM player_aliases pa
    JOIN plays p ON p.id = play_players.play_id
    WHERE pa.user_id = p.user_id
      AND pa.alias = TRIM(play_players.name) COLLATE NOCASE
    LIMIT 1
)
WHERE TRIM(play_players.name) <> ''
  AND id = (
      SELECT MIN(other.id)
      FROM play_players other
      WHERE other.play_id = play_players.play_id
        AND lower(TRIM(other.name)) = lower(TRIM(play_players.name))
  );
