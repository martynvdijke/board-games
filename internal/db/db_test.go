package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigrateAndForeignKeys(t *testing.T) {
	ctx := context.Background()
	database, err := OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	var version string
	if err := database.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "0017_player_profiles" {
		t.Fatalf("expected migrations through 0017_player_profiles, got %q", version)
	}
	if _, err := database.Exec(`INSERT INTO sessions(token_hash,user_id,csrf_token,created_at,expires_at) VALUES('x','missing','y',?,?)`, Now(), Now()); err == nil {
		t.Fatal("expected foreign key violation")
	}
}

func TestFTS(t *testing.T) {
	ctx := context.Background()
	database, err := OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	res, err := database.Exec(`INSERT INTO games(bgg_id,name,sort_name,description,created_at,updated_at) VALUES(1,'Wingspan','wingspan','A bird engine builder',?,?)`, Now(), Now())
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := database.Exec(`INSERT INTO games_fts(rowid,name,description) VALUES(?,?,?)`, id, "Wingspan", "A bird engine builder"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM games_fts WHERE games_fts MATCH 'win*'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected one FTS match, got %d", count)
	}
}

func TestPartialUniqueBGGPlay(t *testing.T) {
	ctx := context.Background()
	database, err := OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	mustExec(t, database, `INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('u','a@example.com','A','member',?,?)`, Now(), Now())
	mustExec(t, database, `INSERT INTO games(id,bgg_id,name,sort_name,created_at,updated_at) VALUES(1,1,'Game','game',?,?)`, Now(), Now())
	mustExec(t, database, `INSERT INTO plays(id,user_id,game_id,played_at,origin,bgg_play_id,created_at,updated_at) VALUES('p1','u',1,'2026-01-01','bgg','99',?,?)`, Now(), Now())
	if _, err := database.Exec(`INSERT INTO plays(id,user_id,game_id,played_at,origin,bgg_play_id,created_at,updated_at) VALUES('p2','u',1,'2026-01-01','bgg','99',?,?)`, Now(), Now()); err == nil {
		t.Fatal("expected duplicate bgg play to fail")
	}
	mustExec(t, database, `INSERT INTO plays(id,user_id,game_id,played_at,origin,created_at,updated_at) VALUES('p3','u',1,'2026-01-01','local',?,?)`, Now(), Now())
}

func TestOpenRestrictsDatabasePermissions(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nested", "boardgames.db")
	database, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("%s mode = %o, want 600", filepath.Base(name), perm)
		}
	}
}

func mustExec(t *testing.T, database *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := database.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// TestPlayerProfileMigrationBackfill applies every migration except 0017,
// seeds historical plays, then lets Migrate run the backfill.
func TestPlayerProfileMigrationBackfill(t *testing.T) {
	ctx := context.Background()
	dsn := fmt.Sprintf("file:backfill-%d?mode=memory&cache=shared&_pragma=foreign_keys(1)", time.Now().UnixNano())
	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	mustExec(t, database, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`)
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version := strings.TrimSuffix(entry.Name(), ".sql")
		if version >= "0017" {
			continue
		}
		body, err := migrationFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(ctx, database, version, string(body)); err != nil {
			t.Fatalf("apply %s: %v", version, err)
		}
	}

	now := Now()
	mustExec(t, database, `INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('u1','u1@example.com','One','member',?,?)`, now, now)
	mustExec(t, database, `INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('u2','u2@example.com','Two','member',?,?)`, now, now)
	mustExec(t, database, `INSERT INTO games(id,bgg_id,name,sort_name,created_at,updated_at) VALUES(1,1,'Catan','catan',?,?)`, now, now)
	plays := []struct {
		id, user, date string
	}{
		{"p1", "u1", "2026-01-01"},
		{"p2", "u1", "2026-01-02"},
		{"p3", "u1", "2026-01-03"},
		{"p4", "u1", "2026-01-04"},
		{"p5", "u1", "2026-01-05"},
		{"p6", "u2", "2026-01-06"},
		{"p7", "u1", "2026-01-07"},
	}
	for _, pl := range plays {
		mustExec(t, database, `INSERT INTO plays(id,user_id,game_id,played_at,quantity,created_at,updated_at) VALUES(?,?,1,?,1,?,?)`,
			pl.id, pl.user, pl.date, now, now)
	}
	rows := []struct {
		play, name string
	}{
		{"p1", "Alex"},
		{"p2", " alex "},
		{"p3", "ALEX"},
		{"p4", "Bob"},
		{"p5", "Bobby"},
		{"p6", "Alex"},
		{"p7", "   "},
	}
	rowIDs := map[string]int64{}
	for i, row := range rows {
		res, err := database.Exec(`INSERT INTO play_players(play_id,name,position) VALUES(?,?,?)`, row.play, row.name, i)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		rowIDs[row.play] = id
	}

	if err := Migrate(ctx, database); err != nil {
		t.Fatalf("apply 0017: %v", err)
	}
	var version string
	if err := database.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "0017_player_profiles" {
		t.Fatalf("version = %q", version)
	}

	playerID := func(play string) sql.NullInt64 {
		t.Helper()
		var got sql.NullInt64
		if err := database.QueryRow(`SELECT player_id FROM play_players WHERE id=?`, rowIDs[play]).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	alex := playerID("p1")
	if !alex.Valid {
		t.Fatal("Alex row was not linked")
	}
	for _, play := range []string{"p2", "p3"} {
		if got := playerID(play); !got.Valid || got.Int64 != alex.Int64 {
			t.Fatalf("variant %s linked to %v, want %d", play, got, alex.Int64)
		}
	}
	bob, bobby := playerID("p4"), playerID("p5")
	if !bob.Valid || !bobby.Valid || bob.Int64 == bobby.Int64 {
		t.Fatalf("near-duplicates must stay separate: Bob=%v Bobby=%v", bob, bobby)
	}
	other := playerID("p6")
	if !other.Valid || other.Int64 == alex.Int64 {
		t.Fatalf("other user's Alex must be a separate player: %v vs %v", other, alex)
	}
	if got := playerID("p7"); got.Valid {
		t.Fatalf("blank player row should stay unlinked, got %d", got.Int64)
	}

	var playerCount int
	if err := database.QueryRow(`SELECT COUNT(*) FROM players`).Scan(&playerCount); err != nil {
		t.Fatal(err)
	}
	if playerCount != 4 {
		t.Fatalf("player count = %d, want 4 (u1 Alex/Bob/Bobby, u2 Alex)", playerCount)
	}
	var aliasCount int
	if err := database.QueryRow(`SELECT COUNT(*) FROM player_aliases WHERE user_id='u1' AND player_id=?`, alex.Int64).Scan(&aliasCount); err != nil {
		t.Fatal(err)
	}
	if aliasCount != 1 {
		t.Fatalf("canonical alias count = %d, want 1", aliasCount)
	}
	var display string
	if err := database.QueryRow(`SELECT name FROM players WHERE id=?`, alex.Int64).Scan(&display); err != nil {
		t.Fatal(err)
	}
	switch display {
	case "Alex", "alex", "ALEX":
	default:
		t.Fatalf("display name %q was not one of the recorded spellings", display)
	}
	var auditCount int
	if err := database.QueryRow(`SELECT COUNT(*) FROM player_merges`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 0 {
		t.Fatalf("backfill must not write merge audit rows, got %d", auditCount)
	}
}
