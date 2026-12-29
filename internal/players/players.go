// Package players maintains canonical per-user player records, their aliases,
// and aggregates over play_players. Play names remain the recorded fact; a
// canonical player is a link attached to each play_players row.
package players

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"boardgames/internal/db"
)

var (
	ErrNotFound = errors.New("player not found")
	ErrInvalid  = errors.New("invalid player")
)

const (
	// SuggestDefaultLimit and SuggestMaxLimit bound autocomplete suggestions.
	SuggestDefaultLimit = 10
	SuggestMaxLimit     = 10
	// MinPlaysForRates is the number of plays below which rate-based profile
	// sections should be suppressed.
	MinPlaysForRates = 3
	// RecentPlaysLimit bounds the profile's recent plays list.
	RecentPlaysLimit = 10
)

// Player is a canonical player together with its play aggregate.
type Player struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	Plays        int      `json:"plays"`
	Wins         int      `json:"wins"`
	LastPlayedAt string   `json:"last_played_at"`
	Aliases      []string `json:"aliases,omitempty"`
}

// GameStat aggregates one player's record for one game.
type GameStat struct {
	GameID   int64   `json:"game_id"`
	GameName string  `json:"game_name"`
	Plays    int     `json:"plays"`
	Wins     int     `json:"wins"`
	WinRate  float64 `json:"win_rate"` // wins / plays, 0..1
}

// HeadToHead is a player's record against another linked player on shared
// plays.
type HeadToHead struct {
	PlayerID     int64  `json:"player_id"`
	Name         string `json:"name"`
	SharedPlays  int    `json:"shared_plays"`
	Wins         int    `json:"wins"`
	OpponentWins int    `json:"opponent_wins"`
}

// RecentPlay is one recent play the player attended. Name is the recorded
// play_players spelling, not the canonical display name.
type RecentPlay struct {
	PlayID   string `json:"play_id"`
	GameID   int64  `json:"game_id"`
	GameName string `json:"game_name"`
	Name     string `json:"name"`
	PlayedAt string `json:"played_at"`
	Won      bool   `json:"won"`
}

// Profile is the per-player statistics view. WinRate is wins / TotalPlays
// (0..1). ShowRates is false below MinPlaysForRates so callers can omit
// percentage-based sections.
type Profile struct {
	ID              int64        `json:"id"`
	Name            string       `json:"name"`
	Aliases         []string     `json:"aliases"`
	TotalPlays      int          `json:"total_plays"`
	Wins            int          `json:"wins"`
	WinRate         float64      `json:"win_rate"`
	ShowRates       bool         `json:"show_rates"`
	FirstPlays      int          `json:"first_plays"`
	LastPlayedAt    string       `json:"last_played_at"`
	PreferredWeight string       `json:"preferred_weight,omitempty"`
	PerGame         []GameStat   `json:"per_game"`
	HeadToHead      []HeadToHead `json:"head_to_head"`
	RecentPlays     []RecentPlay `json:"recent_plays"`
}

// DuplicateCandidate suggests merging one player into another. Merging is
// always an explicit user action.
type DuplicateCandidate struct {
	SourceID    int64  `json:"source_id"`
	SourceName  string `json:"source_name"`
	TargetID    int64  `json:"target_id"`
	TargetName  string `json:"target_name"`
	Reason      string `json:"reason"`
	SharedDates int    `json:"shared_dates,omitempty"`
}

// Repo provides player resolution, merge and aggregate queries over *sql.DB.
type Repo struct {
	DB *sql.DB
}

func NewRepo(database *sql.DB) *Repo { return &Repo{DB: database} }

