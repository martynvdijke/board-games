package plays

import (
	"context"
	"database/sql"
	"testing"

	"boardgames/internal/players"
)

func TestPlayerResolutionOnCreateUpdateAndList(t *testing.T) {
	repo, database, userID, gameID := setupPlays(t)
	ctx := context.Background()
	repo.SetPlayerResolver(players.NewRepo(database))

	first, err := repo.Create(ctx, userID, Input{
		GameID: gameID, PlayedAt: "2026-01-01", Quantity: 1,
		Players: []Player{{Name: "Alex", IsWinner: true}, {Name: "Sam"}},
	}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Players) != 2 {
		t.Fatalf("players = %#v", first.Players)
	}
	alexID, samID := first.Players[0].PlayerID, first.Players[1].PlayerID
	if alexID == 0 || samID == 0 || alexID == samID {
		t.Fatalf("expected canonical links, got %#v", first.Players)
	}
	if first.Players[0].Name != "Alex" || first.Players[1].Name != "Sam" {
		t.Fatalf("names changed: %#v", first.Players)
	}

	// Case and surrounding whitespace match the same canonical players, while
	// the recorded spelling is kept as typed (trimmed).
	second, err := repo.Create(ctx, userID, Input{
		GameID: gameID, PlayedAt: "2026-02-01", Quantity: 1,
		Players: []Player{{Name: " alex ", IsWinner: true}, {Name: "SAM"}},
	}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if second.Players[0].PlayerID != alexID || second.Players[1].PlayerID != samID {
		t.Fatalf("variants linked to different players: %#v", second.Players)
	}
	if second.Players[0].Name != "alex" || second.Players[1].Name != "SAM" {
		t.Fatalf("recorded names altered: %#v", second.Players)
	}

	// Editing re-resolves the player list and replaces old links.
	updated, err := repo.Update(ctx, userID, first.ID, Input{
		GameID: gameID, PlayedAt: "2026-01-01", Quantity: 1,
		Players: []Player{{Name: "Alex", IsWinner: true}, {Name: "Jo"}},
	}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if updated.Players[0].PlayerID != alexID {
		t.Fatalf("Alex link lost on update: %#v", updated.Players[0])
	}
	joID := updated.Players[1].PlayerID
	if joID == 0 || joID == samID {
		t.Fatalf("Jo should be a new canonical player, got %d (Sam=%d)", joID, samID)
	}
	var oldSamLinks int
	if err := database.QueryRow(`SELECT COUNT(*) FROM play_players WHERE play_id=? AND player_id=?`, first.ID, samID).Scan(&oldSamLinks); err != nil {
		t.Fatal(err)
	}
	if oldSamLinks != 0 {
		t.Fatalf("old link survived update")
	}

	list, _, err := repo.List(ctx, userID, ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list len = %d", len(list))
	}
	found := false
	for _, p := range list {
		if p.ID == second.ID && len(p.Players) == 2 && p.Players[0].PlayerID == alexID {
			found = true
		}
	}
	if !found {
		t.Fatalf("list did not include player ids: %#v", list)
	}
}

func TestStatsLeaderboardAggregatesCanonicalVariants(t *testing.T) {
	repo, database, userID, gameID := setupPlays(t)
	ctx := context.Background()
	repo.SetPlayerResolver(players.NewRepo(database))

	for i, spec := range []struct {
		date string
		name string
		win  bool
	}{
		{"2026-01-01", "Alex", true},
		{"2026-01-02", "alex", false},
		{"2026-01-03", "ALEX", true},
		{"2026-02-01", "Sam", true},
	} {
		if _, err := repo.Create(ctx, userID, Input{
			GameID: gameID, PlayedAt: spec.date, Quantity: 1,
			Players: []Player{{Name: spec.name, IsWinner: spec.win}},
		}, "UTC"); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}

	stats, err := repo.Stats(ctx, userID, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Leaderboard) != 2 {
		t.Fatalf("leaderboard = %#v", stats.Leaderboard)
	}
	alex := stats.Leaderboard[0]
	if alex.Name != "Alex" || alex.Plays != 3 || alex.Wins != 2 {
		t.Fatalf("canonical Alex aggregate = %#v", alex)
	}
	sam := stats.Leaderboard[1]
	if sam.Name != "Sam" || sam.Plays != 1 || sam.Wins != 1 {
		t.Fatalf("Sam aggregate = %#v", sam)
	}
}

func TestStatsLeaderboardGroupsUnlinkedNamesCaseInsensitively(t *testing.T) {
	repo, _, userID, gameID := setupPlays(t)
	ctx := context.Background()

	for i, name := range []string{"Zoe", "zoe"} {
		if _, err := repo.Create(ctx, userID, Input{
			GameID: gameID, PlayedAt: "2026-01-0" + string(rune('1'+i)), Quantity: 1,
			Players: []Player{{Name: name, IsWinner: true}},
		}, "UTC"); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := repo.Stats(ctx, userID, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats.Leaderboard) != 1 || stats.Leaderboard[0].Plays != 2 || stats.Leaderboard[0].Wins != 2 {
		t.Fatalf("unlinked leaderboard = %#v", stats.Leaderboard)
	}
}

func TestImportedPlayKeepsBGGNameWhileLinking(t *testing.T) {
	repo, database, userID, gameID := setupPlays(t)
	ctx := context.Background()
	repo.SetPlayerResolver(players.NewRepo(database))

	if _, err := repo.Create(ctx, userID, Input{
		GameID: gameID, PlayedAt: "2026-01-01", Quantity: 1,
		Players: []Player{{Name: "Alex"}},
	}, "UTC"); err != nil {
		t.Fatal(err)
	}
	var alexID int64
	if err := database.QueryRow(`SELECT id FROM players WHERE user_id=? AND name='Alex'`, userID).Scan(&alexID); err != nil {
		t.Fatal(err)
	}

	bggID := int64(4242)
	imported := Play{
		ID: "bgg-play-1", GameID: gameID, PlayedAt: "2026-02-01", Quantity: 1, BGGPlayID: &bggID,
		Players: []Player{{Name: "aLex", IsWinner: true, Score: "12"}},
	}
	created, err := repo.UpsertImported(ctx, userID, imported)
	if err != nil || !created {
		t.Fatalf("import: created=%v err=%v", created, err)
	}
	var name string
	var playerID sql.NullInt64
	if err := database.QueryRow(`SELECT name,player_id FROM play_players WHERE play_id=?`, imported.ID).Scan(&name, &playerID); err != nil {
		t.Fatal(err)
	}
	if name != "aLex" {
		t.Fatalf("stored BGG name = %q, want byte-identical %q", name, "aLex")
	}
	if !playerID.Valid || playerID.Int64 != alexID {
		t.Fatalf("imported player link = %v, want %d", playerID, alexID)
	}
	got, err := repo.Get(ctx, userID, imported.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Players) != 1 || got.Players[0].PlayerID != alexID || got.Players[0].Name != "aLex" {
		t.Fatalf("Get returned %#v", got.Players)
	}

	// Near-duplicate BGG names stay separate players rather than fuzzy-merging.
	if _, err := repo.Create(ctx, userID, Input{
		GameID: gameID, PlayedAt: "2026-01-15", Quantity: 1,
		Players: []Player{{Name: "Bob"}},
	}, "UTC"); err != nil {
		t.Fatal(err)
	}
	var bobID int64
	if err := database.QueryRow(`SELECT id FROM players WHERE user_id=? AND name='Bob'`, userID).Scan(&bobID); err != nil {
		t.Fatal(err)
	}
	bggID2 := int64(4243)
	bobPlay := Play{
		ID: "bgg-play-2", GameID: gameID, PlayedAt: "2026-02-02", Quantity: 1, BGGPlayID: &bggID2,
		Players: []Player{{Name: "Bobby"}},
	}
	if _, err := repo.UpsertImported(ctx, userID, bobPlay); err != nil {
		t.Fatal(err)
	}
	var bobbyPlayerID int64
	var bobbyName string
	if err := database.QueryRow(`SELECT name,player_id FROM play_players WHERE play_id=?`, bobPlay.ID).Scan(&bobbyName, &bobbyPlayerID); err != nil {
		t.Fatal(err)
	}
	if bobbyName != "Bobby" || bobbyPlayerID == bobID {
		t.Fatalf("near-duplicate BGG player merged: name=%q id=%d bob=%d", bobbyName, bobbyPlayerID, bobID)
	}
	// Re-import/update must keep the BGG name and canonical link as well.
	created, err = repo.UpsertImported(ctx, userID, imported)
	if err != nil || created {
		t.Fatalf("reimport: created=%v err=%v", created, err)
	}
	if err := database.QueryRow(`SELECT name,player_id FROM play_players WHERE play_id=?`, imported.ID).Scan(&name, &playerID); err != nil {
		t.Fatal(err)
	}
	if name != "aLex" || !playerID.Valid || playerID.Int64 != alexID {
		t.Fatalf("reimport changed player row: name=%q player=%v", name, playerID)
	}
}
