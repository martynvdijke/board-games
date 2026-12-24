package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"boardgames/internal/db"
)

const mcpTestToken = "test-mcp-secret"

func mcpNum(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return -1
}

func setupMCP(t *testing.T) *fixture {
	t.Helper()
	t.Setenv("MCP_TOKEN", mcpTestToken)
	t.Setenv("MCP_USER_ID", "")
	return setupAPI(t)
}

func (f *fixture) mcpRequest(t *testing.T, method, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	return rr
}

type mcpTestEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeMCP(t *testing.T, rr *httptest.ResponseRecorder) mcpTestEnvelope {
	t.Helper()
	var env mcpTestEnvelope
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON-RPC envelope (%q): %v", rr.Body.String(), err)
	}
	return env
}

func (f *fixture) mcpTool(t *testing.T, name string, args any) (map[string]any, bool, string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	if err != nil {
		t.Fatal(err)
	}
	rr := f.mcpRequest(t, http.MethodPost, mcpTestToken, string(payload))
	if rr.Code != http.StatusOK {
		t.Fatalf("tool %s: expected 200, got %d: %s", name, rr.Code, rr.Body.String())
	}
	env := decodeMCP(t, rr)
	if env.Error != nil {
		t.Fatalf("tool %s: unexpected RPC error %+v", name, env.Error)
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent map[string]any `json:"structuredContent"`
		IsError           bool           `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatalf("tool %s: invalid result: %v", name, err)
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	return result.StructuredContent, result.IsError, text
}

func TestMCPAuth(t *testing.T) {
	f := setupMCP(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"ping"}`

	for _, tc := range []struct {
		name, token string
	}{
		{"missing", ""},
		{"wrong", "wrong-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := f.mcpRequest(t, http.MethodPost, tc.token, body)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d: %s", rr.Code, rr.Body.String())
			}
			if got := rr.Header().Get("WWW-Authenticate"); got != "Bearer" {
				t.Errorf("WWW-Authenticate = %q, want Bearer", got)
			}
			env := decodeMCP(t, rr)
			if env.Error == nil || env.Error.Code != -32001 || env.Error.Message != "unauthorized" {
				t.Errorf("unexpected error envelope: %+v", env.Error)
			}
			if strings.TrimSpace(string(env.ID)) != "null" {
				t.Errorf("id = %s, want null", env.ID)
			}
		})
	}

	// Unset MCP_TOKEN rejects every bearer token, including an empty header.
	unset := &MCPHandler{
		DB: f.db, Games: f.handler.Games, Plays: f.handler.Plays,
		Loans: f.handler.Loans, Venues: f.handler.Venues,
		Token: "", UserID: f.user.ID,
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer anything")
	rr := httptest.NewRecorder()
	unset.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unset MCP_TOKEN: expected 401, got %d", rr.Code)
	}

	// Non-POST is rejected with 405 before auth/body handling.
	rr = f.mcpRequest(t, http.MethodGet, "", "")
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: expected 405, got %d", rr.Code)
	}
	if got := rr.Header().Get("Allow"); got != "POST" {
		t.Errorf("Allow = %q, want POST", got)
	}
}