// ResolveTx returns the canonical player id for raw, creating a player and its
// canonical alias on first use. It runs inside the caller's transaction and
// never opens or nests one. Matching is an exact case-insensitive alias lookup
// after trimming; near-duplicate names are never merged automatically. An
// empty raw value yields 0.
func (r *Repo) ResolveTx(ctx context.Context, tx *sql.Tx, userID, raw string) (int64, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return 0, nil
	}

	var id int64
	err := tx.QueryRowContext(ctx,
		`SELECT player_id FROM player_aliases
		 WHERE user_id = ? AND alias = ? COLLATE NOCASE
		 LIMIT 1`, userID, name).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	now := db.Now()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO players(user_id, name, created_at, updated_at) VALUES(?, ?, ?, ?)`,
		userID, name, now, now)
	if err != nil {
		return 0, err
	}
	newID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	aliasRes, err := tx.ExecContext(ctx,
		`INSERT INTO player_aliases(user_id, player_id, alias, created_at)
		 VALUES(?, ?, ?, ?)
		 ON CONFLICT DO NOTHING`, userID, newID, name, now)
	if err != nil {
		return 0, err
	}
	affected, err := aliasRes.RowsAffected()
	if err != nil {
		return 0, err
	}
	if affected == 1 {
		return newID, nil
	}
	// Another writer inserted the same alias concurrently. Discard our
	// placeholder player and re-read the existing link.
	if _, err := tx.ExecContext(ctx, `DELETE FROM players WHERE id = ? AND user_id = ?`, newID, userID); err != nil {
		return 0, err
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT player_id FROM player_aliases
		 WHERE user_id = ? AND alias = ? COLLATE NOCASE
		 LIMIT 1`, userID, name).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

// Merge folds sourceID into targetID atomically inside a new transaction.
func (r *Repo) Merge(ctx context.Context, userID string, sourceID, targetID int64) error {
	return db.WithTx(ctx, r.DB, func(tx *sql.Tx) error {
		return r.MergeTx(ctx, tx, userID, sourceID, targetID)
	})
}

