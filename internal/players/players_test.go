package players

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"boardgames/internal/db"
)

func setup(t *testing.T) (*Repo, *sql.DB) {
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
		{`INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('u1','one@example.com','One','admin',?,?)`, []any{now, now}},
		{`INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES('u2','two@example.com','Two','member',?,?)`, []any{now, now}},
		{`INSERT INTO games(id,bgg_id,name,sort_name,weight,created_at,updated_at) VALUES(1,1,'Catan','catan',2.3,?,?)`, []any{now, now}},
		{`INSERT INTO games(id,bgg_id,name,sort_name,weight,created_at,updated_at) VALUES(2,2,'Wingspan','wingspan',3.8,?,?)`, []any{now, now}},
		{`INSERT INTO games(id,bgg_id,name,sort_name,weight,created_at,updated_at) VALUES(3,3,'Azul','azul',1.5,?,?)`, []any{now, now}},
	} {
		if _, err := database.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	return NewRepo(database), database
}

func resolve(t *testing.T, repo *Repo, database *sql.DB, userID, raw string) int64 {
	t.Helper()
	var id int64
	if err := db.WithTx(context.Background(), database, func(tx *sql.Tx) error {
		var err error
		id, err = repo.ResolveTx(context.Background(), tx, userID, raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertPlay(t *testing.T, database *sql.DB, id, userID string, gameID int64, date string) {
	t.Helper()
	now := db.Now()
	if _, err := database.Exec(
		`INSERT INTO plays(id,user_id,game_id,played_at,quantity,created_at,updated_at) VALUES(?,?,?,?,1,?,?)`,
		id, userID, gameID, date, now, now); err != nil {
		t.Fatal(err)
	}
}

func addPlayer(t *testing.T, database *sql.DB, playID, name string, playerID any, winner, first bool) {
	t.Helper()
	w, f := 0, 0
	if winner {
		w = 1
	}
	if first {
		f = 1
	}
	if _, err := database.Exec(
		`INSERT INTO play_players(play_id,name,is_winner,is_first_play,position,player_id) VALUES(?,?,?,?,0,?)`,
		playID, name, w, f, playerID); err != nil {
		t.Fatal(err)
	}
}

func TestResolveExactAliasCaseInsensitiveAndNeverFuzzy(t *testing.T) {
	repo, database := setup(t)

	alex := resolve(t, repo, database, "u1", "Alex")
	if alex == 0 {
		t.Fatal("expected a player id")
	}
	if got := resolve(t, repo, database, "u1", "  alex  "); got != alex {
		t.Fatalf("case/whitespace variant resolved to %d, want %d", got, alex)
	}
	if got := resolve(t, repo, database, "u1", "ALEX"); got != alex {
		t.Fatalf("uppercase variant resolved to %d, want %d", got, alex)
	}
	var name string
	if err := database.QueryRow(`SELECT name FROM players WHERE id=?`, alex).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Alex" {
		t.Fatalf("canonical name changed to %q", name)
	}

	// Near-duplicates must never auto-merge.
	al := resolve(t, repo, database, "u1", "Al")
	alexa := resolve(t, repo, database, "u1", "Alexa")
	if al == alex || alexa == alex || al == alexa {
		t.Fatalf("near-duplicates merged: Alex=%d Al=%d Alexa=%d", alex, al, alexa)
	}
	bob := resolve(t, repo, database, "u1", "Bob")
	bobby := resolve(t, repo, database, "u1", "Bobby")
	if bob == bobby {
		t.Fatalf("Bob and Bobby merged")
	}

	// Empty names are ignored.
	if got := resolve(t, repo, database, "u1", "   "); got != 0 {
		t.Fatalf("blank name resolved to %d", got)
	}
	// Same spelling for another user is a separate player.
	other := resolve(t, repo, database, "u2", "Alex")
	if other == alex {
		t.Fatalf("users share a player row: %d", alex)
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM players WHERE user_id='u1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 5 {
		t.Fatalf("u1 player count = %d, want 5", count)
	}
}

func TestMergeRewritesLinksAliasesAndAudit(t *testing.T) {
	repo, database := setup(t)
	ctx := context.Background()

	source := resolve(t, repo, database, "u1", "Alex")
	target := resolve(t, repo, database, "u1", "Alexander")
	now := db.Now()
	if _, err := database.Exec(`INSERT INTO player_aliases(user_id,player_id,alias,created_at) VALUES('u1',?,?,?)`, source, "Al", now); err != nil {
		t.Fatal(err)
	}

	insertPlay(t, database, "p1", "u1", 1, "2026-01-01")
	addPlayer(t, database, "p1", "alex", source, true, false)
	insertPlay(t, database, "p2", "u1", 1, "2026-01-02")
	addPlayer(t, database, "p2", "Alexander", target, false, false)

	if err := repo.Merge(ctx, "u1", source, target); err != nil {
		t.Fatal(err)
	}

	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM players WHERE id=? AND user_id='u1'`, source).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("source player still exists")
	}
	var playerID int64
	var recorded string
	if err := database.QueryRow(`SELECT player_id,name FROM play_players WHERE play_id='p1'`).Scan(&playerID, &recorded); err != nil {
		t.Fatal(err)
	}
	if playerID != target {
		t.Fatalf("link = %d, want %d", playerID, target)
	}
	if recorded != "alex" {
		t.Fatalf("recorded name changed to %q, want alex", recorded)
	}
	if got := resolve(t, repo, database, "u1", "ALEX"); got != target {
		t.Fatalf("merged source name should resolve to target: %d != %d", got, target)
	}
	if got := resolve(t, repo, database, "u1", "al"); got != target {
		t.Fatalf("moved alias should resolve to target: %d != %d", got, target)
	}
	var sourceAliases int
	if err := database.QueryRow(`SELECT COUNT(*) FROM player_aliases WHERE player_id=?`, source).Scan(&sourceAliases); err != nil {
		t.Fatal(err)
	}
	if sourceAliases != 0 {
		t.Fatalf("source still has %d aliases", sourceAliases)
	}
	var targetAliases int
	if err := database.QueryRow(`SELECT COUNT(*) FROM player_aliases WHERE player_id=?`, target).Scan(&targetAliases); err != nil {
		t.Fatal(err)
	}
	// target name, source name, and source extra alias.
	if targetAliases != 3 {
		t.Fatalf("target alias count = %d, want 3", targetAliases)
	}
	var srcName, tgtName string
	var moved int
	var auditSource, auditTarget int64
	if err := database.QueryRow(`SELECT source_player_id,target_player_id,source_name,target_name,moved_rows FROM player_merges WHERE user_id='u1'`).
		Scan(&auditSource, &auditTarget, &srcName, &tgtName, &moved); err != nil {
		t.Fatal(err)
	}
	if auditSource != source || auditTarget != target || srcName != "Alex" || tgtName != "Alexander" || moved != 1 {
		t.Fatalf("unexpected audit row: source=%d target=%d names=%q/%q moved=%d", auditSource, auditTarget, srcName, tgtName, moved)
	}
}

func TestMergeFailureRollsBack(t *testing.T) {
	repo, database := setup(t)
	ctx := context.Background()

	source := resolve(t, repo, database, "u1", "Alex")
	target := resolve(t, repo, database, "u1", "Alexander")
	otherUser := resolve(t, repo, database, "u2", "Alex")
	insertPlay(t, database, "p1", "u1", 1, "2026-01-01")
	addPlayer(t, database, "p1", "Alex", source, false, false)

	assertUnchanged := func() {
		t.Helper()
		var count int
		if err := database.QueryRow(`SELECT COUNT(*) FROM players WHERE id IN (?,?)`, source, target).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 2 {
			t.Fatalf("both players must remain, have %d", count)
		}
		var link int64
		if err := database.QueryRow(`SELECT player_id FROM play_players WHERE play_id='p1'`).Scan(&link); err != nil {
			t.Fatal(err)
		}
		if link != source {
			t.Fatalf("play link changed to %d, want %d", link, source)
		}
		var aliases int
		if err := database.QueryRow(`SELECT COUNT(*) FROM player_aliases WHERE player_id=?`, source).Scan(&aliases); err != nil {
			t.Fatal(err)
		}
		if aliases == 0 {
			t.Fatal("source aliases were lost")
		}
		var audits int
		if err := database.QueryRow(`SELECT COUNT(*) FROM player_merges`).Scan(&audits); err != nil {
			t.Fatal(err)
		}
		if audits != 0 {
			t.Fatalf("audit rows = %d, want 0", audits)
		}
	}

	if err := repo.Merge(ctx, "u1", source, source); !errors.Is(err, ErrInvalid) {
		t.Fatalf("self merge error = %v, want ErrInvalid", err)
	}
	assertUnchanged()

	if err := repo.Merge(ctx, "u2", source, otherUser); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user merge error = %v, want ErrNotFound", err)
	}
	assertUnchanged()

	// Both players already linked to the same play: refuse and roll back.
	insertPlay(t, database, "p2", "u1", 1, "2026-01-02")
	addPlayer(t, database, "p2", "Alex", source, false, false)
	addPlayer(t, database, "p2", "Alexander", target, false, false)
	if err := repo.Merge(ctx, "u1", source, target); !errors.Is(err, ErrInvalid) {
		t.Fatalf("conflict merge error = %v, want ErrInvalid", err)
	}
	if _, err := database.Exec(`DELETE FROM play_players WHERE play_id='p2'`); err != nil {
		t.Fatal(err)
	}
	assertUnchanged()

	// Fail after links and aliases were touched: the whole merge must roll back.
	if _, err := database.Exec(`CREATE TRIGGER fail_player_delete BEFORE DELETE ON players
		WHEN OLD.id = ` + itoa(source) + ` BEGIN SELECT RAISE(ABORT, 'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if err := repo.Merge(ctx, "u1", source, target); err == nil {
		t.Fatal("expected trigger failure to abort merge")
	}
	if _, err := database.Exec(`DROP TRIGGER fail_player_delete`); err != nil {
		t.Fatal(err)
	}
	assertUnchanged()
}

func itoa(n int64) string {
	// Small local helper keeps SQL triggers readable without importing strconv
	// in every test helper.
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

func TestSuggestOrdersByRecencyFrequencyAndLimit(t *testing.T) {
	repo, database := setup(t)
	ctx := context.Background()

	recent := resolve(t, repo, database, "u1", "Recent")
	frequent := resolve(t, repo, database, "u1", "Frequent")
	other := resolve(t, repo, database, "u1", "Other")
	neverB := resolve(t, repo, database, "u1", "NeverB")
	neverA := resolve(t, repo, database, "u1", "NeverA")
	otherUser := resolve(t, repo, database, "u2", "Recent")

	insertPlay(t, database, "p1", "u1", 1, "2026-05-01")
	addPlayer(t, database, "p1", "Recent", recent, false, false)
	for i := 0; i < 3; i++ {
		id := "pf" + string(rune('a'+i))
		insertPlay(t, database, id, "u1", 1, "2026-04-01")
		addPlayer(t, database, id, "Frequent", frequent, false, false)
	}
	insertPlay(t, database, "po", "u1", 1, "2026-04-01")
	addPlayer(t, database, "po", "Other", other, false, false)
	insertPlay(t, database, "pu", "u2", 1, "2026-06-01")
	addPlayer(t, database, "pu", "Recent", otherUser, false, false)

	got, err := repo.Suggest(ctx, "u1", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Recent", "Frequent", "Other", "NeverA", "NeverB"}
	if len(got) != len(want) {
		t.Fatalf("got %d players %#v", len(got), got)
	}
	for i := range want {
		if got[i].Name != want[i] {
			t.Fatalf("position %d = %q, want %q (all %#v)", i, got[i].Name, want[i], got)
		}
	}
	_ = neverA
	_ = neverB

	// Query matches names and aliases case-insensitively.
	got, err = repo.Suggest(ctx, "u1", "FREQ", 10)
	if err != nil || len(got) != 1 || got[0].Name != "Frequent" {
		t.Fatalf("query filter = %#v, %v", got, err)
	}
	// Limit default and cap both apply. With >10 players, limit 0 and 100
	// still return at most 10.
	for i := 0; i < 8; i++ {
		resolve(t, repo, database, "u1", "Extra"+itoa(int64(i)))
	}
	if got, err := repo.Suggest(ctx, "u1", "", 0); err != nil || len(got) != 10 {
		t.Fatalf("default limit returned %d, %v", len(got), err)
	}
	if got, err := repo.Suggest(ctx, "u1", "", 100); err != nil || len(got) != 10 {
		t.Fatalf("clamped limit returned %d, %v", len(got), err)
	}
	// No history returns an empty slice, not an error.
	empty, err := repo.Suggest(ctx, "nobody", "", 10)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("no history = %#v, %v", empty, err)
	}
}

func TestListAndGetAreUserScoped(t *testing.T) {
	repo, database := setup(t)
	ctx := context.Background()
	alex := resolve(t, repo, database, "u1", "Alex")
	resolve(t, repo, database, "u2", "Bea")
	now := db.Now()
	if _, err := database.Exec(`INSERT INTO player_aliases(user_id,player_id,alias,created_at) VALUES('u1',?,?,?)`, alex, "Al", now); err != nil {
		t.Fatal(err)
	}

	all, err := repo.List(ctx, "u1")
	if err != nil || len(all) != 1 || all[0].ID != alex {
		t.Fatalf("u1 list = %#v, %v", all, err)
	}
	if len(all[0].Aliases) != 2 {
		t.Fatalf("aliases = %#v", all[0].Aliases)
	}
	filtered, err := repo.List(ctx, "u1", "al")
	if err != nil || len(filtered) != 1 {
		t.Fatalf("alias filter = %#v, %v", filtered, err)
	}
	if other, err := repo.List(ctx, "u2"); err != nil || len(other) != 1 || other[0].Name != "Bea" {
		t.Fatalf("u2 list = %#v, %v", other, err)
	}

	if _, err := repo.Get(ctx, "u1", alex); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, "u2", alex); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user get error = %v, want ErrNotFound", err)
	}
	if _, err := repo.Get(ctx, "u1", 99999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get error = %v, want ErrNotFound", err)
	}
}

func TestProfileAggregatesAndSuppression(t *testing.T) {
	repo, database := setup(t)
	ctx := context.Background()

	alice := resolve(t, repo, database, "u1", "Alice")
	bob := resolve(t, repo, database, "u1", "Bob")
	carol := resolve(t, repo, database, "u1", "Carol")
	other := resolve(t, repo, database, "u2", "Alice")

	insertPlay(t, database, "p1", "u1", 1, "2026-01-01")
	addPlayer(t, database, "p1", "ALICE", alice, true, true)
	addPlayer(t, database, "p1", "Bob", bob, false, false)

	insertPlay(t, database, "p2", "u1", 2, "2026-01-02")
	addPlayer(t, database, "p2", "alice", alice, false, false)
	addPlayer(t, database, "p2", "bob", bob, true, false)

	insertPlay(t, database, "p3", "u1", 1, "2026-01-03")
	addPlayer(t, database, "p3", "Alice", alice, true, false)

	insertPlay(t, database, "p4", "u1", 1, "2026-01-04")
	addPlayer(t, database, "p4", "Alice", alice, false, false)

	// Carol has only two plays: rate-based sections stay suppressed.
	insertPlay(t, database, "p5", "u1", 1, "2026-01-05")
	addPlayer(t, database, "p5", "Carol", carol, true, false)
	insertPlay(t, database, "p6", "u1", 1, "2026-01-06")
	addPlayer(t, database, "p6", "Carol", carol, true, false)

	profile, err := repo.Profile(ctx, "u1", alice)
	if err != nil {
		t.Fatal(err)
	}
	if profile.Name != "Alice" || profile.TotalPlays != 4 || profile.Wins != 2 || profile.WinRate != 0.5 {
		t.Fatalf("unexpected totals: %#v", profile)
	}
	if !profile.ShowRates || profile.FirstPlays != 1 || profile.LastPlayedAt != "2026-01-04" {
		t.Fatalf("unexpected profile fields: %#v", profile)
	}
	if profile.PreferredWeight != "Medium-light" {
		t.Fatalf("preferred weight = %q, want Medium-light", profile.PreferredWeight)
	}
	if len(profile.PerGame) != 2 || profile.PerGame[0].GameID != 1 || profile.PerGame[0].Plays != 3 || profile.PerGame[0].Wins != 2 {
		t.Fatalf("per game = %#v", profile.PerGame)
	}
	if len(profile.HeadToHead) != 1 {
		t.Fatalf("head to head = %#v", profile.HeadToHead)
	}
	h := profile.HeadToHead[0]
	if h.PlayerID != bob || h.Name != "Bob" || h.SharedPlays != 2 || h.Wins != 1 || h.OpponentWins != 1 {
		t.Fatalf("unexpected h2h: %#v", h)
	}
	if len(profile.RecentPlays) != 4 || profile.RecentPlays[0].PlayID != "p4" || profile.RecentPlays[3].PlayID != "p1" {
		t.Fatalf("recent plays = %#v", profile.RecentPlays)
	}
	if profile.RecentPlays[3].Name != "ALICE" || !profile.RecentPlays[3].Won || profile.RecentPlays[3].GameName != "Catan" {
		t.Fatalf("recent play keeps recorded name: %#v", profile.RecentPlays[3])
	}

	carolProfile, err := repo.Profile(ctx, "u1", carol)
	if err != nil {
		t.Fatal(err)
	}
	if carolProfile.TotalPlays != 2 || carolProfile.ShowRates {
		t.Fatalf("carol profile should suppress rates: %#v", carolProfile)
	}

	if _, err := repo.Profile(ctx, "u2", alice); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user profile error = %v, want ErrNotFound", err)
	}
	if _, err := repo.Profile(ctx, "u2", other); err != nil {
		t.Fatalf("owner profile: %v", err)
	}
}

func TestDuplicateCandidates(t *testing.T) {
	repo, database := setup(t)
	ctx := context.Background()

	tom := resolve(t, repo, database, "u1", "Tom")
	thomas := resolve(t, repo, database, "u1", "Tommy")
	mia := resolve(t, repo, database, "u1", "Mia")
	luke := resolve(t, repo, database, "u1", "Luke")
	// A pair that appears in the same play is not mergeable and not suggested.
	ivy := resolve(t, repo, database, "u1", "Ivy")
	ivyTwo := resolve(t, repo, database, "u1", "Ivyy")
	u2Tom := resolve(t, repo, database, "u2", "Tom")

	insertPlay(t, database, "p1", "u1", 1, "2026-01-01")
	addPlayer(t, database, "p1", "Tom", tom, false, false)
	insertPlay(t, database, "p2", "u1", 1, "2026-01-01")
	addPlayer(t, database, "p2", "Tommy", thomas, false, false)
	insertPlay(t, database, "p3", "u1", 1, "2026-01-02")
	addPlayer(t, database, "p3", "Tommy", thomas, false, false)

	insertPlay(t, database, "p4", "u1", 1, "2026-02-01")
	addPlayer(t, database, "p4", "Mia", mia, false, false)
	insertPlay(t, database, "p5", "u1", 1, "2026-02-01")
	addPlayer(t, database, "p5", "Luke", luke, false, false)

	insertPlay(t, database, "p6", "u1", 1, "2026-03-01")
	addPlayer(t, database, "p6", "Ivy", ivy, false, false)
	addPlayer(t, database, "p6", "Ivyy", ivyTwo, false, false)

	insertPlay(t, database, "p7", "u2", 1, "2026-01-01")
	addPlayer(t, database, "p7", "Tom", u2Tom, false, false)

	got, err := repo.DuplicateCandidates(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	find := func(source, target int64) *DuplicateCandidate {
		for i := range got {
			if got[i].SourceID == source && got[i].TargetID == target {
				return &got[i]
			}
		}
		return nil
	}
	tomCand := find(tom, thomas)
	if tomCand == nil {
		t.Fatalf("expected Tom -> Tommy candidate, got %#v", got)
	}
	if !strings.Contains(tomCand.Reason, "similar name") {
		t.Fatalf("reason = %q", tomCand.Reason)
	}
	if tomCand.SharedDates != 1 {
		t.Fatalf("shared dates = %d, want 1", tomCand.SharedDates)
	}
	if find(luke, mia) == nil && find(mia, luke) == nil {
		t.Fatalf("expected shared-date candidate between Mia and Luke, got %#v", got)
	}
	if find(ivy, ivyTwo) != nil || find(ivyTwo, ivy) != nil {
		t.Fatalf("co-occurring players must not be suggested: %#v", got)
	}
	for _, c := range got {
		if c.SourceID == u2Tom || c.TargetID == u2Tom {
			t.Fatalf("candidate leaked another user's player: %#v", c)
		}
	}
}
