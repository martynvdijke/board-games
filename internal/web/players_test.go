package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"boardgames/internal/players"
	"boardgames/internal/plays"
)

func (f *playFormFixture) createPlay(t *testing.T, userID string, gameID int64, playedAt string, names ...string) *plays.Play {
	t.Helper()
	list := make([]plays.Player, 0, len(names))
	for i, name := range names {
		list = append(list, plays.Player{Name: name, IsWinner: i == 0, IsFirst: i == 0})
	}
	play, err := f.repo.Create(context.Background(), userID, plays.Input{GameID: gameID, PlayedAt: playedAt, Quantity: 1, Players: list}, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return play
}

func (f *playFormFixture) playerID(t *testing.T, userID, name string) int64 {
	t.Helper()
	list, err := f.players.List(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if strings.EqualFold(p.Name, name) {
			return p.ID
		}
	}
	t.Fatalf("player %q not found", name)
	return 0
}

func (f *playFormFixture) getRaw(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(f.cookie)
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	return rr
}

func TestSuggestPlayersEndpoint(t *testing.T) {
	f := setupPlayForm(t)

	// Unauthenticated callers get JSON 401, never a login redirect.
	req := httptest.NewRequest(http.MethodGet, "/players/suggest?q=a", nil)
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated suggest: got %d, want 401", rr.Code)
	}
	var unauth map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &unauth); err != nil {
		t.Fatalf("unauth body not json: %v %s", err, rr.Body)
	}

	// Twelve recent owner players plus one belonging to someone else.
	for i := 1; i <= 12; i++ {
		name := fmt.Sprintf("P%02d", i)
		date := fmt.Sprintf("2026-03-%02d", i)
		f.createPlay(t, f.owner.ID, f.gameID, date, name)
	}
	f.createPlay(t, f.other.ID, f.gameID, "2026-03-28", "Zelda")
	// A merged alias should be searchable under the canonical name.
	f.createPlay(t, f.owner.ID, f.gameID, "2026-02-01", "Alexandra")
	alex := f.createPlay(t, f.owner.ID, f.gameID, "2026-02-02", "Alex")
	_ = alex
	alexandraID := f.playerID(t, f.owner.ID, "Alexandra")
	alexID := f.playerID(t, f.owner.ID, "Alex")
	if err := f.players.Merge(context.Background(), f.owner.ID, alexandraID, alexID); err != nil {
		t.Fatal(err)
	}

	get := func(query string) []players.Player {
		t.Helper()
		resp := f.getRaw(t, "/players/suggest"+query)
		if resp.Code != http.StatusOK {
			t.Fatalf("suggest%s: %d %s", query, resp.Code, resp.Body)
		}
		var payload struct {
			Players []players.Player `json:"players"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &payload); err != nil {
			t.Fatalf("suggest%s body: %v %s", query, err, resp.Body)
		}
		return payload.Players
	}

	all := get("?q=")
	if len(all) != players.SuggestMaxLimit {
		t.Fatalf("default suggestion limit = %d, want %d", len(all), players.SuggestMaxLimit)
	}
	// Most recent play comes first: the 12th player (2026-03-12).
	if all[0].Name != "P12" || all[0].LastPlayedAt != "2026-03-12" || all[0].Plays != 1 || all[0].ID == 0 {
		t.Fatalf("suggestions not ordered by recency or wrong shape: first=%+v", all[0])
	}
	for _, p := range all {
		if p.Name == "Zelda" {
			t.Fatal("another user's player leaked into suggestions")
		}
	}
	if got := len(get("?q=&limit=50")); got != players.SuggestMaxLimit {
		t.Fatalf("oversized limit returned %d, want at most %d", got, players.SuggestMaxLimit)
	}
	if got := len(get("?q=zelda")); got != 0 {
		t.Fatalf("cross-user search returned %d players", got)
	}
	byAlias := get("?q=alexandra")
	if len(byAlias) != 1 || byAlias[0].ID != alexID || byAlias[0].Name != "Alex" {
		t.Fatalf("alias search = %+v, want Alex (%d)", byAlias, alexID)
	}
	if byAlias[0].Plays != 2 {
		t.Fatalf("merged alias should aggregate both plays, got %d", byAlias[0].Plays)
	}
}

func TestPlayerProfileSectionsAndRateSuppression(t *testing.T) {
	f := setupPlayForm(t)

	// Two plays for Alex: one directly, one merged from the "Alec" spelling.
	f.createPlay(t, f.owner.ID, f.gameID, "2026-01-01", "Alex", "Sam")
	f.createPlay(t, f.owner.ID, f.gameID, "2026-01-02", "Alec")
	alexID := f.playerID(t, f.owner.ID, "Alex")
	alecID := f.playerID(t, f.owner.ID, "Alec")
	if err := f.players.Merge(context.Background(), f.owner.ID, alecID, alexID); err != nil {
		t.Fatal(err)
	}

	low := f.getRaw(t, "/players/"+itoa64(alexID))
	if low.Code != http.StatusOK {
		t.Fatalf("profile below threshold: %d %s", low.Code, low.Body)
	}
	body := low.Body.String()
	for _, want := range []string{
		"Alex", "Alec", "Recorded as", "Not enough plays yet",
		"Recent plays", "By game", "Head-to-head", "Catan", "Sam",
		"Preferred weight", "First plays", "Wins",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("low-play profile missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(body), "win rate") {
		t.Error("rate-based sections should be suppressed below three plays")
	}
	if strings.Contains(body, "33%") || strings.Contains(body, "50%") {
		t.Error("percentage rates leaked below three plays")
	}

	// A third play crosses the threshold.
	f.createPlay(t, f.owner.ID, f.gameID, "2026-01-03", "Sam", "Alex")
	full := f.getRaw(t, "/players/"+itoa64(alexID))
	if full.Code != http.StatusOK {
		t.Fatalf("profile above threshold: %d %s", full.Code, full.Body)
	}
	fullBody := full.Body.String()
	for _, want := range []string{"Win rate", "66%", "Head-to-head", "By game", "Sam"} {
		if !strings.Contains(fullBody, want) {
			t.Errorf("full profile missing %q", want)
		}
	}
	if strings.Contains(fullBody, "Not enough plays yet") {
		t.Error("threshold note should disappear at three plays")
	}
	if !strings.Contains(fullBody, "Recorded as") || !strings.Contains(fullBody, "Alec") {
		t.Error("aliases should stay visible above the threshold")
	}
}

func itoa64(n int64) string {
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

func TestPlayerProfileAndMergeAreOwnerScoped(t *testing.T) {
	f := setupPlayForm(t)
	f.createPlay(t, f.owner.ID, f.gameID, "2026-02-01", "Alex")
	f.createPlay(t, f.other.ID, f.gameID, "2026-02-02", "Mallory")
	alexID := f.playerID(t, f.owner.ID, "Alex")
	malloryID := f.playerID(t, f.other.ID, "Mallory")

	for _, path := range []string{
		"/players/" + itoa64(malloryID),
		"/players/999999",
		"/players/not-a-number",
	} {
		rr := f.getRaw(t, path)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", path, rr.Code)
		}
		if strings.Contains(rr.Body.String(), "Mallory") {
			t.Errorf("%s leaked another user's player", path)
		}
	}

	// Merging into or from a foreign player behaves as 404 and changes nothing.
	for _, values := range []url.Values{
		{"source_id": {itoa64(alexID)}, "target_id": {itoa64(malloryID)}},
		{"source_id": {itoa64(malloryID)}, "target_id": {itoa64(alexID)}},
		{"source_id": {"999999"}, "target_id": {itoa64(alexID)}},
	} {
		rr := f.post(t, "/players/merge", values)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("merge %v: got %d, want 404", values, rr.Code)
		}
	}
	if _, err := f.players.Get(context.Background(), f.owner.ID, alexID); err != nil {
		t.Fatalf("owner player changed after refused merge: %v", err)
	}
	if _, err := f.players.Get(context.Background(), f.other.ID, malloryID); err != nil {
		t.Fatalf("other player changed after refused merge: %v", err)
	}
	if page := f.getRaw(t, "/players"); strings.Contains(page.Body.String(), "Mallory") {
		t.Error("players page leaked another user's player")
	}
}

func TestMergeRequiresCSRFAndMovesPlays(t *testing.T) {
	f := setupPlayForm(t)
	f.createPlay(t, f.owner.ID, f.gameID, "2026-02-01", "Tom")
	f.createPlay(t, f.owner.ID, f.gameID, "2026-02-02", "Tomas")
	tomID := f.playerID(t, f.owner.ID, "Tom")
	tomasID := f.playerID(t, f.owner.ID, "Tomas")

	form := url.Values{"source_id": {itoa64(tomasID)}, "target_id": {itoa64(tomID)}}
	// No CSRF header or form token: middleware refuses before the handler.
	req := httptest.NewRequest(http.MethodPost, "/players/merge", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(f.cookie)
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("merge without CSRF: got %d, want 403", rr.Code)
	}
	if _, err := f.players.Get(context.Background(), f.owner.ID, tomasID); err != nil {
		t.Fatalf("source player should still exist after refused CSRF: %v", err)
	}

	// With the token, the merge succeeds and redirects to the players list.
	resp := f.post(t, "/players/merge", form)
	if resp.Code != http.StatusSeeOther {
		t.Fatalf("merge: got %d, want 303: %s", resp.Code, resp.Body)
	}
	loc, err := url.Parse(resp.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Path != "/players" {
		t.Fatalf("merge redirect = %s, want /players", loc)
	}
	if flash := loc.Query().Get("flash"); !strings.Contains(flash, "Merged Tomas into Tom") {
		t.Fatalf("merge flash = %q", flash)
	}
	if _, err := f.players.Get(context.Background(), f.owner.ID, tomasID); err == nil {
		t.Fatal("source player still exists after merge")
	}
	profile, err := f.players.Profile(context.Background(), f.owner.ID, tomID)
	if err != nil {
		t.Fatal(err)
	}
	if profile.TotalPlays != 2 || profile.Wins != 2 {
		t.Fatalf("merged profile = %d plays / %d wins, want 2 / 2", profile.TotalPlays, profile.Wins)
	}
	foundAlias := false
	for _, a := range profile.Aliases {
		if a == "Tomas" {
			foundAlias = true
		}
	}
	if !foundAlias {
		t.Fatalf("merged alias missing: %v", profile.Aliases)
	}
	// Every play row for Tom now points at the surviving player.
	var linked int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM play_players WHERE player_id=?`, tomID).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 2 {
		t.Fatalf("play links on target = %d, want 2", linked)
	}
	profilePage := f.getRaw(t, "/players/"+itoa64(tomID))
	if profilePage.Code != http.StatusOK || !strings.Contains(profilePage.Body.String(), "Tomas") {
		t.Fatalf("profile after merge: %d %s", profilePage.Code, profilePage.Body)
	}
}

