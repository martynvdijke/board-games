package account

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"boardgames/internal/db"
)

type removeFixture struct {
	svc *Service
	db  *sql.DB
}

func setupRemoveFixture(t *testing.T) removeFixture {
	t.Helper()
	ctx := context.Background()
	database, err := db.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	now := db.Now()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('actor','actor@example.com','Actor','member',?,?)`, []any{now, now}},
		{`INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('other','other@example.com','Other','member',?,?)`, []any{now, now}},
		{`INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('admin','admin@example.com','Admin','admin',?,?)`, []any{now, now}},
		{`INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('user2','user2@example.com','User Two','member',?,?)`, []any{now, now}},
		{`INSERT INTO games(id,bgg_id,name,sort_name,created_at,updated_at) VALUES(1,1,'Catan','catan',?,?)`, []any{now, now}},
	} {
		if _, err := database.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	return removeFixture{svc: New(database), db: database}
}

func (f removeFixture) insertPlay(t *testing.T, id, userID string) {
	t.Helper()
	now := db.Now()
	if _, err := f.db.Exec(`INSERT INTO plays(id,user_id,game_id,played_at,quantity,created_at,updated_at) VALUES(?,?,1,'2026-01-01',1,?,?)`,
		id, userID, now, now); err != nil {
		t.Fatal(err)
	}
}

func (f removeFixture) insertPlayPlayer(t *testing.T, playID, name string, playerID any) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO play_players(play_id,name,position,player_id) VALUES(?,?,0,?)`,
		playID, name, playerID); err != nil {
		t.Fatal(err)
	}
}

func (f removeFixture) insertPlayer(t *testing.T, userID, name string) int64 {
	t.Helper()
	now := db.Now()
	res, err := f.db.Exec(`INSERT INTO players(user_id,name,created_at,updated_at) VALUES(?,?,?,?)`, userID, name, now, now)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f removeFixture) insertAlias(t *testing.T, userID string, playerID int64, alias string) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO player_aliases(user_id,player_id,alias,created_at) VALUES(?,?,?,?)`,
		userID, playerID, alias, db.Now()); err != nil {
		t.Fatal(err)
	}
}

func (f removeFixture) insertMerge(t *testing.T, userID string, sourceID, targetID int64, sourceName, targetName string) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO player_merges(user_id,source_player_id,target_player_id,source_name,target_name,moved_rows,created_at)
		VALUES(?,?,?,?,?,0,?)`, userID, sourceID, targetID, sourceName, targetName, db.Now()); err != nil {
		t.Fatal(err)
	}
}

