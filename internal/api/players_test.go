package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"boardgames/internal/db"
)

func (f *fixture) createPlayWithPlayers(t *testing.T, token, playedAt string, players []map[string]any) map[string]any {
	t.Helper()
	rr := f.request(t, http.MethodPost, "/v1/plays", token, map[string]any{
		"game_id": f.gameID, "played_at": playedAt, "quantity": 1, "players": players,
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create play with players: %d %s", rr.Code, rr.Body)
	}
	return decode(t, rr)["data"].(map[string]any)
}

func playerIDFromPlay(t *testing.T, play map[string]any, index int) int64 {
	t.Helper()
	players, ok := play["players"].([]any)
	if !ok || len(players) <= index {
		t.Fatalf("play has no player %d: %v", index, play)
	}
	entry := players[index].(map[string]any)
	raw, ok := entry["player_id"].(float64)
	if !ok || raw <= 0 {
		t.Fatalf("player %d has no player_id: %v", index, entry)
	}
	return int64(raw)
}

func (f *fixture) otherUserToken(t *testing.T, scopes []string) (string, string) {
	t.Helper()
	ctx := context.Background()
	other, err := f.handler.Auth.UpsertUser(ctx, "other-players@example.com", "Other", "", false)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := f.handler.Auth.CreateToken(ctx, other.ID, "other", scopes)
	if err != nil {
		t.Fatal(err)
	}
	return other.ID, token
}

func TestPlayersListOrderingSearchLimitAndScoping(t *testing.T) {
	f := setupAPI(t)

	f.createPlayWithPlayers(t, f.write, "2026-05-01", []map[string]any{{"name": "Recent"}})
	for _, date := range []string{"2026-04-01", "2026-04-02", "2026-04-03"} {
		f.createPlayWithPlayers(t, f.write, date, []map[string]any{{"name": "Frequent"}})
	}
	alpha := f.createPlayWithPlayers(t, f.write, "2026-04-01", []map[string]any{{"name": "Alpha"}})
	f.createPlayWithPlayers(t, f.write, "2026-04-01", []map[string]any{{"name": "Zeta"}})
	alphaID := playerIDFromPlay(t, alpha, 0)
	if _, err := f.db.Exec(`INSERT INTO player_aliases(user_id,player_id,alias,created_at) VALUES(?,?,?,?)`,
		f.user.ID, alphaID, "Ally", db.Now()); err != nil {
		t.Fatal(err)
	}

	// Another user's players must never leak into the owner's list.
	otherID, otherToken := f.otherUserToken(t, []string{"read", "write"})
	otherGame := f.addOwnedGame(t, otherID, 8801, "Other Game")
	rr := f.request(t, http.MethodPost, "/v1/plays", otherToken, map[string]any{
		"game_id": otherGame, "played_at": "2026-06-01", "quantity": 1,
		"players": []map[string]any{{"name": "Intruder"}},
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("other play: %d %s", rr.Code, rr.Body)
	}

	rr = f.request(t, http.MethodGet, "/v1/players", f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /v1/players: %d %s", rr.Code, rr.Body)
	}
	body := decode(t, rr)
	rows, ok := body["players"].([]any)
	if !ok || len(rows) != 4 {
		t.Fatalf("players = %#v, want 4", body["players"])
	}
	wantOrder := []string{"Recent", "Frequent", "Alpha", "Zeta"}
	for i, want := range wantOrder {
		row := rows[i].(map[string]any)
		if row["name"] != want {
			t.Errorf("players[%d] = %v, want %q", i, row["name"], want)
		}
		for _, key := range []string{"id", "name", "plays", "wins", "last_played_at", "aliases"} {
			if _, ok := row[key]; !ok {
				t.Errorf("players[%d] missing %q: %v", i, key, row)
			}
		}
		if _, ok := row["aliases"].([]any); !ok {
			t.Errorf("players[%d].aliases is not an array: %v", i, row["aliases"])
		}
	}
	if got := rows[0].(map[string]any)["last_played_at"]; got != "2026-05-01" {
		t.Errorf("recent last_played_at = %v", got)
	}
	if got := rows[1].(map[string]any)["plays"]; got != float64(3) {
		t.Errorf("frequent plays = %v, want 3", got)
	}
	// Aliases include the canonical name and any explicit aliases.
	alphaRow := rows[2].(map[string]any)
	aliases := alphaRow["aliases"].([]any)
	if len(aliases) != 2 || aliases[0] != "Ally" || aliases[1] != "Alpha" {
		t.Errorf("alpha aliases = %#v", aliases)
	}

	// Search matches names and aliases case-insensitively.
	for _, tc := range []struct{ query, want string }{
		{"?q=FREQ", "Frequent"},
		{"?q=ally", "Alpha"},
	} {
		rr = f.request(t, http.MethodGet, "/v1/players"+tc.query, f.read, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /v1/players%s: %d %s", tc.query, rr.Code, rr.Body)
		}
		filtered := decode(t, rr)["players"].([]any)
		if len(filtered) != 1 || filtered[0].(map[string]any)["name"] != tc.want {
			t.Errorf("GET /v1/players%s = %#v, want %q", tc.query, filtered, tc.want)
		}
	}

	// No matches and no history both return a non-nil empty array.
	rr = f.request(t, http.MethodGet, "/v1/players?q=nobody", f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("empty search: %d %s", rr.Code, rr.Body)
	}
	empty, ok := decode(t, rr)["players"].([]any)
	if !ok || len(empty) != 0 {
		t.Errorf("empty search players = %#v", decode(t, rr)["players"])
	}

	// limit defaults to 50 and clamps numeric outliers to 1..200.
	rr = f.request(t, http.MethodGet, "/v1/players?limit=2", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 2 {
		t.Errorf("limit=2 returned %d players", len(rows))
	}
	rr = f.request(t, http.MethodGet, "/v1/players?limit=0", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 1 {
		t.Errorf("limit=0 returned %d players, want clamped to 1", len(rows))
	}
	rr = f.request(t, http.MethodGet, "/v1/players?limit=999", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 4 {
		t.Errorf("limit=999 returned %d players, want all 4", len(rows))
	}
	rr = f.request(t, http.MethodGet, "/v1/players?limit=abc", f.read, nil)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("limit=abc = %d %s, want 400", rr.Code, rr.Body)
	}
	env := decode(t, rr)["error"].(map[string]any)
	if env["code"] != "invalid_request" || env["fields"] == nil {
		t.Errorf("invalid limit envelope = %v", env)
	}
}

func TestPlayersSuggestEmptyOrderingAndLimit(t *testing.T) {
	f := setupAPI(t)

	// No history returns a non-nil empty array.
	rr := f.request(t, http.MethodGet, "/v1/players/suggest", f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("empty suggest: %d %s", rr.Code, rr.Body)
	}
	if rows, ok := decode(t, rr)["players"].([]any); !ok || len(rows) != 0 {
		t.Fatalf("empty suggest players = %#v", decode(t, rr)["players"])
	}

	names := []string{"Player00", "Player01", "Player02", "Player03", "Player04", "Player05",
		"Player06", "Player07", "Player08", "Player09", "Player10", "Player11"}
	players := make([]map[string]any, 0, len(names))
	for _, name := range names {
		players = append(players, map[string]any{"name": name})
	}
	f.createPlayWithPlayers(t, f.write, "2026-03-01", players)

	rr = f.request(t, http.MethodGet, "/v1/players/suggest", f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("suggest: %d %s", rr.Code, rr.Body)
	}
	rows, ok := decode(t, rr)["players"].([]any)
	if !ok || len(rows) != 10 {
		t.Fatalf("suggest default returned %d players, want 10", len(rows))
	}
	if rows[0].(map[string]any)["name"] != "Player00" || rows[9].(map[string]any)["name"] != "Player09" {
		t.Errorf("suggest ordering = %v .. %v", rows[0].(map[string]any)["name"], rows[9].(map[string]any)["name"])
	}

	rr = f.request(t, http.MethodGet, "/v1/players/suggest?limit=2", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 2 {
		t.Errorf("suggest limit=2 returned %d", len(rows))
	}
	rr = f.request(t, http.MethodGet, "/v1/players/suggest?limit=100", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 10 {
		t.Errorf("suggest limit=100 returned %d, want clamped to 10", len(rows))
	}
	rr = f.request(t, http.MethodGet, "/v1/players/suggest?limit=0", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 10 {
		t.Errorf("suggest limit=0 returned %d, want default 10", len(rows))
	}
	rr = f.request(t, http.MethodGet, "/v1/players/suggest?q=Player11", f.read, nil)
	filtered := decode(t, rr)["players"].([]any)
	if len(filtered) != 1 || filtered[0].(map[string]any)["name"] != "Player11" {
		t.Errorf("suggest q filter = %#v", filtered)
	}
	rr = f.request(t, http.MethodGet, "/v1/players/suggest?limit=abc", f.read, nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("suggest limit=abc = %d %s, want 400", rr.Code, rr.Body)
	}
}

func TestPlayerProfileAndPlayPlayerID(t *testing.T) {
	f := setupAPI(t)

	p1 := f.createPlayWithPlayers(t, f.write, "2026-01-01", []map[string]any{
		{"name": "Alice", "is_winner": true, "is_first_play": true},
		{"name": "Bob"},
	})
	aliceID := playerIDFromPlay(t, p1, 0)
	bobID := playerIDFromPlay(t, p1, 1)
	if aliceID == bobID {
		t.Fatalf("Alice and Bob share player id %d", aliceID)
	}

	p2 := f.createPlayWithPlayers(t, f.write, "2026-01-02", []map[string]any{
		{"name": "ALICE"},
		{"name": "Bob", "is_winner": true},
	})
	if got := playerIDFromPlay(t, p2, 0); got != aliceID {
		t.Fatalf("case-insensitive alias should link to Alice %d, got %d", aliceID, got)
	}
	if got := playerIDFromPlay(t, p2, 0); got != playerIDFromPlay(t, p1, 0) {
		t.Fatalf("Alice link changed between plays")
	}
	f.createPlayWithPlayers(t, f.write, "2026-01-03", []map[string]any{
		{"name": "Alice", "is_winner": true},
	})

	// Play list, get and patch all serialize player_id for linked players.
	p1ID := p1["id"].(string)
	rr := f.request(t, http.MethodGet, "/v1/plays/"+p1ID, f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get play: %d %s", rr.Code, rr.Body)
	}
	gotP1 := decode(t, rr)["data"].(map[string]any)
	if got := playerIDFromPlay(t, gotP1, 0); got != aliceID {
		t.Errorf("GET play Alice player_id = %d, want %d", got, aliceID)
	}
	rr = f.request(t, http.MethodPatch, "/v1/plays/"+p1ID, f.write, map[string]any{"notes": "edited"})
	if rr.Code != http.StatusOK {
		t.Fatalf("patch play: %d %s", rr.Code, rr.Body)
	}
	if got := playerIDFromPlay(t, decode(t, rr)["data"].(map[string]any), 0); got != aliceID {
		t.Errorf("PATCH play Alice player_id = %d, want %d", got, aliceID)
	}
	rr = f.request(t, http.MethodGet, "/v1/plays?game_id="+itoa(f.gameID), f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list plays: %d %s", rr.Code, rr.Body)
	}
	list := decode(t, rr)["data"].([]any)
	if len(list) != 3 {
		t.Fatalf("list plays returned %d, want 3", len(list))
	}
	if got := playerIDFromPlay(t, list[0].(map[string]any), 0); got != aliceID {
		t.Errorf("list play Alice player_id = %d, want %d", got, aliceID)
	}

	// Profile carries the full statistics shape.
	rr = f.request(t, http.MethodGet, "/v1/players/"+itoa(aliceID), f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get player: %d %s", rr.Code, rr.Body)
	}
	profile, ok := decode(t, rr)["player"].(map[string]any)
	if !ok {
		t.Fatalf("missing player envelope: %s", rr.Body)
	}
	for _, key := range []string{"id", "name", "aliases", "total_plays", "wins", "win_rate", "show_rates",
		"first_plays", "last_played_at", "preferred_weight", "per_game", "head_to_head", "recent_plays"} {
		if _, ok := profile[key]; !ok {
			t.Errorf("profile missing %q: %v", key, profile)
		}
	}
	if profile["name"] != "Alice" || profile["total_plays"] != float64(3) || profile["wins"] != float64(2) {
		t.Errorf("profile totals = %v", profile)
	}
	if profile["show_rates"] != true || profile["first_plays"] != float64(1) || profile["last_played_at"] != "2026-01-03" {
		t.Errorf("profile metadata = %v", profile)
	}
	if profile["preferred_weight"] != "Medium-light" {
		t.Errorf("preferred_weight = %v, want Medium-light", profile["preferred_weight"])
	}
	if rate, _ := profile["win_rate"].(float64); rate < 0.66 || rate > 0.67 {
		t.Errorf("win_rate = %v, want 2/3", profile["win_rate"])
	}
	if aliases, ok := profile["aliases"].([]any); !ok || len(aliases) != 1 || aliases[0] != "Alice" {
		t.Errorf("aliases = %#v", profile["aliases"])
	}
	perGame := profile["per_game"].([]any)
	if len(perGame) != 1 {
		t.Fatalf("per_game = %#v", perGame)
	}
	gameStat := perGame[0].(map[string]any)
	if int64(gameStat["game_id"].(float64)) != f.gameID || gameStat["game_name"] != "Catan" ||
		gameStat["plays"] != float64(3) || gameStat["wins"] != float64(2) {
		t.Errorf("game stat = %#v", gameStat)
	}
	h2h := profile["head_to_head"].([]any)
	if len(h2h) != 1 {
		t.Fatalf("head_to_head = %#v", h2h)
	}
	head := h2h[0].(map[string]any)
	if int64(head["player_id"].(float64)) != bobID || head["name"] != "Bob" ||
		head["shared_plays"] != float64(2) || head["wins"] != float64(1) || head["opponent_wins"] != float64(1) {
		t.Errorf("head to head = %#v", head)
	}
	recent := profile["recent_plays"].([]any)
	if len(recent) != 3 {
		t.Fatalf("recent_plays = %#v", recent)
	}
	newest := recent[0].(map[string]any)
	if newest["play_id"] == "" || newest["game_name"] != "Catan" || newest["name"] != "Alice" ||
		newest["played_at"] != "2026-01-03" || newest["won"] != true {
		t.Errorf("newest recent play = %#v", newest)
	}
	if got := recent[1].(map[string]any)["name"]; got != "ALICE" {
		t.Errorf("recent play should keep recorded spelling ALICE, got %v", got)
	}
	// Bob's two plays suppress rate-based sections.
	rr = f.request(t, http.MethodGet, "/v1/players/"+itoa(bobID), f.read, nil)
	bobProfile := decode(t, rr)["player"].(map[string]any)
	if bobProfile["total_plays"] != float64(2) || bobProfile["show_rates"] != false {
		t.Errorf("Bob profile should suppress rates: %v", bobProfile)
	}

	// Cross-user, missing and malformed ids are 404, never 403.
	_, otherToken := f.otherUserToken(t, []string{"read", "write"})
	for _, tc := range []struct{ path, token string }{
		{"/v1/players/" + itoa(aliceID), otherToken},
		{"/v1/players/999999", f.read},
		{"/v1/players/not-a-number", f.read},
		{"/v1/players/0", f.read},
	} {
		rr := f.request(t, http.MethodGet, tc.path, tc.token, nil)
		if rr.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d %s, want 404", tc.path, rr.Code, rr.Body)
			continue
		}
		if env := decode(t, rr)["error"].(map[string]any); env["code"] != "not_found" {
			t.Errorf("GET %s error = %v", tc.path, env)
		}
	}

	// Unlinked player rows omit player_id rather than sending zero.
	if _, err := f.db.Exec(`UPDATE play_players SET player_id=NULL WHERE play_id=? AND name='Alice'`, p1ID); err != nil {
		t.Fatal(err)
	}
	rr = f.request(t, http.MethodGet, "/v1/plays/"+p1ID, f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("get unlinked play: %d %s", rr.Code, rr.Body)
	}
	unlinked := decode(t, rr)["data"].(map[string]any)["players"].([]any)[0].(map[string]any)
	if _, ok := unlinked["player_id"]; ok {
		t.Errorf("unlinked player should omit player_id: %v", unlinked)
	}
}

func TestPlayerMergeSuccess(t *testing.T) {
	f := setupAPI(t)

	sourcePlay := f.createPlayWithPlayers(t, f.write, "2026-02-01", []map[string]any{{"name": "Alex", "is_winner": true}})
	targetPlay := f.createPlayWithPlayers(t, f.write, "2026-02-02", []map[string]any{{"name": "Alexander"}})
	sourceID := playerIDFromPlay(t, sourcePlay, 0)
	targetID := playerIDFromPlay(t, targetPlay, 0)
	if _, err := f.db.Exec(`INSERT INTO player_aliases(user_id,player_id,alias,created_at) VALUES(?,?,?,?)`,
		f.user.ID, sourceID, "Al", db.Now()); err != nil {
		t.Fatal(err)
	}

	rr := f.request(t, http.MethodPost, "/v1/players/merge", f.write,
		map[string]any{"source_id": sourceID, "target_id": targetID})
	if rr.Code != http.StatusOK {
		t.Fatalf("merge: %d %s", rr.Code, rr.Body)
	}
	body := decode(t, rr)
	if body["merged"] != true || int64(body["source_id"].(float64)) != sourceID || int64(body["target_id"].(float64)) != targetID {
		t.Fatalf("merge response = %v", body)
	}

	// Source is gone; target has both plays and the source aliases.
	if rr := f.request(t, http.MethodGet, "/v1/players/"+itoa(sourceID), f.read, nil); rr.Code != http.StatusNotFound {
		t.Errorf("source profile after merge = %d %s, want 404", rr.Code, rr.Body)
	}
	rr = f.request(t, http.MethodGet, "/v1/players/"+itoa(targetID), f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("target profile: %d %s", rr.Code, rr.Body)
	}
	profile := decode(t, rr)["player"].(map[string]any)
	if profile["total_plays"] != float64(2) {
		t.Errorf("target total_plays = %v, want 2", profile["total_plays"])
	}
	aliases := profile["aliases"].([]any)
	wantAliases := []string{"Al", "Alex", "Alexander"}
	if len(aliases) != len(wantAliases) {
		t.Fatalf("target aliases = %#v, want %v", aliases, wantAliases)
	}
	for i, want := range wantAliases {
		if aliases[i] != want {
			t.Errorf("alias[%d] = %v, want %q", i, aliases[i], want)
		}
	}

	// The source play now links to target, keeping the recorded name.
	sourcePlayID := sourcePlay["id"].(string)
	rr = f.request(t, http.MethodGet, "/v1/plays/"+sourcePlayID, f.read, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("source play after merge: %d %s", rr.Code, rr.Body)
	}
	player := decode(t, rr)["data"].(map[string]any)["players"].([]any)[0].(map[string]any)
	if int64(player["player_id"].(float64)) != targetID || player["name"] != "Alex" {
		t.Errorf("merged play player = %v, want target %d named Alex", player, targetID)
	}
	rr = f.request(t, http.MethodGet, "/v1/players", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 1 {
		t.Errorf("list after merge = %#v, want one player", rows)
	}
}

func TestPlayerMergeValidationAndConflict(t *testing.T) {
	f := setupAPI(t)

	play := f.createPlayWithPlayers(t, f.write, "2026-02-01", []map[string]any{
		{"name": "Alex"}, {"name": "Alexander"},
	})
	sourceID := playerIDFromPlay(t, play, 0)
	targetID := playerIDFromPlay(t, play, 1)

	for _, tc := range []struct {
		name       string
		body       map[string]any
		wantStatus int
		wantCode   string
		wantField  string
	}{
		{"missing both", map[string]any{}, http.StatusBadRequest, "invalid_request", "source_id"},
		{"missing target", map[string]any{"source_id": sourceID}, http.StatusBadRequest, "invalid_request", "target_id"},
		{"self merge", map[string]any{"source_id": sourceID, "target_id": sourceID}, http.StatusBadRequest, "invalid_request", "target_id"},
		{"same-play conflict", map[string]any{"source_id": sourceID, "target_id": targetID}, http.StatusConflict, "conflict", "target_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := f.request(t, http.MethodPost, "/v1/players/merge", f.write, tc.body)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d %s, want %d", rr.Code, rr.Body, tc.wantStatus)
			}
			env, ok := decode(t, rr)["error"].(map[string]any)
			if !ok {
				t.Fatalf("missing error envelope: %s", rr.Body)
			}
			if env["code"] != tc.wantCode {
				t.Errorf("code = %v, want %q", env["code"], tc.wantCode)
			}
			if msg, _ := env["message"].(string); msg == "" {
				t.Errorf("missing error message: %v", env)
			}
			fields, _ := env["fields"].(map[string]any)
			if fields == nil || fields[tc.wantField] == nil {
				t.Errorf("fields = %v, want %q", env["fields"], tc.wantField)
			}
		})
	}

	// Unknown JSON fields are rejected by decodeJSON.
	rr := f.request(t, http.MethodPost, "/v1/players/merge", f.write,
		map[string]any{"source_id": sourceID, "target_id": targetID, "extra": true})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown field = %d %s, want 400", rr.Code, rr.Body)
	}
	if env := decode(t, rr)["error"].(map[string]any); env["code"] != "invalid_json" {
		t.Errorf("unknown field code = %v", env["code"])
	}

	// Neither failed validation nor the conflict changed either player.
	for _, id := range []int64{sourceID, targetID} {
		if rr := f.request(t, http.MethodGet, "/v1/players/"+itoa(id), f.read, nil); rr.Code != http.StatusOK {
			t.Errorf("player %d should remain after failed merge: %d", id, rr.Code)
		}
	}
}

func TestPlayerMergeCrossUserIsNotFound(t *testing.T) {
	f := setupAPI(t)
	play := f.createPlayWithPlayers(t, f.write, "2026-02-01", []map[string]any{{"name": "Alex"}})
	sourceID := playerIDFromPlay(t, play, 0)
	otherPlay := f.createPlayWithPlayers(t, f.write, "2026-02-02", []map[string]any{{"name": "Alexander"}})
	targetID := playerIDFromPlay(t, otherPlay, 0)

	_, otherToken := f.otherUserToken(t, []string{"read", "write"})
	rr := f.request(t, http.MethodPost, "/v1/players/merge", otherToken,
		map[string]any{"source_id": sourceID, "target_id": targetID})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("cross-user merge = %d %s, want 404", rr.Code, rr.Body)
	}
	if env := decode(t, rr)["error"].(map[string]any); env["code"] != "not_found" {
		t.Errorf("cross-user merge code = %v", env["code"])
	}
	rr = f.request(t, http.MethodGet, "/v1/players", f.read, nil)
	if rows := decode(t, rr)["players"].([]any); len(rows) != 2 {
		t.Errorf("cross-user merge changed owner's players: %#v", rows)
	}
}

func TestPlayersAuthAndScopes(t *testing.T) {
	f := setupAPI(t)
	play := f.createPlayWithPlayers(t, f.write, "2026-02-01", []map[string]any{
		{"name": "Alex"}, {"name": "Alexander"},
	})
	sourceID := playerIDFromPlay(t, play, 0)
	targetID := playerIDFromPlay(t, play, 1)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v1/players"},
		{http.MethodGet, "/v1/players/suggest"},
		{http.MethodGet, "/v1/players/" + itoa(sourceID)},
		{http.MethodPost, "/v1/players/merge"},
	} {
		rr := f.request(t, tc.method, tc.path, "", nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauthenticated = %d, want 401", tc.method, tc.path, rr.Code)
		}
	}

	// A trmnl-only token cannot read or mutate players.
	trmnlToken, _, err := f.handler.Auth.CreateToken(context.Background(), f.user.ID, "trmnl", []string{"trmnl"})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/players", "/v1/players/suggest", "/v1/players/" + itoa(sourceID)} {
		if rr := f.request(t, http.MethodGet, path, trmnlToken, nil); rr.Code != http.StatusForbidden {
			t.Errorf("GET %s with trmnl token = %d, want 403", path, rr.Code)
		}
	}

	// Merge requires the write scope, not merely read.
	rr := f.request(t, http.MethodPost, "/v1/players/merge", f.read,
		map[string]any{"source_id": sourceID, "target_id": targetID})
	if rr.Code != http.StatusForbidden {
		t.Errorf("merge with read token = %d %s, want 403", rr.Code, rr.Body)
	}
	for _, path := range []string{"/v1/players", "/v1/players/suggest", "/v1/players/" + itoa(sourceID)} {
		if rr := f.request(t, http.MethodGet, path, f.read, nil); rr.Code != http.StatusOK {
			t.Errorf("GET %s with read token = %d %s, want 200", path, rr.Code, rr.Body)
		}
	}
}