func TestPlayersPageListsPlayersDuplicatesAndForm(t *testing.T) {
	f := setupPlayForm(t)
	f.createPlay(t, f.owner.ID, f.gameID, "2026-02-01", "Tom")
	f.createPlay(t, f.owner.ID, f.gameID, "2026-02-02", "Tomas")
	f.createPlay(t, f.owner.ID, f.gameID, "2026-02-03", "Priya")
	f.createPlay(t, f.other.ID, f.gameID, "2026-02-04", "Mallory")
	tomID := f.playerID(t, f.owner.ID, "Tom")
	tomasID := f.playerID(t, f.owner.ID, "Tomas")

	rr := f.getRaw(t, "/players")
	if rr.Code != http.StatusOK {
		t.Fatalf("players page: %d %s", rr.Code, rr.Body)
	}
	body := rr.Body.String()
	for _, want := range []string{
		"Tom", "Tomas", "Priya", "Possible duplicates",
		`action="/players/merge"`, `name="source_id"`, `name="target_id"`, f.csrf,
		`href="/players/` + itoa64(tomID) + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("players page missing %q", want)
		}
	}
	if strings.Contains(body, "Mallory") {
		t.Error("players page leaked another user's player")
	}

	filtered := f.getRaw(t, "/players?q=tomas")
	if filtered.Code != http.StatusOK {
		t.Fatalf("filtered players page: %d %s", filtered.Code, filtered.Body)
	}
	fbody := filtered.Body.String()
	if !strings.Contains(fbody, `href="/players/`+itoa64(tomasID)+`"`) {
		t.Error("search result missing matching player link")
	}
	if strings.Contains(fbody, `href="/players/`+itoa64(tomID)+`"`) {
		t.Error("search result should only include matches")
	}
	if !strings.Contains(fbody, "match") {
		t.Error("search result summary missing")
	}

	empty := f.getRaw(t, "/players?q=nobody-here")
	if empty.Code != http.StatusOK || !strings.Contains(empty.Body.String(), "No match") {
		t.Fatalf("empty search state missing: %d %s", empty.Code, empty.Body)
	}
}