// MergeTx folds sourceID into targetID inside the caller's transaction:
// repoint the user's play_players rows, move aliases (dropping conflicts), delete
// the source player and record an audit row. Any failure leaves both players
// and every link unchanged.
func (r *Repo) MergeTx(ctx context.Context, tx *sql.Tx, userID string, sourceID, targetID int64) error {
	if sourceID <= 0 || targetID <= 0 {
		return fmt.Errorf("%w: both players are required", ErrInvalid)
	}
	if sourceID == targetID {
		return fmt.Errorf("%w: cannot merge a player into itself", ErrInvalid)
	}
	sourceName, err := ownedPlayerNameTx(ctx, tx, userID, sourceID)
	if err != nil {
		return err
	}
	targetName, err := ownedPlayerNameTx(ctx, tx, userID, targetID)
	if err != nil {
		return err
	}

	// A play cannot carry the same canonical player twice. Refuse cleanly
	// before touching anything rather than failing halfway through an update.
	var conflicts int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*)
		 FROM play_players s
		 JOIN plays p ON p.id = s.play_id AND p.user_id = ?
		 JOIN play_players t ON t.play_id = s.play_id AND t.player_id = ?
		 WHERE s.player_id = ?`,
		userID, targetID, sourceID).Scan(&conflicts); err != nil {
		return err
	}
	if conflicts > 0 {
		return fmt.Errorf("%w: both players are already linked on the same play", ErrInvalid)
	}

	// Read source aliases before removing them so they can be reattached.
	rows, err := tx.QueryContext(ctx,
		`SELECT alias, created_at FROM player_aliases
		 WHERE user_id = ? AND player_id = ? ORDER BY id`, userID, sourceID)
	if err != nil {
		return err
	}
	type aliasRow struct{ alias, createdAt string }
	var aliases []aliasRow
	for rows.Next() {
		var a aliasRow
		if err := rows.Scan(&a.alias, &a.createdAt); err != nil {
			rows.Close()
			return err
		}
		aliases = append(aliases, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	seen := map[string]bool{}
	for _, a := range aliases {
		seen[strings.ToLower(strings.TrimSpace(a.alias))] = true
	}
	if !seen[strings.ToLower(sourceName)] {
		aliases = append(aliases, aliasRow{alias: sourceName, createdAt: db.Now()})
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE play_players SET player_id = ?
		 WHERE player_id = ?
		   AND play_id IN (SELECT id FROM plays WHERE user_id = ?)`,
		targetID, sourceID, userID)
	if err != nil {
		return err
	}
	moved, err := res.RowsAffected()
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM player_aliases WHERE user_id = ? AND player_id = ?`,
		userID, sourceID); err != nil {
		return err
	}
	for _, a := range aliases {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO player_aliases(user_id, player_id, alias, created_at)
			 VALUES(?, ?, ?, ?)
			 ON CONFLICT DO NOTHING`,
			userID, targetID, a.alias, a.createdAt); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx,
		`DELETE FROM players WHERE id = ? AND user_id = ?`, sourceID, userID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO player_merges(user_id, source_player_id, target_player_id, source_name, target_name, moved_rows, created_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?)`,
		userID, sourceID, targetID, sourceName, targetName, moved, db.Now()); err != nil {
		return err
	}
	return nil
}

func ownedPlayerNameTx(ctx context.Context, tx *sql.Tx, userID string, id int64) (string, error) {
	var name string
	err := tx.QueryRowContext(ctx,
		`SELECT name FROM players WHERE id = ? AND user_id = ?`, id, userID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return name, nil
}

// Suggest returns up to limit players for autocomplete, ordered by most recent
// play, then play frequency, then name. Non-positive or oversized limits use
// the maximum of 10. query filters case-insensitively against names and aliases.
func (r *Repo) Suggest(ctx context.Context, userID, query string, limit int) ([]Player, error) {
	if limit <= 0 || limit > SuggestMaxLimit {
		limit = SuggestDefaultLimit
	}
	all, err := r.list(ctx, userID, query)
	if err != nil {
		return nil, err
	}
	if len(all) > limit {
		all = all[:limit]
	}
	return all, nil
}

// List returns all of the user's players with play aggregates. An optional
// query filters case-insensitively against names and aliases.
func (r *Repo) List(ctx context.Context, userID string, query ...string) ([]Player, error) {
	q := ""
	if len(query) > 0 {
		q = query[0]
	}
	return r.list(ctx, userID, q)
}

func (r *Repo) list(ctx context.Context, userID, query string) ([]Player, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT pl.id, pl.name,
		        COUNT(p.id) AS plays,
		        COALESCE(SUM(CASE WHEN p.id IS NOT NULL THEN pp.is_winner ELSE 0 END), 0) AS wins,
		        COALESCE(MAX(CASE WHEN p.id IS NOT NULL AND p.played_at <> '' THEN p.played_at END), '') AS last_played
		 FROM players pl
		 LEFT JOIN play_players pp ON pp.player_id = pl.id
		 LEFT JOIN plays p ON p.id = pp.play_id AND p.user_id = pl.user_id
		 WHERE pl.user_id = ?
		 GROUP BY pl.id, pl.name
		 ORDER BY last_played DESC, plays DESC, pl.name COLLATE NOCASE ASC`, userID)
	if err != nil {
		return nil, err
	}
	players := []Player{}
	for rows.Next() {
		var p Player
		if err := rows.Scan(&p.ID, &p.Name, &p.Plays, &p.Wins, &p.LastPlayedAt); err != nil {
			rows.Close()
			return nil, err
		}
		players = append(players, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	aliases, err := r.aliasesByPlayer(ctx, userID)
	if err != nil {
		return nil, err
	}
	for i := range players {
		players[i].Aliases = aliases[players[i].ID]
	}

	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return players, nil
	}
	out := make([]Player, 0, len(players))
	for _, p := range players {
		if matchesQuery(p, q) {
			out = append(out, p)
		}
	}
	return out, nil
}

func matchesQuery(p Player, lowerQuery string) bool {
	if strings.Contains(strings.ToLower(p.Name), lowerQuery) {
		return true
	}
	for _, a := range p.Aliases {
		if strings.Contains(strings.ToLower(a), lowerQuery) {
			return true
		}
	}
	return false
}