func TestOpenAPIPlayerEndpointsAndRefs(t *testing.T) {
	data, err := assets.ReadFile("openapi.json")
	if err != nil {
		t.Fatalf("read openapi: %v", err)
	}
	var spec map[string]any
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatalf("openapi.json is not valid JSON: %v", err)
	}

	tags := spec["tags"].([]any)
	foundTag := false
	for _, raw := range tags {
		if raw.(map[string]any)["name"] == "Players" {
			foundTag = true
		}
	}
	if !foundTag {
		t.Error("missing Players tag")
	}

	paths := spec["paths"].(map[string]any)
	for _, tc := range []struct{ path, method string }{
		{"/players", "get"},
		{"/players", "delete"},
		{"/players/suggest", "get"},
		{"/players/{id}", "get"},
		{"/players/merge", "post"},
	} {
		item, ok := paths[tc.path].(map[string]any)
		if !ok || item[tc.method] == nil {
			t.Errorf("openapi missing %s %s", strings.ToUpper(tc.method), tc.path)
		}
	}

	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"PlayerSummary", "PlayerProfile", "GameStat", "HeadToHead",
		"RecentPlay", "FirstPlay", "PlayerMergeRequest", "PlayerMergeResponse"} {
		if schemas[name] == nil {
			t.Errorf("openapi missing schema %s", name)
		}
	}
	playPlayer := schemas["Player"].(map[string]any)["properties"].(map[string]any)
	if playPlayer["player_id"] == nil {
		t.Error("openapi Player schema missing optional player_id")
	}

	// Every local $ref must resolve so the served spec is valid.
	var walk func(any)
	walk = func(v any) {
		switch value := v.(type) {
		case map[string]any:
			for k, child := range value {
				if k == "$ref" {
					ref, _ := child.(string)
					if strings.HasPrefix(ref, "#/") {
						var cur any = spec
						for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
							part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
							m, ok := cur.(map[string]any)
							if !ok {
								t.Errorf("unresolvable $ref %q", ref)
								return
							}
							cur, ok = m[part]
							if !ok {
								t.Errorf("unresolvable $ref %q", ref)
								return
							}
						}
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(spec)
}