func TestMCPInitializeToolsListPing(t *testing.T) {
	f := setupMCP(t)

	rr := f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("initialize: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("MCP-Protocol-Version"); got != "2025-03-26" {
		t.Errorf("MCP-Protocol-Version = %q, want 2025-03-26", got)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	env := decodeMCP(t, rr)
	if env.Error != nil {
		t.Fatalf("initialize RPC error: %+v", env.Error)
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools struct {
				ListChanged bool `json:"listChanged"`
			} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(env.Result, &init); err != nil {
		t.Fatalf("decode initialize: %v", err)
	}
	if init.ProtocolVersion != "2025-03-26" {
		t.Errorf("protocolVersion = %q", init.ProtocolVersion)
	}
	if init.ServerInfo.Name != mcpServerName || init.ServerInfo.Version != mcpServerVersion {
		t.Errorf("serverInfo = %+v", init.ServerInfo)
	}
	if init.Capabilities.Tools.ListChanged {
		t.Error("tools.listChanged should be false")
	}
	if init.Instructions == "" {
		t.Error("instructions must not be empty")
	}

	// Unknown protocol version falls back to the latest supported revision.
	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`)
	env = decodeMCP(t, rr)
	if err := json.Unmarshal(env.Result, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != mcpDefaultProtocol {
		t.Errorf("fallback protocolVersion = %q, want %q", init.ProtocolVersion, mcpDefaultProtocol)
	}

	// Notifications get 202 with an empty body.
	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if rr.Code != http.StatusAccepted {
		t.Errorf("notification: expected 202, got %d", rr.Code)
	}
	if rr.Body.Len() != 0 {
		t.Errorf("notification: expected empty body, got %q", rr.Body.String())
	}
	// With an id the same notification method is answered with an empty object.
	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":9,"method":"notifications/cancelled"}`)
	if rr.Code != http.StatusOK || strings.TrimSpace(string(decodeMCP(t, rr).Result)) != "{}" {
		t.Errorf("notifications/cancelled with id: code=%d body=%s", rr.Code, rr.Body.String())
	}

	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`)
	env = decodeMCP(t, rr)
	if env.Error != nil {
		t.Fatalf("tools/list RPC error: %+v", env.Error)
	}
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range list.Tools {
		got[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %s has empty description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("tool %s schema type = %v, want object", tool.Name, tool.InputSchema["type"])
		}
	}
	for _, want := range []string{"list_games", "get_game", "list_plays", "get_play_stats", "list_loans", "collection_stats", "pipeline", "list_venues"} {
		if !got[want] {
			t.Errorf("tools/list missing %s", want)
		}
	}

	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":4,"method":"ping"}`)
	env = decodeMCP(t, rr)
	if env.Error != nil {
		t.Fatalf("ping RPC error: %+v", env.Error)
	}
	if strings.TrimSpace(string(env.Result)) != "{}" {
		t.Errorf("ping result = %s, want {}", env.Result)
	}
}