func TestPlayersPageEmptyStateExplainsSaving(t *testing.T) {
	f := setupPlayForm(t)
	rr := f.getRaw(t, "/players")
	if rr.Code != http.StatusOK {
		t.Fatalf("empty players page: %d %s", rr.Code, rr.Body)
	}
	body := rr.Body.String()
	for _, want := range []string{"No players yet", "saved automatically when you log a play"} {
		if !strings.Contains(body, want) {
			t.Errorf("empty players page missing %q", want)
		}
	}
	if strings.Contains(body, "Possible duplicates") {
		t.Error("empty players page should not show duplicates panel")
	}
}

func TestPlayFormRendersSavedPlayersAndResolvesOnSubmit(t *testing.T) {
	f := setupPlayForm(t)
	f.createPlay(t, f.owner.ID, f.gameID, "2026-03-01", "Alex")
	f.createPlay(t, f.other.ID, f.gameID, "2026-03-02", "Mallory")
	alexID := f.playerID(t, f.owner.ID, "Alex")

	form := f.getRaw(t, "/plays/new")
	if form.Code != http.StatusOK {
		t.Fatalf("play form: %d %s", form.Code, form.Body)
	}
	body := form.Body.String()
	for _, want := range []string{
		`data-known-player`, `value="Alex"`, `data-player-autocomplete`,
		`role="combobox"`, `aria-controls="player-name-0-list"`,
		`data-player-suggest-url="/players/suggest"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("play form missing %q", want)
		}
	}
	if strings.Contains(body, "Mallory") {
		t.Error("play form leaked another user's saved player")
	}

	// A brand-new name creates a saved player, preserving the typed spelling.
	values := url.Values{
		"game_id": {itoa64(f.gameID)}, "played_at": {"2026-03-03"}, "quantity": {"1"},
		"player_name": {"Sam"}, "player_winner": {"0"},
	}
	if rr := f.post(t, "/plays", values); rr.Code != http.StatusSeeOther {
		t.Fatalf("create play with new name: %d %s", rr.Code, rr.Body)
	}
	samID := f.playerID(t, f.owner.ID, "Sam")
	var storedName string
	var storedPlayerID int64
	if err := f.db.QueryRow(`SELECT pp.name, pp.player_id FROM play_players pp JOIN plays p ON p.id=pp.play_id WHERE p.user_id=? ORDER BY p.rowid DESC LIMIT 1`, f.owner.ID).Scan(&storedName, &storedPlayerID); err != nil {
		t.Fatal(err)
	}
	if storedName != "Sam" || storedPlayerID != samID {
		t.Fatalf("new player link = %q/%d, want Sam/%d", storedName, storedPlayerID, samID)
	}

	// An existing spelling (different case) reuses the same canonical player
	// and keeps the recorded spelling as typed.
	again := url.Values{
		"game_id": {itoa64(f.gameID)}, "played_at": {"2026-03-04"}, "quantity": {"1"},
		"player_name": {"alex"},
	}
	if rr := f.post(t, "/plays", again); rr.Code != http.StatusSeeOther {
		t.Fatalf("create play with existing name: %d %s", rr.Code, rr.Body)
	}
	if err := f.db.QueryRow(`SELECT pp.name, pp.player_id FROM play_players pp JOIN plays p ON p.id=pp.play_id WHERE p.user_id=? ORDER BY p.rowid DESC LIMIT 1`, f.owner.ID).Scan(&storedName, &storedPlayerID); err != nil {
		t.Fatal(err)
	}
	if storedName != "alex" || storedPlayerID != alexID {
		t.Fatalf("resolved link = %q/%d, want alex/%d", storedName, storedPlayerID, alexID)
	}
	list, err := f.players.List(context.Background(), f.owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("expected two saved players (Alex, Sam), got %d: %+v", len(list), list)
	}

	// The refreshed form chips now include both saved players.
	refreshed := f.getRaw(t, "/plays/new")
	body = refreshed.Body.String()
	for _, want := range []string{`value="Alex"`, `value="Sam"`} {
		if !strings.Contains(body, want) {
			t.Errorf("refreshed form missing saved player %q", want)
		}
	}
}
