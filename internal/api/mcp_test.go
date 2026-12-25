package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"boardgames/internal/bgg"
	fakebgg "boardgames/internal/bgg/fake"
	"boardgames/internal/collection"
	"boardgames/internal/db"
	"boardgames/internal/push"
	"boardgames/internal/yearreview"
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
	t.Setenv("MCP_WRITES", "")
	return setupAPI(t)
}

func setupMCPWrite(t *testing.T) *fixture {
	t.Helper()
	f := setupMCP(t)
	t.Setenv("MCP_WRITES", "enabled")
	return f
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

func mcpToolNames(t *testing.T, f *fixture) map[string]bool {
	t.Helper()
	rr := f.mcpRequest(t, http.MethodPost, mcpTestToken, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("tools/list: %d %s", rr.Code, rr.Body.String())
	}
	env := decodeMCP(t, rr)
	if env.Error != nil {
		t.Fatalf("tools/list RPC error: %+v", env.Error)
	}
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, tool := range list.Tools {
		out[tool.Name] = true
	}
	return out
}

func mcpToolRPCError(t *testing.T, f *fixture, name string, args any) (bool, string) {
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
		return true, env.Error.Message
	}
	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent map[string]any `json:"structuredContent"`
		IsError           bool           `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatal(err)
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	return result.IsError, text
}

func TestMCPWritesGate(t *testing.T) {
	f := setupMCP(t) // MCP_WRITES explicitly empty
	readTools := []string{"list_games", "get_game", "list_plays", "get_play_stats", "list_loans", "collection_stats", "pipeline", "list_venues"}
	writeTools := []string{
		"update_collection", "create_play", "update_play", "delete_play",
		"lend_game", "return_loan", "remove_player", "start_sync",
		"create_year_share", "revoke_year_share", "set_privacy",
		"register_push_device", "unregister_push_device",
	}

	off := mcpToolNames(t, f)
	for _, name := range readTools {
		if !off[name] {
			t.Errorf("gate off: missing read tool %s", name)
		}
	}
	for _, name := range writeTools {
		if off[name] {
			t.Errorf("gate off: write tool %s should be hidden", name)
		}
	}

	// Calling a hidden write tool is an unknown-tool RPC error.
	isErr, text := mcpToolRPCError(t, f, "update_collection", map[string]any{"id": f.gameID, "favorite": true})
	if !isErr || !strings.Contains(text, "unknown tool") {
		t.Errorf("gate off write call: isErr=%v text=%q", isErr, text)
	}
	var favorite int
	if err := f.db.QueryRow(`SELECT favorite FROM user_games WHERE user_id=? AND game_id=?`, f.user.ID, f.gameID).Scan(&favorite); err != nil {
		t.Fatal(err)
	}
	if favorite != 0 {
		t.Errorf("gate off: collection row was modified")
	}

	// Truthy spellings turn the gate on; falsey/unknown spellings keep it off.
	for _, v := range []string{"1", "true", "TRUE", "yes", "enabled", " Enabled "} {
		t.Setenv("MCP_WRITES", v)
		if !setupMCPHandlerForGate(t, f).writesEnabled() {
			t.Errorf("MCP_WRITES=%q should enable writes", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "random"} {
		t.Setenv("MCP_WRITES", v)
		if setupMCPHandlerForGate(t, f).writesEnabled() {
			t.Errorf("MCP_WRITES=%q should keep writes disabled", v)
		}
	}

	t.Setenv("MCP_WRITES", "enabled")
	on := mcpToolNames(t, f)
	for _, name := range append(readTools, writeTools...) {
		if !on[name] {
			t.Errorf("gate on: missing tool %s", name)
		}
	}

	// Writes still require the static bearer token; cookies do not authenticate.
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"set_privacy","arguments":{"analytics_opt_out":true}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "session=whatever; csrf=whatever")
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("cookie-only write call: got %d, want 401", rr.Code)
	}
}

func setupMCPHandlerForGate(t *testing.T, f *fixture) *MCPHandler {
	t.Helper()
	return newMCPHandler(f.handler)
}

func TestMCPUpdateCollection(t *testing.T) {
	f := setupMCPWrite(t)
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
	secretGame, _ := res.LastInsertId()
	if _, err := f.db.Exec(`INSERT INTO user_games(user_id,game_id,owned,added_at,updated_at) VALUES(?,?,1,?,?)`, other.ID, secretGame, now, now); err != nil {
		t.Fatal(err)
	}

	out, isErr, text := f.mcpTool(t, "update_collection", map[string]any{
		"id": f.gameID, "favorite": true, "want_to_play": true, "rating": 8.5,
		"notes": "shelf note", "setup_notes": "setup guide",
		"acquisition_date": "2025-02-03", "price_paid_cents": 2499,
		"location": "Shelf A", "condition": "Good", "owned": true,
	})
	if isErr {
		t.Fatalf("update_collection: %s", text)
	}
	game, _ := out["game"].(map[string]any)
	if game["favorite"] != true || game["want_to_play"] != true || game["user_rating"] != 8.5 {
		t.Errorf("unexpected updated game payload: %+v", game)
	}
	var favorite, want, price int
	var rating float64
	var notes, setup, acquired, location, condition string
	if err := f.db.QueryRow(`SELECT favorite,want_to_play,user_rating,notes,setup_notes,acquisition_date,price_paid,location,condition FROM user_games WHERE user_id=? AND game_id=?`, f.user.ID, f.gameID).
		Scan(&favorite, &want, &rating, &notes, &setup, &acquired, &price, &location, &condition); err != nil {
		t.Fatal(err)
	}
	if favorite != 1 || want != 1 || rating != 8.5 || notes != "shelf note" || setup != "setup guide" || acquired != "2025-02-03" || price != 2499 || location != "Shelf A" || condition != "Good" {
		t.Errorf("persisted values wrong: %d %d %v %q %q %q %d %q %q", favorite, want, rating, notes, setup, acquired, price, location, condition)
	}

	// Clear rating and price.
	if _, isErr, text := f.mcpTool(t, "update_collection", map[string]any{"id": f.gameID, "clear_rating": true, "clear_price": true}); isErr {
		t.Fatalf("clear fields: %s", text)
	}
	var ratingVal, priceVal *int
	if err := f.db.QueryRow(`SELECT user_rating,price_paid FROM user_games WHERE user_id=? AND game_id=?`, f.user.ID, f.gameID).Scan(&ratingVal, &priceVal); err != nil {
		t.Fatal(err)
	}
	if ratingVal != nil || priceVal != nil {
		t.Errorf("expected cleared rating/price, got %v/%v", ratingVal, priceVal)
	}

	// Validation: bad rating, unknown field, conflicting clear, negative price,
	// bad date, missing id, nonexistent row.
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"bad rating step", map[string]any{"id": f.gameID, "rating": 8.3}, "half-point"},
		{"rating range", map[string]any{"id": f.gameID, "rating": 11}, "between 1 and 10"},
		{"set and clear rating", map[string]any{"id": f.gameID, "rating": 5, "clear_rating": true}, "cannot set and clear"},
		{"negative price", map[string]any{"id": f.gameID, "price_paid_cents": -1}, "price cannot be negative"},
		{"bad date", map[string]any{"id": f.gameID, "acquisition_date": "03/02/2025"}, "acquisition date"},
		{"bad setup length", map[string]any{"id": f.gameID, "setup_notes": strings.Repeat("x", 5001)}, "5000"},
		{"unknown field", map[string]any{"id": f.gameID, "bogus": true}, "unknown field"},
		{"wrong type", map[string]any{"id": f.gameID, "owned": "yes"}, "invalid tool arguments"},
		{"missing id", map[string]any{"favorite": true}, "id is required"},
		{"nonexistent", map[string]any{"id": 987654, "favorite": true}, "not found"},
		{"other user's game", map[string]any{"id": secretGame, "favorite": true}, "not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, isErr, text := f.mcpTool(t, "update_collection", tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}
	// Cross-user row must be untouched.
	var secretFavorite int
	if err := f.db.QueryRow(`SELECT favorite FROM user_games WHERE user_id=? AND game_id=?`, other.ID, secretGame).Scan(&secretFavorite); err != nil {
		t.Fatal(err)
	}
	if secretFavorite != 0 {
		t.Error("another user's collection row was modified")
	}
}

func TestMCPPlayWriteTools(t *testing.T) {
	f := setupMCPWrite(t)
	ctx := context.Background()
	other, err := f.handler.Auth.UpsertUser(ctx, "other@example.com", "Other", "", false)
	if err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	res, err := f.db.Exec(`INSERT INTO games(bgg_id,name,sort_name,year_published,min_players,max_players,min_playtime,max_playtime,weight,created_at,updated_at) VALUES(997,'Other Game','other game',2020,2,4,30,60,2.0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	otherGame, _ := res.LastInsertId()
	if _, err := f.db.Exec(`INSERT INTO user_games(user_id,game_id,owned,added_at,updated_at) VALUES(?,?,1,?,?)`, other.ID, otherGame, now, now); err != nil {
		t.Fatal(err)
	}

	// Create a local play with client_play_id idempotency.
	args := map[string]any{
		"game_id": f.gameID, "played_at": "2026-02-10", "location": "The Crown",
		"duration_minutes": 90, "quantity": 2, "notes": "first play",
		"players": []map[string]any{
			{"name": "Alice", "score": "10", "is_winner": true},
			{"name": "Bob", "score": "8"},
		},
		"client_play_id": "idem-1",
	}
	out, isErr, text := f.mcpTool(t, "create_play", args)
	if isErr {
		t.Fatalf("create_play: %s", text)
	}
	play, _ := out["play"].(map[string]any)
	playID, _ := play["id"].(string)
	if playID == "" || play["origin"] != "local" || mcpNum(play["quantity"]) != 2 || mcpNum(play["duration_minutes"]) != 90 {
		t.Fatalf("unexpected play: %+v", play)
	}
	players, _ := play["players"].([]any)
	if len(players) != 2 {
		t.Fatalf("players = %d, want 2", len(players))
	}
	out2, isErr, text := f.mcpTool(t, "create_play", args)
	if isErr {
		t.Fatalf("repeat create_play: %s", text)
	}
	play2, _ := out2["play"].(map[string]any)
	if play2["id"] != playID {
		t.Errorf("idempotent create returned different id: %v vs %v", play2["id"], playID)
	}
	var count int
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM plays WHERE user_id=?`, f.user.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("plays count = %d, want 1", count)
	}

	// Validation and cross-user denial for create_play.
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing game", map[string]any{"played_at": "2026-02-10"}, "game_id is required"},
		{"missing date", map[string]any{"game_id": f.gameID}, "played_at is required"},
		{"bad date", map[string]any{"game_id": f.gameID, "played_at": "10/02/2026"}, "YYYY-MM-DD"},
		{"future", map[string]any{"game_id": f.gameID, "played_at": time.Now().AddDate(0, 0, 2).Format("2006-01-02")}, "future"},
		{"negative duration", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "duration_minutes": -1}, "duration_minutes"},
		{"too long duration", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "duration_minutes": 1441}, "duration_minutes"},
		{"zero quantity", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "quantity": 0}, "quantity"},
		{"too many quantity", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "quantity": 51}, "quantity"},
		{"too many players", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "players": make([]map[string]any, 21)}, "20 players"},
		{"empty player name", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "players": []map[string]any{{"name": " "}}}, "player"},
		{"unknown field", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "bogus": 1}, "unknown field"},
		{"unknown player field", map[string]any{"game_id": f.gameID, "played_at": "2026-02-10", "players": []map[string]any{{"name": "A", "bogus": true}}}, "unknown field"},
		{"other user's game", map[string]any{"game_id": otherGame, "played_at": "2026-02-10"}, "not on your shelf"},
	} {
		t.Run("create/"+tc.name, func(t *testing.T) {
			if _, isErr, text := f.mcpTool(t, "create_play", tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}
	if err := f.db.QueryRow(`SELECT COUNT(*) FROM plays WHERE user_id=?`, f.user.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("failed creates changed play count to %d", count)
	}

	// Update the local play.
	out, isErr, text = f.mcpTool(t, "update_play", map[string]any{
		"id": playID, "notes": "updated", "duration_minutes": 45, "quantity": 1,
		"players": []map[string]any{{"name": "Carol", "is_winner": true}},
	})
	if isErr {
		t.Fatalf("update_play: %s", text)
	}
	updated, _ := out["play"].(map[string]any)
	if updated["notes"] != "updated" || mcpNum(updated["duration_minutes"]) != 45 || mcpNum(updated["quantity"]) != 1 {
		t.Errorf("unexpected updated play: %+v", updated)
	}
	players, _ = updated["players"].([]any)
	if len(players) != 1 || players[0].(map[string]any)["name"] != "Carol" {
		t.Errorf("players not replaced: %+v", updated["players"])
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing id", map[string]any{"notes": "x"}, "id is required"},
		{"unknown field", map[string]any{"id": playID, "bogus": true}, "unknown field"},
		{"zero quantity", map[string]any{"id": playID, "quantity": 0}, "quantity"},
		{"bad duration", map[string]any{"id": playID, "duration_minutes": 2000}, "duration_minutes"},
		{"future date", map[string]any{"id": playID, "played_at": time.Now().AddDate(0, 0, 2).Format("2006-01-02")}, "future"},
		{"unknown play", map[string]any{"id": "missing-play"}, "not found"},
	} {
		t.Run("update/"+tc.name, func(t *testing.T) {
			if _, isErr, text := f.mcpTool(t, "update_play", tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}

	// Another user's play cannot be updated or deleted.
	otherPlayID := "other-local-play"
	if _, err := f.db.Exec(`INSERT INTO plays(id,user_id,game_id,played_at,location,quantity,notes,origin,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		otherPlayID, other.ID, otherGame, "2026-02-11", "", 1, "theirs", "local", now, now); err != nil {
		t.Fatal(err)
	}
	if _, isErr, text := f.mcpTool(t, "update_play", map[string]any{"id": otherPlayID, "notes": "hacked"}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("cross-user update: isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := f.mcpTool(t, "delete_play", map[string]any{"id": otherPlayID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("cross-user delete: isErr=%v text=%q", isErr, text)
	}
	var otherNotes string
	if err := f.db.QueryRow(`SELECT notes FROM plays WHERE id=?`, otherPlayID).Scan(&otherNotes); err != nil || otherNotes != "theirs" {
		t.Errorf("other user's play changed: %q err=%v", otherNotes, err)
	}

	// Imported BGG plays are immutable.
	bggPlayID := "bgg-imported-play"
	if _, err := f.db.Exec(`INSERT INTO plays(id,user_id,game_id,played_at,location,quantity,notes,origin,bgg_play_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		bggPlayID, f.user.ID, f.gameID, "2026-02-12", "", 1, "imported", "bgg", int64(12345), now, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"update_play", map[string]any{"id": bggPlayID, "notes": "nope"}},
		{"delete_play", map[string]any{"id": bggPlayID}},
	} {
		if _, isErr, text := f.mcpTool(t, tc.tool, tc.args); !isErr || !strings.Contains(text, "BoardGameGeek") {
			t.Errorf("BGG play %s: isErr=%v text=%q", tc.tool, isErr, text)
		}
	}
	var bggNotes string
	if err := f.db.QueryRow(`SELECT notes FROM plays WHERE id=?`, bggPlayID).Scan(&bggNotes); err != nil || bggNotes != "imported" {
		t.Errorf("BGG play was modified: %q err=%v", bggNotes, err)
	}

	// Delete the local play; a second delete reports not found.
	if out, isErr, text := f.mcpTool(t, "delete_play", map[string]any{"id": playID}); isErr || out["deleted"] != true {
		t.Errorf("delete_play: isErr=%v out=%+v text=%q", isErr, out, text)
	}
	if _, isErr, text := f.mcpTool(t, "delete_play", map[string]any{"id": playID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("second delete: isErr=%v text=%q", isErr, text)
	}
}

func TestMCPLoanAndPlayerWriteTools(t *testing.T) {
	f := setupMCPWrite(t)
	ctx := context.Background()
	other, err := f.handler.Auth.UpsertUser(ctx, "other@example.com", "Other", "", false)
	if err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	res, err := f.db.Exec(`INSERT INTO games(bgg_id,name,sort_name,year_published,min_players,max_players,min_playtime,max_playtime,weight,created_at,updated_at) VALUES(996,'Other Owned','other owned',2020,2,4,30,60,2.0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	otherGame, _ := res.LastInsertId()
	if _, err := f.db.Exec(`INSERT INTO user_games(user_id,game_id,owned,added_at,updated_at) VALUES(?,?,1,?,?)`, other.ID, otherGame, now, now); err != nil {
		t.Fatal(err)
	}
	// A want-to-play (not owned) row for the primary user.
	res, err = f.db.Exec(`INSERT INTO games(bgg_id,name,sort_name,year_published,min_players,max_players,min_playtime,max_playtime,weight,created_at,updated_at) VALUES(995,'Wish Game','wish game',2020,2,4,30,60,2.0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	wishGame, _ := res.LastInsertId()
	if _, err := f.db.Exec(`INSERT INTO user_games(user_id,game_id,owned,want_to_play,added_at,updated_at) VALUES(?,?,0,1,?,?)`, f.user.ID, wishGame, now, now); err != nil {
		t.Fatal(err)
	}

	out, isErr, text := f.mcpTool(t, "lend_game", map[string]any{
		"game_id": f.gameID, "borrower": "Bob", "contact": "bob@example.com",
		"lent_at": "2026-01-01", "due_at": "2026-01-10", "notes": "careful",
	})
	if isErr {
		t.Fatalf("lend_game: %s", text)
	}
	loan, _ := out["loan"].(map[string]any)
	loanID := int64(mcpNum(loan["id"]))
	if loanID <= 0 || loan["borrower"] != "Bob" || loan["overdue"] != true {
		t.Fatalf("unexpected loan: %+v", loan)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing game", map[string]any{"borrower": "Bob"}, "game_id is required"},
		{"empty borrower", map[string]any{"game_id": f.gameID, "borrower": " "}, "borrower"},
		{"bad date", map[string]any{"game_id": f.gameID, "borrower": "Bob", "lent_at": "01/01/2026"}, "lend date"},
		{"due before lent", map[string]any{"game_id": f.gameID, "borrower": "Bob", "lent_at": "2026-01-10", "due_at": "2026-01-01"}, "due date"},
		{"already open", map[string]any{"game_id": f.gameID, "borrower": "Bob"}, "open loan"},
		{"not owned", map[string]any{"game_id": wishGame, "borrower": "Bob"}, "owned shelf"},
		{"other user's game", map[string]any{"game_id": otherGame, "borrower": "Bob"}, "owned shelf"},
		{"unknown field", map[string]any{"game_id": f.gameID, "borrower": "Bob", "bogus": 1}, "unknown field"},
	} {
		t.Run("lend/"+tc.name, func(t *testing.T) {
			if _, isErr, text := f.mcpTool(t, "lend_game", tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}

	// Another user's loan cannot be returned through the primary user's MCP.
	res, err = f.db.Exec(`INSERT INTO loans(user_id,game_id,borrower,contact,lent_at,due_at,returned_at,notes,closed_reason,notified_at,created_at,updated_at) VALUES(?,?,?,?,?,?,'',?,'','',?,?)`,
		other.ID, otherGame, "Other Borrower", "", "2026-01-02", "", "", now, now)
	if err != nil {
		t.Fatal(err)
	}
	otherLoan, _ := res.LastInsertId()
	if _, isErr, text := f.mcpTool(t, "return_loan", map[string]any{"id": otherLoan}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("cross-user return_loan: isErr=%v text=%q", isErr, text)
	}
	var otherReturned string
	if err := f.db.QueryRow(`SELECT returned_at FROM loans WHERE id=?`, otherLoan).Scan(&otherReturned); err != nil || otherReturned != "" {
		t.Errorf("other user's loan was returned: %q err=%v", otherReturned, err)
	}
	if _, isErr, text := f.mcpTool(t, "return_loan", map[string]any{"id": loanID, "returned_at": "03/01/2026"}); !isErr || !strings.Contains(text, "return date") {
		t.Errorf("bad returned_at: isErr=%v text=%q", isErr, text)
	}
	out, isErr, text = f.mcpTool(t, "return_loan", map[string]any{"id": loanID, "returned_at": "2026-01-15"})
	if isErr {
		t.Fatalf("return_loan: %s", text)
	}
	returned, _ := out["loan"].(map[string]any)
	if returned["returned_at"] != "2026-01-15" || returned["closed_reason"] != "returned" {
		t.Errorf("unexpected returned loan: %+v", returned)
	}
	if _, isErr, text := f.mcpTool(t, "return_loan", map[string]any{"id": loanID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("return already closed: isErr=%v text=%q", isErr, text)
	}

	// remove_player is limited to the primary user's plays even though that
	// user is an administrator.
	seedPlayer := func(userID string, gameID int64, playID, name string) {
		t.Helper()
		if _, err := f.db.Exec(`INSERT INTO plays(id,user_id,game_id,played_at,location,quantity,notes,origin,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			playID, userID, gameID, "2026-02-01", "", 1, "", "local", now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.Exec(`INSERT INTO play_players(play_id,position,name,score,is_winner,is_first_play) VALUES(?,?,?,?,0,0)`, playID, 0, name, ""); err != nil {
			t.Fatal(err)
		}
	}
	seedPlayer(f.user.ID, f.gameID, "play-own-1", "Alice")
	seedPlayer(other.ID, otherGame, "play-other-1", "Alice")
	out, isErr, text = f.mcpTool(t, "remove_player", map[string]any{"name": "Alice"})
	if isErr {
		t.Fatalf("remove_player: %s", text)
	}
	if mcpNum(out["changed"]) != 1 || out["name"] != "Alice" || out["mode"] != "remove" {
		t.Errorf("unexpected remove_player result: %+v", out)
	}
	var ownLeft, otherLeft int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM play_players WHERE play_id='play-own-1' AND name='Alice'`).Scan(&ownLeft)
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM play_players WHERE play_id='play-other-1' AND name='Alice'`).Scan(&otherLeft)
	if ownLeft != 0 || otherLeft != 1 {
		t.Errorf("remove_player scope wrong: own=%d other=%d", ownLeft, otherLeft)
	}
	seedPlayer(f.user.ID, f.gameID, "play-own-2", "Dana")
	out, isErr, text = f.mcpTool(t, "remove_player", map[string]any{"name": "Dana", "mode": "anonymise"})
	if isErr {
		t.Fatalf("anonymise: %s", text)
	}
	if mcpNum(out["changed"]) != 1 || out["mode"] != "anonymise" {
		t.Errorf("unexpected anonymise result: %+v", out)
	}
	var renamed string
	if err := f.db.QueryRow(`SELECT name FROM play_players WHERE play_id='play-own-2'`).Scan(&renamed); err != nil || renamed != "Removed player" {
		t.Errorf("anonymise left name %q err=%v", renamed, err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing name", map[string]any{}, "name is required"},
		{"bad mode", map[string]any{"name": "Dana", "mode": "delete"}, "mode must be"},
		{"unknown field", map[string]any{"name": "Dana", "bogus": true}, "unknown field"},
	} {
		t.Run("remove_player/"+tc.name, func(t *testing.T) {
			if _, isErr, text := f.mcpTool(t, "remove_player", tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}
}

func TestMCPOptionalWriteTools(t *testing.T) {
	f := setupMCPWrite(t)
	ctx := context.Background()
	other, err := f.handler.Auth.UpsertUser(ctx, "other@example.com", "Other", "", false)
	if err != nil {
		t.Fatal(err)
	}
	now := db.Now()
	year := time.Now().UTC().Year()
	if _, err := f.db.Exec(`INSERT INTO plays(id,user_id,game_id,played_at,location,quantity,notes,origin,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		"year-play", f.user.ID, f.gameID, time.Now().UTC().Format("2006-01-02"), "", 1, "", "local", now, now); err != nil {
		t.Fatal(err)
	}

	// set_privacy
	out, isErr, text := f.mcpTool(t, "set_privacy", map[string]any{"analytics_opt_out": true})
	if isErr || out["analytics_opt_out"] != true {
		t.Fatalf("set_privacy: isErr=%v out=%+v text=%q", isErr, out, text)
	}
	settings, err := f.handler.Auth.Settings(ctx, f.user.ID)
	if err != nil || !settings.AnalyticsOptOut {
		t.Errorf("analytics opt-out not persisted: %+v err=%v", settings, err)
	}
	if _, isErr, text := f.mcpTool(t, "set_privacy", map[string]any{"analytics_opt_out": false}); isErr {
		t.Errorf("set_privacy false: %s", text)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing", map[string]any{}, "analytics_opt_out is required"},
		{"unknown field", map[string]any{"analytics_opt_out": true, "bogus": 1}, "unknown field"},
	} {
		t.Run("privacy/"+tc.name, func(t *testing.T) {
			if _, isErr, text := f.mcpTool(t, "set_privacy", tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}

	// create_year_share / revoke_year_share
	out, isErr, text = f.mcpTool(t, "create_year_share", map[string]any{"year": year, "include_players": true})
	if isErr {
		t.Fatalf("create_year_share: %s", text)
	}
	share, _ := out["share"].(map[string]any)
	shareID := int64(mcpNum(share["id"]))
	token, _ := share["token"].(string)
	if shareID <= 0 || len(token) < 10 || share["include_players"] != true {
		t.Fatalf("unexpected share: %+v", share)
	}
	if url, _ := share["url"].(string); !strings.HasSuffix(url, "/s/"+token) {
		t.Errorf("share url %q does not end in /s/%s", url, token)
	}
	var storedToken string
	if err := f.db.QueryRow(`SELECT token FROM year_review_shares WHERE id=? AND user_id=?`, shareID, f.user.ID).Scan(&storedToken); err != nil || storedToken != token {
		t.Errorf("share not persisted: %q err=%v", storedToken, err)
	}
	// Another user's share cannot be revoked.
	otherShare, err := yearreview.NewStore(f.db).Create(ctx, other.ID, year, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, isErr, text := f.mcpTool(t, "revoke_year_share", map[string]any{"id": otherShare.ID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("cross-user revoke: isErr=%v text=%q", isErr, text)
	}
	var otherRevoked string
	if err := f.db.QueryRow(`SELECT revoked_at FROM year_review_shares WHERE id=?`, otherShare.ID).Scan(&otherRevoked); err != nil || otherRevoked != "" {
		t.Errorf("other user's share was revoked: %q err=%v", otherRevoked, err)
	}
	if out, isErr, text := f.mcpTool(t, "revoke_year_share", map[string]any{"id": shareID}); isErr || out["revoked"] != true {
		t.Errorf("revoke_year_share: isErr=%v out=%+v text=%q", isErr, out, text)
	}
	var revokedAt string
	if err := f.db.QueryRow(`SELECT revoked_at FROM year_review_shares WHERE id=?`, shareID).Scan(&revokedAt); err != nil || revokedAt == "" {
		t.Errorf("share not revoked: %q err=%v", revokedAt, err)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing year", map[string]any{}, "year is required"},
		{"future year", map[string]any{"year": year + 1}, "no recap"},
		{"revoke missing id", map[string]any{}, "id is required"},
		{"revoke unknown", map[string]any{"id": 999999}, "not found"},
		{"unknown field", map[string]any{"year": year, "bogus": true}, "unknown field"},
	} {
		t.Run("year_share/"+tc.name, func(t *testing.T) {
			tool := "create_year_share"
			if strings.HasPrefix(tc.name, "revoke") {
				tool = "revoke_year_share"
			}
			if _, isErr, text := f.mcpTool(t, tool, tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}

	// register_push_device / unregister_push_device
	const ownToken = "fcm-token-primary-secret"
	out, isErr, text = f.mcpTool(t, "register_push_device", map[string]any{
		"token": ownToken, "device_name": "Pixel", "app_version": "2.0",
	})
	if isErr {
		t.Fatalf("register_push_device: %s", text)
	}
	device, _ := out["device"].(map[string]any)
	if device["platform"] != "android" || device["device_name"] != "Pixel" || mcpNum(device["id"]) <= 0 {
		t.Errorf("unexpected device: %+v", device)
	}
	if strings.Contains(text, ownToken) {
		t.Errorf("register_push_device leaked token: %s", text)
	}
	var deviceUser string
	if err := f.db.QueryRow(`SELECT user_id FROM push_devices WHERE token=?`, ownToken).Scan(&deviceUser); err != nil || deviceUser != f.user.ID {
		t.Errorf("push device user = %q err=%v", deviceUser, err)
	}

	// A token owned by another user is not deleted by this MCP identity.
	if _, err := f.handler.Push.UpsertDevice(ctx, other.ID, push.Device{Token: "other-token"}); err != nil {
		t.Fatal(err)
	}
	if out, isErr, text := f.mcpTool(t, "unregister_push_device", map[string]any{"token": "other-token"}); isErr || out["removed"] != true {
		t.Errorf("unregister other token: isErr=%v out=%+v text=%q", isErr, out, text)
	}
	var stillThere int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM push_devices WHERE token='other-token'`).Scan(&stillThere)
	if stillThere != 1 {
		t.Errorf("another user's push token was removed")
	}
	if out, isErr, text := f.mcpTool(t, "unregister_push_device", map[string]any{"token": ownToken}); isErr || out["removed"] != true {
		t.Errorf("unregister own token: isErr=%v out=%+v text=%q", isErr, out, text)
	}
	var gone int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM push_devices WHERE token=?`, ownToken).Scan(&gone)
	if gone != 0 {
		t.Errorf("own push token not removed")
	}
	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"register missing token", "register_push_device", map[string]any{}, "token is required"},
		{"register bad platform", "register_push_device", map[string]any{"token": "x", "platform": "ios"}, "platform must be android"},
		{"register unknown field", "register_push_device", map[string]any{"token": "x", "bogus": true}, "unknown field"},
		{"unregister missing token", "unregister_push_device", map[string]any{}, "token is required"},
	} {
		t.Run("push/"+tc.name, func(t *testing.T) {
			if _, isErr, text := f.mcpTool(t, tc.tool, tc.args); !isErr || !strings.Contains(text, tc.want) {
				t.Errorf("isErr=%v text=%q, want %q", isErr, text, tc.want)
			}
		})
	}
}

func TestMCPStartSync(t *testing.T) {
	f := setupMCPWrite(t)
	server := httptest.NewServer(fakebgg.Handler())
	t.Cleanup(server.Close)
	f.handler.Sync = collection.NewSyncService(
		f.db,
		bgg.NewClient(server.URL+"/xmlapi2", "TheShelfTest/1.0 (test@example.com)", 100),
		f.handler.Games, f.handler.Plays, f.handler.Config,
	)

	// Without a BGG username the tool reports a clear error.
	if _, isErr, text := f.mcpTool(t, "start_sync", map[string]any{}); !isErr || !strings.Contains(text, "BoardGameGeek username") {
		t.Errorf("start_sync without username: isErr=%v text=%q", isErr, text)
	}

	now := db.Now()
	if _, err := f.db.Exec(`UPDATE user_settings SET bgg_username='alexplays', bgg_username_verified_at=? WHERE user_id=?`, now, f.user.ID); err != nil {
		t.Fatal(err)
	}
	out, isErr, text := f.mcpTool(t, "start_sync", map[string]any{})
	if isErr {
		t.Fatalf("start_sync: %s", text)
	}
	run, _ := out["run"].(map[string]any)
	runID, _ := run["id"].(string)
	if runID == "" || run["status"] != "running" || run["trigger"] != "api" {
		t.Fatalf("unexpected sync run: %+v", run)
	}
	// The sync belongs to the primary user.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var status string
		if err := f.db.QueryRow(`SELECT status FROM sync_runs WHERE id=? AND user_id=?`, runID, f.user.ID).Scan(&status); err != nil {
			t.Fatalf("sync run not recorded for primary user: %v", err)
		}
		if status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sync did not finish")
		}
		time.Sleep(25 * time.Millisecond)
	}
}