func TestMCPToolCallsAndScoping(t *testing.T) {
	f := setupMCP(t)

	// Seed a play, a venue, and an open loan through the regular API.
	playResp := f.request(t, http.MethodPost, "/v1/plays", f.write, map[string]any{
		"game_id": f.gameID, "played_at": "2026-02-10", "location": "The Crown",
		"duration_minutes": 60, "quantity": 1, "notes": "first play",
		"players": []map[string]any{{"name": "Alice", "score": "10", "is_winner": true}},
	})
	if playResp.Code != http.StatusCreated {
		t.Fatalf("seed play: %d %s", playResp.Code, playResp.Body.String())
	}
	loanResp := f.request(t, http.MethodPost, "/v1/loans", f.write, map[string]any{
		"game_id": f.gameID, "borrower": "Bob", "lent_at": "2026-01-01", "due_at": "2026-01-10",
	})
	if loanResp.Code != http.StatusCreated {
		t.Fatalf("seed loan: %d %s", loanResp.Code, loanResp.Body.String())
	}

	// Another account with its own game must never leak into MCP results.
	ctx := context.Background()
	other, err := f.handler.Auth.UpsertUser(ctx, "other@example.com", "Other", "", false)
	if err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	res, err := f.db.Exec(`INSERT INTO games(bgg_id,name,sort_name,year_published,min_players,max_players,min_playtime,max_playtime,weight,created_at,updated_at) VALUES(999,'Secret','secret',2020,2,4,30,60,2.0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	secretGameID, _ := res.LastInsertId()
	if _, err := f.db.Exec(`INSERT INTO user_games(user_id,game_id,owned,added_at,updated_at) VALUES(?,?,1,?,?)`, other.ID, secretGameID, now, now); err != nil {
		t.Fatal(err)
	}

	// list_games
	out, isErr, text := f.mcpTool(t, "list_games", map[string]any{})
	if isErr {
		t.Fatalf("list_games error: %s", text)
	}
	if mcpNum(out["count"]) != 1 || mcpNum(out["total"]) != 1 {
		t.Fatalf("list_games count=%v total=%v, want 1/1", out["count"], out["total"])
	}
	games, _ := out["games"].([]any)
	if len(games) != 1 || games[0].(map[string]any)["name"] != "Catan" {
		t.Fatalf("unexpected list_games payload: %+v", out)
	}

	// get_game
	out, isErr, text = f.mcpTool(t, "get_game", map[string]any{"id": f.gameID})
	if isErr {
		t.Fatalf("get_game error: %s", text)
	}
	game, _ := out["game"].(map[string]any)
	if game["name"] != "Catan" {
		t.Errorf("get_game name = %v", game["name"])
	}
	recent, _ := out["recent_plays"].([]any)
	if len(recent) != 1 {
		t.Errorf("expected 1 recent play, got %d", len(recent))
	}
	if _, isErr, text := f.mcpTool(t, "get_game", map[string]any{"id": secretGameID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("game belonging to another user should not be found: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := f.mcpTool(t, "get_game", map[string]any{}); !isErr || !strings.Contains(text, "id is required") {
		t.Errorf("missing id should fail as tool error: isErr=%v text=%q", isErr, text)
	}

	// list_plays
	out, isErr, text = f.mcpTool(t, "list_plays", map[string]any{"year": 2026})
	if isErr {
		t.Fatalf("list_plays error: %s", text)
	}
	if mcpNum(out["count"]) != 1 || mcpNum(out["total"]) != 1 {
		t.Fatalf("list_plays count=%v total=%v, want 1/1", out["count"], out["total"])
	}
	playList, _ := out["plays"].([]any)
	play, _ := playList[0].(map[string]any)
	if play["game_name"] != "Catan" || play["location"] != "The Crown" {
		t.Errorf("unexpected play: %+v", play)
	}

	// get_play_stats
	out, isErr, text = f.mcpTool(t, "get_play_stats", map[string]any{"year": 2026})
	if isErr {
		t.Fatalf("get_play_stats error: %s", text)
	}
	if mcpNum(out["year"]) != 2026 || mcpNum(out["total_plays"]) < 1 {
		t.Errorf("unexpected play stats: %+v", out)
	}
	shelf, _ := out["shelf"].(map[string]any)
	if mcpNum(shelf["owned"]) != 1 {
		t.Errorf("play stats shelf owned = %v, want 1", shelf["owned"])
	}

	// collection_stats
	out, isErr, text = f.mcpTool(t, "collection_stats", map[string]any{})
	if isErr {
		t.Fatalf("collection_stats error: %s", text)
	}
	if mcpNum(out["owned"]) != 1 {
		t.Errorf("collection_stats owned = %v, want 1", out["owned"])
	}

	// pipeline
	out, isErr, text = f.mcpTool(t, "pipeline", map[string]any{"limit": 10})
	if isErr {
		t.Fatalf("pipeline error: %s", text)
	}
	buckets, _ := out["buckets"].([]any)
	if len(buckets) != 5 {
		t.Errorf("pipeline buckets = %d, want 5", len(buckets))
	}

	// list_loans
	out, isErr, text = f.mcpTool(t, "list_loans", map[string]any{})
	if isErr {
		t.Fatalf("list_loans error: %s", text)
	}
	if mcpNum(out["count"]) != 1 {
		t.Fatalf("list_loans count = %v, want 1", out["count"])
	}
	loansList, _ := out["loans"].([]any)
	loan, _ := loansList[0].(map[string]any)
	if loan["borrower"] != "Bob" {
		t.Errorf("loan borrower = %v", loan["borrower"])
	}
	if _, isErr, text := f.mcpTool(t, "list_loans", map[string]any{"status": "bogus"}); !isErr || !strings.Contains(text, "status must be") {
		t.Errorf("invalid loan status should be tool error: isErr=%v text=%q", isErr, text)
	}

	// list_venues
	out, isErr, text = f.mcpTool(t, "list_venues", map[string]any{})
	if isErr {
		t.Fatalf("list_venues error: %s", text)
	}
	if mcpNum(out["count"]) != 1 || mcpNum(out["total"]) != 1 {
		t.Fatalf("list_venues count=%v total=%v, want 1/1", out["count"], out["total"])
	}
	venuesList, _ := out["venues"].([]any)
	venue, _ := venuesList[0].(map[string]any)
	if venue["name"] != "The Crown" || mcpNum(venue["plays"]) != 1 {
		t.Errorf("unexpected venue: %+v", venue)
	}
}

func TestMCPErrorsAndValidation(t *testing.T) {
	f := setupMCP(t)

	for _, tc := range []struct {
		name, body string
		status     int
		code       int
	}{
		{"malformed JSON", `{not-json`, http.StatusBadRequest, -32700},
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`, http.StatusBadRequest, -32600},
		{"invalid version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, http.StatusBadRequest, -32600},
		{"missing method", `{"jsonrpc":"2.0","id":1}`, http.StatusBadRequest, -32600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := f.mcpRequest(t, http.MethodPost, mcpTestToken, tc.body)
			if rr.Code != tc.status {
				t.Fatalf("status = %d, want %d", rr.Code, tc.status)
			}
			env := decodeMCP(t, rr)
			if env.Error == nil || env.Error.Code != tc.code {
				t.Fatalf("error = %+v, want code %d", env.Error, tc.code)
			}
		})
	}

	// Oversized bodies are rejected with 413.
	huge := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"pad":"` + strings.Repeat("x", mcpMaxRequestBody) + `"}}`
	rr := f.mcpRequest(t, http.MethodPost, mcpTestToken, huge)
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: expected 413, got %d", rr.Code)
	}

	// Unknown method -> -32601; unknown tool -> -32602.
	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":5,"method":"does/not/exist"}`)
	if rr.Code != http.StatusOK {
		t.Errorf("unknown method status = %d, want 200", rr.Code)
	}
	if env := decodeMCP(t, rr); env.Error == nil || env.Error.Code != -32601 {
		t.Errorf("unknown method error = %+v, want -32601", env.Error)
	}
	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"nope"}}`)
	if env := decodeMCP(t, rr); env.Error == nil || env.Error.Code != -32602 {
		t.Errorf("unknown tool error = %+v, want -32602", env.Error)
	}
	rr = f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{}}`)
	if env := decodeMCP(t, rr); env.Error == nil || env.Error.Code != -32602 {
		t.Errorf("missing tool name error = %+v, want -32602", env.Error)
	}

	// Invalid argument types are reported as a tool error (HTTP 200, isError).
	_, isErr, text := f.mcpTool(t, "list_games", "not-an-object")
	if !isErr || !strings.Contains(text, "invalid tool arguments") {
		t.Errorf("invalid arguments should be a tool error: isErr=%v text=%q", isErr, text)
	}
}