func (f removeFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRemovePlayerNameNonAdminScopedToOwnData(t *testing.T) {
	f := setupRemoveFixture(t)
	ctx := context.Background()

	f.insertPlay(t, "mine", "actor")
	f.insertPlay(t, "theirs", "other")
	actorPlayer := f.insertPlayer(t, "actor", "Alex")
	f.insertAlias(t, "actor", actorPlayer, "Alex")
	f.insertPlayPlayer(t, "mine", "alex", actorPlayer)
	otherPlayer := f.insertPlayer(t, "other", "Alex")
	f.insertAlias(t, "other", otherPlayer, "Alex")
	f.insertPlayPlayer(t, "theirs", "Alex", otherPlayer)

	// Merge audit rows in both scopes; only the actor's snapshot may change.
	f.insertMerge(t, "actor", actorPlayer, actorPlayer, "Alex", "Sam")
	f.insertMerge(t, "other", otherPlayer, otherPlayer, "Alex", "Alex")

	changed, err := f.svc.RemovePlayerName(ctx, "actor", false, "alex", false)
	if err != nil {
		t.Fatal(err)
	}
	if changed != 1 {
		t.Fatalf("changed = %d, want 1", changed)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM play_players WHERE play_id='mine'`); got != 0 {
		t.Fatalf("own play_players rows = %d, want 0", got)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM play_players WHERE play_id='theirs' AND name='Alex' AND player_id=?`, otherPlayer); got != 1 {
		t.Fatalf("other play_players row was altered")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM players WHERE id=?`, actorPlayer); got != 0 {
		t.Fatalf("actor player was not deleted when no alias survived")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM player_aliases WHERE user_id='actor'`); got != 0 {
		t.Fatalf("actor aliases = %d, want 0", got)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM players WHERE id=? AND name='Alex'`, otherPlayer); got != 1 {
		t.Fatalf("other player was touched")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM player_aliases WHERE user_id='other' AND player_id=? AND alias='Alex'`, otherPlayer); got != 1 {
		t.Fatalf("other alias was touched")
	}
	var source, target string
	if err := f.db.QueryRow(`SELECT source_name,target_name FROM player_merges WHERE user_id='actor'`).Scan(&source, &target); err != nil {
		t.Fatal(err)
	}
	if source != "Removed player" || target != "Sam" {
		t.Fatalf("actor audit = %q/%q, want Removed player/Sam", source, target)
	}
	if err := f.db.QueryRow(`SELECT source_name,target_name FROM player_merges WHERE user_id='other'`).Scan(&source, &target); err != nil {
		t.Fatal(err)
	}
	if source != "Alex" || target != "Alex" {
		t.Fatalf("other audit was touched: %q/%q", source, target)
	}
}

func TestRemovePlayerNameAdminCleansAcrossUsers(t *testing.T) {
	f := setupRemoveFixture(t)
	ctx := context.Background()

	f.insertPlay(t, "p-actor", "actor")
	f.insertPlay(t, "p-other", "other")
	actorPlayer := f.insertPlayer(t, "actor", "Alex")
	f.insertAlias(t, "actor", actorPlayer, "Alex")
	f.insertPlayPlayer(t, "p-actor", "ALEX", actorPlayer)

	otherPlayer := f.insertPlayer(t, "other", "Alex")
	f.insertAlias(t, "other", otherPlayer, "Alex")
	f.insertAlias(t, "other", otherPlayer, "Al")
	f.insertPlayPlayer(t, "p-other", "alex", otherPlayer)

	untouched := f.insertPlayer(t, "user2", "Bea")
	f.insertAlias(t, "user2", untouched, "Bea")
	f.insertMerge(t, "actor", actorPlayer, actorPlayer, "Alex", "Alex")
	f.insertMerge(t, "other", otherPlayer, otherPlayer, "Alex", "Bea")

	changed, err := f.svc.RemovePlayerName(ctx, "admin", true, "ALEX", false)
	if err != nil {
		t.Fatal(err)
	}
	if changed != 2 {
		t.Fatalf("changed = %d, want 2", changed)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM play_players WHERE play_id IN ('p-actor','p-other')`); got != 0 {
		t.Fatalf("play_players rows left = %d", got)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM players WHERE id=?`, actorPlayer); got != 0 {
		t.Fatalf("actor player should be deleted")
	}
	// The other user's player survives under its surviving alias.
	if got := f.count(t, `SELECT COUNT(*) FROM players WHERE id=? AND name='Al'`, otherPlayer); got != 1 {
		t.Fatalf("other player was not renamed to surviving alias Al")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM player_aliases WHERE user_id='other' AND player_id=? AND alias='Alex'`, otherPlayer); got != 0 {
		t.Fatalf("removed alias remains on other player")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM player_aliases WHERE user_id='other' AND player_id=? AND alias='Al'`, otherPlayer); got != 1 {
		t.Fatalf("surviving alias missing on other player")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM players WHERE id=? AND name='Bea'`, untouched); got != 1 {
		t.Fatalf("unrelated player was touched")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM player_aliases WHERE user_id='user2' AND player_id=? AND alias='Bea'`, untouched); got != 1 {
		t.Fatalf("unrelated alias was touched")
	}
	var s1, t1, s2, t2 string
	if err := f.db.QueryRow(`SELECT source_name,target_name FROM player_merges WHERE user_id='actor'`).Scan(&s1, &t1); err != nil {
		t.Fatal(err)
	}
	if s1 != "Removed player" || t1 != "Removed player" {
		t.Fatalf("actor audit = %q/%q", s1, t1)
	}
	if err := f.db.QueryRow(`SELECT source_name,target_name FROM player_merges WHERE user_id='other'`).Scan(&s2, &t2); err != nil {
		t.Fatal(err)
	}
	if s2 != "Removed player" || t2 != "Bea" {
		t.Fatalf("other audit = %q/%q", s2, t2)
	}
}

func TestRemovePlayerNameAnonymiseUnlinksAndKeepsSurvivingIdentity(t *testing.T) {
	f := setupRemoveFixture(t)
	ctx := context.Background()

	f.insertPlay(t, "p1", "actor")
	f.insertPlay(t, "p2", "actor")
	f.insertPlay(t, "p3", "actor")
	player := f.insertPlayer(t, "actor", "Alex")
	f.insertAlias(t, "actor", player, "Alex")
	f.insertAlias(t, "actor", player, "Ally")
	f.insertAlias(t, "actor", player, "Al")
	f.insertPlayPlayer(t, "p1", "Alex", player)
	f.insertPlayPlayer(t, "p2", "alex", player)
	f.insertPlayPlayer(t, "p3", "Al", player)

	changed, err := f.svc.RemovePlayerName(ctx, "actor", false, " aLeX ", true)
	if err != nil {
		t.Fatal(err)
	}
	if changed != 2 {
		t.Fatalf("changed = %d, want 2", changed)
	}
	for _, playID := range []string{"p1", "p2"} {
		var name string
		var playerID sql.NullInt64
		if err := f.db.QueryRow(`SELECT name,player_id FROM play_players WHERE play_id=?`, playID).Scan(&name, &playerID); err != nil {
			t.Fatal(err)
		}
		if name != "Removed player" || playerID.Valid {
			t.Fatalf("%s = %q linked=%v, want Removed player unlinked", playID, name, playerID)
		}
	}
	var p3Name string
	var p3Player int64
	if err := f.db.QueryRow(`SELECT name,player_id FROM play_players WHERE play_id='p3'`).Scan(&p3Name, &p3Player); err != nil {
		t.Fatal(err)
	}
	if p3Name != "Al" || p3Player != player {
		t.Fatalf("surviving spelling row changed: %q/%d", p3Name, p3Player)
	}
	var canonical string
	if err := f.db.QueryRow(`SELECT name FROM players WHERE id=?`, player).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	// Aliases "Al" and "Ally" survive; deterministic first is "Al".
	if canonical != "Al" {
		t.Fatalf("canonical name = %q, want Al", canonical)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM player_aliases WHERE player_id=?`, player); got != 2 {
		t.Fatalf("surviving aliases = %d, want 2", got)
	}

	// Anonymising the last identity deletes the player after unlinking the row.
	f.insertPlay(t, "p4", "actor")
	dana := f.insertPlayer(t, "actor", "Dana")
	f.insertAlias(t, "actor", dana, "Dana")
	f.insertPlayPlayer(t, "p4", "Dana", dana)
	changed, err = f.svc.RemovePlayerName(ctx, "actor", false, "Dana", true)
	if err != nil || changed != 1 {
		t.Fatalf("Dana anonymise changed=%d err=%v", changed, err)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM players WHERE id=?`, dana); got != 0 {
		t.Fatalf("Dana player should be deleted")
	}
	var danaName string
	var danaLink sql.NullInt64
	if err := f.db.QueryRow(`SELECT name,player_id FROM play_players WHERE play_id='p4'`).Scan(&danaName, &danaLink); err != nil {
		t.Fatal(err)
	}
	if danaName != "Removed player" || danaLink.Valid {
		t.Fatalf("Dana row = %q linked=%v", danaName, danaLink)
	}
}

func TestRemovePlayerNameCanonicalAliasDeterministicRename(t *testing.T) {
	f := setupRemoveFixture(t)
	ctx := context.Background()

	f.insertPlay(t, "p1", "actor")
	f.insertPlay(t, "p2", "actor")
	player := f.insertPlayer(t, "actor", "Alex")
	f.insertAlias(t, "actor", player, "Alex")
	f.insertAlias(t, "actor", player, "Ally")
	f.insertAlias(t, "actor", player, "Al")
	f.insertPlayPlayer(t, "p1", "Alex", player)
	f.insertPlayPlayer(t, "p2", "Ally", player)

	changed, err := f.svc.RemovePlayerName(ctx, "actor", false, "Alex", false)
	if err != nil || changed != 1 {
		t.Fatalf("changed=%d err=%v", changed, err)
	}
	var canonical string
	if err := f.db.QueryRow(`SELECT name FROM players WHERE id=?`, player).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	if canonical != "Al" {
		t.Fatalf("canonical = %q, want deterministic first surviving alias Al", canonical)
	}
	if got := f.count(t, `SELECT COUNT(*) FROM play_players WHERE play_id='p2' AND player_id=?`, player); got != 1 {
		t.Fatalf("surviving play link was lost")
	}
}

func TestRemovePlayerNameNoMatchValidationAndRollback(t *testing.T) {
	f := setupRemoveFixture(t)
	ctx := context.Background()

	changed, err := f.svc.RemovePlayerName(ctx, "actor", false, "Nobody", false)
	if err != nil || changed != 0 {
		t.Fatalf("no match = %d, %v; want 0, nil", changed, err)
	}
	if _, err := f.svc.RemovePlayerName(ctx, "actor", false, "", false); err == nil {
		t.Fatal("empty name should be invalid")
	}
	if _, err := f.svc.RemovePlayerName(ctx, "", false, "Alex", false); err == nil {
		t.Fatal("empty actor should be invalid")
	}
	if _, err := f.svc.RemovePlayerName(ctx, "actor", false, strings.Repeat("a", 201), false); err == nil {
		t.Fatal("long name should be invalid")
	}

	// Fail near the end of the transaction and verify nothing changed.
	f.insertPlay(t, "p1", "actor")
	player := f.insertPlayer(t, "actor", "Alex")
	f.insertAlias(t, "actor", player, "Alex")
	f.insertPlayPlayer(t, "p1", "Alex", player)
	f.insertMerge(t, "actor", player, player, "Alex", "Sam")
	if _, err := f.db.Exec(`CREATE TRIGGER fail_audit_update BEFORE UPDATE ON player_merges
		BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RemovePlayerName(ctx, "actor", false, "Alex", true); err == nil {
		t.Fatal("expected trigger failure")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM play_players WHERE play_id='p1' AND name='Alex' AND player_id=?`, player); got != 1 {
		t.Fatalf("play_players update was not rolled back")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM players WHERE id=? AND name='Alex'`, player); got != 1 {
		t.Fatalf("player cleanup was not rolled back")
	}
	if got := f.count(t, `SELECT COUNT(*) FROM player_aliases WHERE player_id=? AND alias='Alex'`, player); got != 1 {
		t.Fatalf("alias cleanup was not rolled back")
	}
	var source string
	if err := f.db.QueryRow(`SELECT source_name FROM player_merges WHERE user_id='actor'`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if source != "Alex" {
		t.Fatalf("audit source = %q, want unchanged Alex", source)
	}
}