func (r *Repo) aliasesByPlayer(ctx context.Context, userID string) (map[int64][]string, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT player_id, alias FROM player_aliases
		 WHERE user_id = ? ORDER BY alias COLLATE NOCASE`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var alias string
		if err := rows.Scan(&id, &alias); err != nil {
			return nil, err
		}
		out[id] = append(out[id], alias)
	}
	return out, rows.Err()
}

// Get returns one player owned by userID with its aggregates, or ErrNotFound.
func (r *Repo) Get(ctx context.Context, userID string, id int64) (Player, error) {
	var p Player
	err := r.DB.QueryRowContext(ctx,
		`SELECT pl.id, pl.name,
		        COUNT(p.id) AS plays,
		        COALESCE(SUM(CASE WHEN p.id IS NOT NULL THEN pp.is_winner ELSE 0 END), 0) AS wins,
		        COALESCE(MAX(CASE WHEN p.id IS NOT NULL AND p.played_at <> '' THEN p.played_at END), '') AS last_played
		 FROM players pl
		 LEFT JOIN play_players pp ON pp.player_id = pl.id
		 LEFT JOIN plays p ON p.id = pp.play_id AND p.user_id = pl.user_id
		 WHERE pl.user_id = ? AND pl.id = ?
		 GROUP BY pl.id, pl.name`, userID, id).
		Scan(&p.ID, &p.Name, &p.Plays, &p.Wins, &p.LastPlayedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Player{}, ErrNotFound
	}
	if err != nil {
		return Player{}, err
	}
	rows, err := r.DB.QueryContext(ctx,
		`SELECT alias FROM player_aliases WHERE user_id = ? AND player_id = ? ORDER BY alias COLLATE NOCASE`,
		userID, id)
	if err != nil {
		return Player{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var alias string
		if err := rows.Scan(&alias); err != nil {
			return Player{}, err
		}
		p.Aliases = append(p.Aliases, alias)
	}
	return p, rows.Err()
}

// Profile builds the per-player statistics view. Cross-user requests return
// ErrNotFound. All aggregates are scoped to userID and canonical player links.
func (r *Repo) Profile(ctx context.Context, userID string, playerID int64) (Profile, error) {
	var p Profile
	err := r.DB.QueryRowContext(ctx,
		`SELECT id, name FROM players WHERE id = ? AND user_id = ?`, playerID, userID).
		Scan(&p.ID, &p.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	p.Aliases = []string{}
	aliasRows, err := r.DB.QueryContext(ctx,
		`SELECT alias FROM player_aliases WHERE user_id = ? AND player_id = ? ORDER BY alias COLLATE NOCASE`,
		userID, playerID)
	if err != nil {
		return Profile{}, err
	}
	for aliasRows.Next() {
		var alias string
		if err := aliasRows.Scan(&alias); err != nil {
			aliasRows.Close()
			return Profile{}, err
		}
		p.Aliases = append(p.Aliases, alias)
	}
	if err := aliasRows.Err(); err != nil {
		aliasRows.Close()
		return Profile{}, err
	}
	aliasRows.Close()

	if err := r.DB.QueryRowContext(ctx,
		`SELECT COUNT(pp.id),
		        COALESCE(SUM(pp.is_winner), 0),
		        COALESCE(SUM(CASE WHEN pp.is_first_play = 1 THEN 1 ELSE 0 END), 0),
		        COALESCE(MAX(CASE WHEN p.played_at <> '' THEN p.played_at END), '')
		 FROM play_players pp
		 JOIN plays p ON p.id = pp.play_id AND p.user_id = ?
		 WHERE pp.player_id = ?`, userID, playerID).
		Scan(&p.TotalPlays, &p.Wins, &p.FirstPlays, &p.LastPlayedAt); err != nil {
		return Profile{}, err
	}
	if p.TotalPlays > 0 {
		p.WinRate = float64(p.Wins) / float64(p.TotalPlays)
	}
	p.ShowRates = p.TotalPlays >= MinPlaysForRates

	p.PerGame = []GameStat{}
	gameRows, err := r.DB.QueryContext(ctx,
		`SELECT g.id, g.name, COUNT(pp.id), COALESCE(SUM(pp.is_winner), 0)
		 FROM play_players pp
		 JOIN plays p ON p.id = pp.play_id AND p.user_id = ?
		 JOIN games g ON g.id = p.game_id
		 WHERE pp.player_id = ?
		 GROUP BY g.id, g.name
		 ORDER BY COUNT(pp.id) DESC, SUM(pp.is_winner) DESC, g.name COLLATE NOCASE ASC`,
		userID, playerID)
	if err != nil {
		return Profile{}, err
	}
	for gameRows.Next() {
		var g GameStat
		if err := gameRows.Scan(&g.GameID, &g.GameName, &g.Plays, &g.Wins); err != nil {
			gameRows.Close()
			return Profile{}, err
		}
		if g.Plays > 0 {
			g.WinRate = float64(g.Wins) / float64(g.Plays)
		}
		p.PerGame = append(p.PerGame, g)
	}
	if err := gameRows.Err(); err != nil {
		gameRows.Close()
		return Profile{}, err
	}
	gameRows.Close()

	p.HeadToHead = []HeadToHead{}
	h2hRows, err := r.DB.QueryContext(ctx,
		`SELECT other.id, other.name,
		        COUNT(DISTINCT p.id) AS shared_plays,
		        COALESCE(SUM(CASE WHEN pp.is_winner = 1 THEN 1 ELSE 0 END), 0) AS wins,
		        COALESCE(SUM(CASE WHEN opp.is_winner = 1 THEN 1 ELSE 0 END), 0) AS opponent_wins
		 FROM play_players pp
		 JOIN plays p ON p.id = pp.play_id AND p.user_id = ?
		 JOIN play_players opp ON opp.play_id = p.id
		      AND opp.player_id IS NOT NULL AND opp.player_id <> pp.player_id
		 JOIN players other ON other.id = opp.player_id AND other.user_id = ?
		 WHERE pp.player_id = ?
		 GROUP BY other.id, other.name
		 ORDER BY shared_plays DESC, other.name COLLATE NOCASE ASC`,
		userID, userID, playerID)
	if err != nil {
		return Profile{}, err
	}
	for h2hRows.Next() {
		var h HeadToHead
		if err := h2hRows.Scan(&h.PlayerID, &h.Name, &h.SharedPlays, &h.Wins, &h.OpponentWins); err != nil {
			h2hRows.Close()
			return Profile{}, err
		}
		p.HeadToHead = append(p.HeadToHead, h)
	}
	if err := h2hRows.Err(); err != nil {
		h2hRows.Close()
		return Profile{}, err
	}
	h2hRows.Close()

	p.RecentPlays = []RecentPlay{}
	recentRows, err := r.DB.QueryContext(ctx,
		`SELECT p.id, p.game_id, g.name, pp.name, p.played_at, pp.is_winner
		 FROM play_players pp
		 JOIN plays p ON p.id = pp.play_id AND p.user_id = ?
		 JOIN games g ON g.id = p.game_id
		 WHERE pp.player_id = ?
		 ORDER BY p.played_at DESC, p.created_at DESC
		 LIMIT ?`, userID, playerID, RecentPlaysLimit)
	if err != nil {
		return Profile{}, err
	}
	for recentRows.Next() {
		var rp RecentPlay
		var won int
		if err := recentRows.Scan(&rp.PlayID, &rp.GameID, &rp.GameName, &rp.Name, &rp.PlayedAt, &won); err != nil {
			recentRows.Close()
			return Profile{}, err
		}
		rp.Won = won == 1
		p.RecentPlays = append(p.RecentPlays, rp)
	}
	if err := recentRows.Err(); err != nil {
		recentRows.Close()
		return Profile{}, err
	}
	recentRows.Close()

	p.PreferredWeight, err = r.preferredWeight(ctx, userID, playerID)
	if err != nil {
		return Profile{}, err
	}
	return p, nil
}

func (r *Repo) preferredWeight(ctx context.Context, userID string, playerID int64) (string, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT g.weight
		 FROM play_players pp
		 JOIN plays p ON p.id = pp.play_id AND p.user_id = ?
		 JOIN games g ON g.id = p.game_id
		 WHERE pp.player_id = ?`, userID, playerID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var weight sql.NullFloat64
		if err := rows.Scan(&weight); err != nil {
			return "", err
		}
		if !weight.Valid {
			continue
		}
		counts[weightBand(weight.Float64)]++
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	order := []string{"Light", "Medium-light", "Medium", "Medium-heavy", "Heavy"}
	best, bestCount := "", 0
	for _, label := range order {
		if counts[label] > bestCount {
			best, bestCount = label, counts[label]
		}
	}
	return best, nil
}