func TestMCPUserIDPinsPrimaryUser(t *testing.T) {
	f := setupMCP(t)
	ctx := context.Background()
	other, err := f.handler.Auth.UpsertUser(ctx, "pinned@example.com", "Pinned", "", false)
	if err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	res, err := f.db.Exec(`INSERT INTO games(bgg_id,name,sort_name,year_published,min_players,max_players,min_playtime,max_playtime,weight,created_at,updated_at) VALUES(998,'Pinned Game','pinned game',2021,2,4,30,60,2.0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	pinnedGame, _ := res.LastInsertId()
	if _, err := f.db.Exec(`INSERT INTO user_games(user_id,game_id,owned,added_at,updated_at) VALUES(?,?,1,?,?)`, other.ID, pinnedGame, now, now); err != nil {
		t.Fatal(err)
	}

	handler := &MCPHandler{
		DB: f.db, Games: f.handler.Games, Plays: f.handler.Plays,
		Loans: f.handler.Loans, Venues: f.handler.Venues,
		Token: mcpTestToken, UserID: other.ID,
	}
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "list_games", "arguments": map[string]any{}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(string(payload)))
	req.Header.Set("Authorization", "Bearer "+mcpTestToken)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("pinned tool call: %d %s", rr.Code, rr.Body.String())
	}
	env := decodeMCP(t, rr)
	var result struct {
		StructuredContent map[string]any `json:"structuredContent"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatal(err)
	}
	if mcpNum(result.StructuredContent["count"]) != 1 {
		t.Fatalf("pinned user list_games count = %v, want 1", result.StructuredContent["count"])
	}
	games, _ := result.StructuredContent["games"].([]any)
	if len(games) != 1 || games[0].(map[string]any)["name"] != "Pinned Game" {
		t.Fatalf("pinned user saw wrong games: %+v", result.StructuredContent["games"])
	}

	// A configured user that does not exist yields a tool error, not a panic.
	missing := &MCPHandler{
		DB: f.db, Games: f.handler.Games, Plays: f.handler.Plays,
		Loans: f.handler.Loans, Venues: f.handler.Venues,
		Token: mcpTestToken, UserID: "does-not-exist",
	}
	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(string(payload)))
	req.Header.Set("Authorization", "Bearer "+mcpTestToken)
	missing.ServeHTTP(rr, req)
	env = decodeMCP(t, rr)
	var toolErr struct {
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &toolErr); err != nil || !toolErr.IsError {
		t.Fatalf("missing user should be a tool error: %s (err=%v)", rr.Body.String(), err)
	}
}