// weightBand mirrors the play statistics weight bands.
func weightBand(w float64) string {
	switch {
	case w < 1.8:
		return "Light"
	case w < 2.6:
		return "Medium-light"
	case w < 3.4:
		return "Medium"
	case w < 4.2:
		return "Medium-heavy"
	default:
		return "Heavy"
	}
}

// DuplicateCandidates suggests likely duplicate players from similar names
// (normalized prefix or edit distance) and shared play dates. Pairs that
// already appear together in one play are skipped because merge would conflict.
func (r *Repo) DuplicateCandidates(ctx context.Context, userID string) ([]DuplicateCandidate, error) {
	all, err := r.list(ctx, userID, "")
	if err != nil {
		return nil, err
	}
	if len(all) < 2 {
		return []DuplicateCandidate{}, nil
	}

	type playInfo struct {
		date    string
		players []int64
	}
	rows, err := r.DB.QueryContext(ctx,
		`SELECT pp.play_id, p.played_at, pp.player_id
		 FROM play_players pp
		 JOIN plays p ON p.id = pp.play_id
		 WHERE p.user_id = ? AND pp.player_id IS NOT NULL`, userID)
	if err != nil {
		return nil, err
	}
	dates := map[int64]map[string]bool{}
	playPlayers := map[string][]int64{}
	for rows.Next() {
		var playID, date string
		var pid int64
		if err := rows.Scan(&playID, &date, &pid); err != nil {
			rows.Close()
			return nil, err
		}
		playPlayers[playID] = append(playPlayers[playID], pid)
		if date != "" {
			if dates[pid] == nil {
				dates[pid] = map[string]bool{}
			}
			dates[pid][date] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	type pairKey struct{ a, b int64 }
	together := map[pairKey]bool{}
	for _, ids := range playPlayers {
		for i := 0; i < len(ids); i++ {
			for j := i + 1; j < len(ids); j++ {
				a, b := ids[i], ids[j]
				if a > b {
					a, b = b, a
				}
				together[pairKey{a, b}] = true
			}
		}
	}

	names := make([][]string, len(all))
	for i, p := range all {
		names[i] = append(names[i], normalizeName(p.Name))
		for _, a := range p.Aliases {
			names[i] = append(names[i], normalizeName(a))
		}
	}

	out := []DuplicateCandidate{}
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			a, b := all[i], all[j]
			key := pairKey{a.ID, b.ID}
			if key.a > key.b {
				key = pairKey{key.b, key.a}
			}
			if together[key] {
				continue
			}
			similar := anySimilarName(names[i], names[j])
			shared := sharedDateCount(dates[a.ID], dates[b.ID])
			if !similar && shared == 0 {
				continue
			}
			source, target := b, a
			if a.Plays > b.Plays || (a.Plays == b.Plays && a.ID < b.ID) {
				source, target = b, a
			} else {
				source, target = a, b
			}
			reason := "similar name"
			switch {
			case similar && shared > 0:
				reason = "similar name and shared play dates"
			case !similar && shared > 0:
				reason = "shared play dates"
			}
			out = append(out, DuplicateCandidate{
				SourceID:    source.ID,
				SourceName:  source.Name,
				TargetID:    target.ID,
				TargetName:  target.Name,
				Reason:      reason,
				SharedDates: shared,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourceName != out[j].SourceName {
			return strings.ToLower(out[i].SourceName) < strings.ToLower(out[j].SourceName)
		}
		if out[i].TargetName != out[j].TargetName {
			return strings.ToLower(out[i].TargetName) < strings.ToLower(out[j].TargetName)
		}
		if out[i].SourceID != out[j].SourceID {
			return out[i].SourceID < out[j].SourceID
		}
		return out[i].TargetID < out[j].TargetID
	})
	return out, nil
}

func normalizeName(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func anySimilarName(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if similarName(x, y) {
				return true
			}
		}
	}
	return false
}

func similarName(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) > len(rb) {
		ra, rb = rb, ra
	}
	if len(ra) >= 3 && strings.HasPrefix(string(rb), string(ra)) {
		return true
	}
	d := levenshtein(ra, rb)
	if len(rb) >= 5 {
		return d <= 2
	}
	return d <= 1
}

func levenshtein(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min3(cur[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

func min3(a, b, c int) int {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}

func sharedDateCount(a, b map[string]bool) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	n := 0
	for d := range a {
		if b[d] {
			n++
		}
	}
	return n
}
