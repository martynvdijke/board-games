package api

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"boardgames/internal/collection"
	"boardgames/internal/loans"
	"boardgames/internal/plays"
	"boardgames/internal/venues"
)

const (
	mcpServerName       = "board-games-mcp"
	mcpServerVersion    = "1.0.0"
	mcpDefaultProtocol  = "2025-11-25"
	mcpMaxRequestBody   = 4 << 20
	mcpDefaultListLimit = 100
	mcpMaxListLimit     = 500
)

// mcpSupportedLegacyProtocols lists the MCP revisions this server negotiates
// during initialize. Anything else falls back to the latest supported one.
var mcpSupportedLegacyProtocols = []string{
	"2024-11-05",
	"2025-03-26",
	"2025-06-18",
	"2025-11-25",
}

// MCPHandler serves a read-only Model Context Protocol server over Streamable
// HTTP at /api/mcp. It is authenticated with a static bearer token (MCP_TOKEN)
// and reads the data of the primary user (MCP_USER_ID, or the oldest admin/
// owner account when unset).
type MCPHandler struct {
	DB     *sql.DB
	Games  *collection.Repo
	Plays  *plays.Repo
	Loans  *loans.Repo
	Venues *venues.Repo
	Token  string
	UserID string
}

// newMCPHandler wires the MCP surface to the API handler's dependencies.
func newMCPHandler(h *Handler) *MCPHandler {
	m := &MCPHandler{
		DB:     h.DB,
		Games:  h.Games,
		Plays:  h.Plays,
		Loans:  h.Loans,
		Venues: h.Venues,
	}
	// Prefer the environment directly so tests and long-lived processes always
	// observe the current MCP_TOKEN / MCP_USER_ID values, then fall back to the
	// snapshot loaded into config at startup.
	m.Token = strings.TrimSpace(os.Getenv("MCP_TOKEN"))
	m.UserID = strings.TrimSpace(os.Getenv("MCP_USER_ID"))
	if h.Config != nil {
		if m.Token == "" {
			m.Token = h.Config.MCPToken
		}
		if m.UserID == "" {
			m.UserID = h.Config.MCPUserID
		}
	}
	return m
}

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

var mcpNullID = json.RawMessage("null")

// ServeHTTP is the HTTP entry point for /api/mcp. It implements the JSON-RPC
// 2.0 requests used by MCP Streamable HTTP: POST carries requests and
// notifications; other methods are rejected with 405, as permitted by the spec.
func (m *MCPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		mcpWriteError(w, http.StatusMethodNotAllowed, mcpNullID, -32600, "method not allowed; use POST")
		return
	}

	if !m.authenticated(r) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		mcpWriteError(w, http.StatusUnauthorized, mcpNullID, -32001, "unauthorized")
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, mcpMaxRequestBody+1))
	if err != nil {
		mcpWriteError(w, http.StatusBadRequest, mcpNullID, -32700, "failed to read request body")
		return
	}
	if len(body) > mcpMaxRequestBody {
		mcpWriteError(w, http.StatusRequestEntityTooLarge, mcpNullID, -32600, "request body too large")
		return
	}

	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		mcpWriteError(w, http.StatusBadRequest, mcpNullID, -32600, "JSON-RPC batch requests are not supported")
		return
	}

	var req mcpRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		mcpWriteError(w, http.StatusBadRequest, mcpNullID, -32700, "parse error")
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		id := req.ID
		if len(id) == 0 {
			id = mcpNullID
		}
		mcpWriteError(w, http.StatusBadRequest, id, -32600, "invalid JSON-RPC request")
		return
	}

	w.Header().Set("MCP-Protocol-Version", mcpNegotiateProtocol(req))
	w.Header().Set("Cache-Control", "no-store")

	// JSON-RPC notifications have no id and expect no response body.
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	result, rpcErr := m.dispatch(r.Context(), req)
	if rpcErr != nil {
		mcpWriteResponse(w, http.StatusOK, req.ID, nil, rpcErr)
		return
	}
	mcpWriteResponse(w, http.StatusOK, req.ID, result, nil)
}

func (m *MCPHandler) authenticated(r *http.Request) bool {
	if m.Token == "" {
		return false
	}
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(m.Token)) == 1
}

func mcpWriteError(w http.ResponseWriter, status int, id json.RawMessage, code int, message string) {
	mcpWriteResponse(w, status, id, nil, &mcpRPCError{Code: code, Message: message})
}

func mcpWriteResponse(w http.ResponseWriter, status int, id json.RawMessage, result any, rpcErr *mcpRPCError) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(mcpRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
		Error:   rpcErr,
	})
}

func mcpSupportedProtocol(version string) bool {
	for _, v := range mcpSupportedLegacyProtocols {
		if version == v {
			return true
		}
	}
	return false
}

func mcpNegotiateProtocol(req mcpRPCRequest) string {
	if req.Method == "initialize" && len(req.Params) > 0 {
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) == nil && mcpSupportedProtocol(params.ProtocolVersion) {
			return params.ProtocolVersion
		}
	}
	return mcpDefaultProtocol
}

func (m *MCPHandler) dispatch(ctx context.Context, req mcpRPCRequest) (any, *mcpRPCError) {
	switch req.Method {
	case "initialize":
		version := mcpNegotiateProtocol(req)
		return map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    mcpServerName,
				"version": mcpServerVersion,
			},
			"instructions": "Read-only access to the primary user's board game shelf: collection, games, plays, play statistics, loans, acquisition pipeline, and venues. Use list_games or get_game to inspect the shelf, list_plays and get_play_stats for play history, list_loans for borrowed games, collection_stats for overview figures, pipeline for acquisition states, and list_venues for play locations.",
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": mcpToolDefinitions()}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return nil, &mcpRPCError{Code: -32602, Message: "tools/call requires a tool name"}
		}
		if !mcpToolExists(params.Name) {
			return nil, &mcpRPCError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", params.Name)}
		}
		result, err := m.callTool(ctx, params.Name, params.Arguments)
		if err != nil {
			return mcpToolErrorResult(err.Error()), nil
		}
		return mcpToolResult(result), nil

	case "notifications/initialized", "notifications/cancelled":
		return map[string]any{}, nil

	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return map[string]any{}, nil
		}
		return nil, &mcpRPCError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
}

func mcpToolErrorResult(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

func mcpToolResult(v any) map[string]any {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcpToolErrorResult("failed to encode tool result")
	}
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(b)}},
		"structuredContent": v,
	}
}

func mcpInputSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func mcpLimitSchema() map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     1,
		"maximum":     mcpMaxListLimit,
		"description": "Maximum number of items to return (default 100, max 500).",
	}
}

func mcpToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "list_games",
			"description": "List games on the primary user's shelf with optional search and filters. Returns each game's collection flags, ratings, play counts, and value metrics.",
			"inputSchema": mcpInputSchema(map[string]any{
				"q":            map[string]any{"type": "string", "description": "Full-text search query over game names and catalog text."},
				"status":       map[string]any{"type": "string", "enum": []string{"owned", "wishlist", "want_to_play", "preordered", "for_trade", "favorite", "unplayed"}, "description": "Filter by collection state on the user's shelf."},
				"players":      map[string]any{"type": "integer", "minimum": 1, "description": "Only games that support this player count."},
				"max_playtime": map[string]any{"type": "integer", "minimum": 1, "description": "Only games whose maximum playtime is at most this many minutes."},
				"min_weight":   map[string]any{"type": "number", "description": "Minimum BGG complexity weight."},
				"max_weight":   map[string]any{"type": "number", "description": "Maximum BGG complexity weight."},
				"category":     map[string]any{"type": "string", "description": "Filter by exact category name."},
				"mechanic":     map[string]any{"type": "string", "description": "Filter by exact mechanic name."},
				"sort":         map[string]any{"type": "string", "description": "Sort order key (default name)."},
				"limit":        mcpLimitSchema(),
			}),
		},
		{
			"name":        "get_game",
			"description": "Get full details for one game on the primary user's shelf, including description, categories, mechanics, designers, publishers, location, condition, setup notes, and recent plays.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id": map[string]any{"type": "integer", "minimum": 1, "description": "Game ID from list_games."},
			}, "id"),
		},
		{
			"name":        "list_plays",
			"description": "List recorded play sessions for the primary user, newest first, with optional game and year filters. Includes players and scores.",
			"inputSchema": mcpInputSchema(map[string]any{
				"game_id": map[string]any{"type": "integer", "minimum": 1, "description": "Only plays of this game ID."},
				"year":    map[string]any{"type": "integer", "minimum": 1, "description": "Only plays in this calendar year."},
				"limit":   mcpLimitSchema(),
			}),
		},
		{
			"name":        "get_play_stats",
			"description": "Get play statistics for the primary user for a calendar year (default current year), plus shelf totals: monthly plays, top games, player leaderboard, weight bands, and collection value.",
			"inputSchema": mcpInputSchema(map[string]any{
				"year": map[string]any{"type": "integer", "minimum": 1, "description": "Calendar year (default current year)."},
			}),
		},
		{
			"name":        "list_loans",
			"description": "List game loans for the primary user: open loans by default, returned history, or both. Shows borrower, dates, and derived overdue state.",
			"inputSchema": mcpInputSchema(map[string]any{
				"status": map[string]any{"type": "string", "enum": []string{"open", "closed", "all"}, "description": "Loan state to list (default open)."},
				"limit":  mcpLimitSchema(),
			}),
		},
		{
			"name":        "collection_stats",
			"description": "Get shelf statistics for the primary user: owned/unplayed/wishlist counts, plays, longest-waiting unplayed game, and collection value metrics.",
			"inputSchema": mcpInputSchema(map[string]any{}),
		},
		{
			"name":        "pipeline",
			"description": "Get the acquisition pipeline for the primary user: wishlist, want-to-play, preordered, for-trade, and owned-never-played buckets with counts and games.",
			"inputSchema": mcpInputSchema(map[string]any{
				"limit": mcpLimitSchema(),
			}),
		},
		{
			"name":        "list_venues",
			"description": "List play venues for the primary user with play counts, distinct games, last played date, and decided-play counts, ordered by most played.",
			"inputSchema": mcpInputSchema(map[string]any{
				"limit": mcpLimitSchema(),
			}),
		},
	}
}

func mcpToolExists(name string) bool {
	for _, t := range mcpToolDefinitions() {
		if t["name"] == name {
			return true
		}
	}
	return false
}

func decodeMCPArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %v", err)
	}
	return nil
}

func clampMCPLimit(limit int) int {
	if limit <= 0 {
		return mcpDefaultListLimit
	}
	if limit > mcpMaxListLimit {
		return mcpMaxListLimit
	}
	return limit
}

func (m *MCPHandler) primaryUser(ctx context.Context) (string, error) {
	if m.UserID != "" {
		var exists int
		err := m.DB.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id=?`, m.UserID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("configured MCP_USER_ID %q was not found", m.UserID)
		}
		if err != nil {
			slog.Warn("mcp: resolve primary user", "error", err)
			return "", fmt.Errorf("failed to resolve primary user")
		}
		return m.UserID, nil
	}
	var id string
	err := m.DB.QueryRowContext(ctx, `SELECT id FROM users
		ORDER BY (is_demo != 0) ASC, (role != 'admin') ASC, created_at ASC, id ASC LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("no user available for the MCP server")
	}
	if err != nil {
		slog.Warn("mcp: resolve primary user", "error", err)
		return "", fmt.Errorf("failed to resolve primary user")
	}
	return id, nil
}

func (m *MCPHandler) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	userID, err := m.primaryUser(ctx)
	if err != nil {
		return nil, err
	}
	switch name {
	case "list_games":
		return m.toolListGames(ctx, userID, rawArgs)
	case "get_game":
		return m.toolGetGame(ctx, userID, rawArgs)
	case "list_plays":
		return m.toolListPlays(ctx, userID, rawArgs)
	case "get_play_stats":
		return m.toolGetPlayStats(ctx, userID, rawArgs)
	case "list_loans":
		return m.toolListLoans(ctx, userID, rawArgs)
	case "collection_stats":
		return m.toolCollectionStats(ctx, userID)
	case "pipeline":
		return m.toolPipeline(ctx, userID, rawArgs)
	case "list_venues":
		return m.toolListVenues(ctx, userID, rawArgs)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

type mcpGame struct {
	ID               int64    `json:"id"`
	BGGID            int      `json:"bgg_id"`
	Name             string   `json:"name"`
	Year             int      `json:"year,omitempty"`
	MinPlayers       int      `json:"min_players,omitempty"`
	MaxPlayers       int      `json:"max_players,omitempty"`
	MinPlaytime      int      `json:"min_playtime,omitempty"`
	MaxPlaytime      int      `json:"max_playtime,omitempty"`
	MinAge           int      `json:"min_age,omitempty"`
	Weight           float64  `json:"weight,omitempty"`
	BGGRating        float64  `json:"bgg_rating,omitempty"`
	BGGRank          int      `json:"bgg_rank,omitempty"`
	UserRating       *float64 `json:"user_rating"`
	Owned            bool     `json:"owned"`
	Wishlist         bool     `json:"wishlist"`
	WantToPlay       bool     `json:"want_to_play"`
	Preordered       bool     `json:"preordered"`
	ForTrade         bool     `json:"for_trade"`
	Favorite         bool     `json:"favorite"`
	BGGNumPlays      int      `json:"bgg_num_plays"`
	LocalPlays       int      `json:"local_plays"`
	TotalPlays       int      `json:"total_plays"`
	AddedAt          string   `json:"added_at,omitempty"`
	AcquisitionDate  string   `json:"acquisition_date,omitempty"`
	IsExpansion      bool     `json:"is_expansion"`
	Notes            string   `json:"notes,omitempty"`
	PricePaidCents   *int     `json:"price_paid_cents"`
	CostPerPlayCents *float64 `json:"price_per_play_cents"`
	CostPerHourCents *float64 `json:"price_per_hour_cents"`
}

func toMCPGame(g collection.GameCard) mcpGame {
	return mcpGame{
		ID: g.ID, BGGID: g.BGGID, Name: g.Name, Year: g.Year,
		MinPlayers: g.MinPlayers, MaxPlayers: g.MaxPlayers,
		MinPlaytime: g.MinPlaytime, MaxPlaytime: g.MaxPlaytime, MinAge: g.MinAge,
		Weight: g.Weight, BGGRating: g.BGGRating, BGGRank: g.BGGRank,
		UserRating: g.UserRating,
		Owned:      g.Owned, Wishlist: g.Wishlist, WantToPlay: g.WantToPlay,
		Preordered: g.Preordered, ForTrade: g.ForTrade, Favorite: g.Favorite,
		BGGNumPlays: g.BGGNumPlays, LocalPlays: g.LocalPlays, TotalPlays: g.TotalPlays,
		AddedAt: g.AddedAt, AcquisitionDate: g.AcquisitionDate, IsExpansion: g.IsExpansion,
		Notes: g.Notes, PricePaidCents: g.PricePaid,
		CostPerPlayCents: round2Ptr(g.CostPerPlayPence),
		CostPerHourCents: round2Ptr(g.CostPerHourPence),
	}
}

func toMCPGames(cards []collection.GameCard) []mcpGame {
	out := make([]mcpGame, 0, len(cards))
	for _, g := range cards {
		out = append(out, toMCPGame(g))
	}
	return out
}

// listGames pages through collection.Repo.List (whose page size is capped at
// 96) until limit or total is reached.
func (m *MCPHandler) listGames(ctx context.Context, userID string, f collection.Filters, limit int) ([]mcpGame, int, error) {
	out := make([]mcpGame, 0)
	total := 0
	for len(out) < limit {
		chunk := limit - len(out)
		if chunk > 96 {
			chunk = 96
		}
		f.Page = 1
		f.PerPage = chunk
		f.Offset = len(out)
		games, matched, err := m.Games.List(ctx, userID, f)
		if err != nil {
			return nil, 0, err
		}
		total = matched
		for _, g := range games {
			out = append(out, toMCPGame(g))
		}
		if len(games) < chunk || len(out) >= total {
			break
		}
	}
	return out, total, nil
}

func (m *MCPHandler) toolListGames(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Q           string  `json:"q"`
		Status      string  `json:"status"`
		Players     int     `json:"players"`
		MaxPlaytime int     `json:"max_playtime"`
		MinWeight   float64 `json:"min_weight"`
		MaxWeight   float64 `json:"max_weight"`
		Category    string  `json:"category"`
		Mechanic    string  `json:"mechanic"`
		Sort        string  `json:"sort"`
		Limit       int     `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(args.Status))
	switch status {
	case "", "owned", "wishlist", "want_to_play", "preordered", "for_trade", "favorite", "unplayed":
	default:
		return nil, fmt.Errorf("status must be owned, wishlist, want_to_play, preordered, for_trade, favorite, or unplayed")
	}
	f := collection.Filters{
		Query: strings.TrimSpace(args.Q), Status: status,
		Players: args.Players, MaxPlaytime: args.MaxPlaytime,
		MinWeight: args.MinWeight, MaxWeight: args.MaxWeight,
		Category: strings.TrimSpace(args.Category), Mechanic: strings.TrimSpace(args.Mechanic),
		Sort: strings.TrimSpace(args.Sort),
	}
	limit := clampMCPLimit(args.Limit)
	games, total, err := m.listGames(ctx, userID, f, limit)
	if err != nil {
		slog.Warn("mcp: list_games", "error", err)
		return nil, fmt.Errorf("failed to list games")
	}
	return map[string]any{
		"games": games,
		"count": len(games),
		"total": total,
	}, nil
}

func (m *MCPHandler) toolGetGame(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		ID int64 `json:"id"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	game, err := m.Games.Get(ctx, userID, args.ID)
	if err != nil {
		if errors.Is(err, collection.ErrNotFound) {
			return nil, fmt.Errorf("game %d not found", args.ID)
		}
		slog.Warn("mcp: get_game", "error", err)
		return nil, fmt.Errorf("failed to get game")
	}
	recent := make([]map[string]any, 0, len(game.RecentPlays))
	for _, p := range game.RecentPlays {
		players := make([]map[string]any, 0, len(p.Players))
		for _, pl := range p.Players {
			players = append(players, map[string]any{
				"name": pl.Name, "score": pl.Score, "is_winner": pl.IsWinner,
			})
		}
		recent = append(recent, map[string]any{
			"id": p.ID, "played_at": p.PlayedAt, "location": p.Location,
			"duration_minutes": p.Duration, "quantity": p.Quantity,
			"notes": p.Notes, "origin": p.Origin, "players": players,
		})
	}
	categories := game.Categories
	if categories == nil {
		categories = []string{}
	}
	mechanics := game.Mechanics
	if mechanics == nil {
		mechanics = []string{}
	}
	designers := game.Designers
	if designers == nil {
		designers = []string{}
	}
	publishers := game.Publishers
	if publishers == nil {
		publishers = []string{}
	}
	return map[string]any{
		"game":         toMCPGame(game.GameCard),
		"description":  game.Description,
		"categories":   categories,
		"mechanics":    mechanics,
		"designers":    designers,
		"publishers":   publishers,
		"location":     game.Location,
		"condition":    game.Condition,
		"setup_notes":  game.SetupNotes,
		"notes":        game.Notes,
		"recent_plays": recent,
	}, nil
}

func toMCPPlay(p plays.Play) map[string]any {
	players := make([]map[string]any, 0, len(p.Players))
	for _, pl := range p.Players {
		players = append(players, map[string]any{
			"name": pl.Name, "score": pl.Score, "is_winner": pl.IsWinner, "is_first_play": pl.IsFirst,
		})
	}
	out := map[string]any{
		"id": p.ID, "game_id": p.GameID, "game_name": p.GameName,
		"played_at": p.PlayedAt, "location": p.Location,
		"duration_minutes": p.Duration, "quantity": p.Quantity,
		"notes": p.Notes, "origin": p.Origin, "players": players,
		"created_at": p.CreatedAt, "updated_at": p.UpdatedAt,
	}
	if p.ThumbnailURL != "" {
		out["image_url"] = "/media/bgg/" + fmt.Sprintf("%d", p.BGGID) + ".jpg"
	}
	if p.BGGPlayID != nil {
		out["bgg_play_id"] = *p.BGGPlayID
	}
	return out
}

func (m *MCPHandler) listPlays(ctx context.Context, userID string, opt plays.ListOptions, limit int) ([]map[string]any, int, error) {
	out := make([]map[string]any, 0)
	total := 0
	for len(out) < limit {
		chunk := limit - len(out)
		if chunk > 200 {
			chunk = 200
		}
		opt.Limit = chunk
		opt.Offset = len(out)
		list, matched, err := m.Plays.List(ctx, userID, opt)
		if err != nil {
			return nil, 0, err
		}
		total = matched
		for _, p := range list {
			out = append(out, toMCPPlay(p))
		}
		if len(list) < chunk || len(out) >= total {
			break
		}
	}
	return out, total, nil
}

func (m *MCPHandler) toolListPlays(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		GameID int64 `json:"game_id"`
		Year   int   `json:"year"`
		Limit  int   `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.GameID < 0 {
		return nil, fmt.Errorf("game_id must be a positive integer")
	}
	if args.Year < 0 {
		return nil, fmt.Errorf("year must be a positive integer")
	}
	limit := clampMCPLimit(args.Limit)
	list, total, err := m.listPlays(ctx, userID, plays.ListOptions{GameID: args.GameID, Year: args.Year}, limit)
	if err != nil {
		slog.Warn("mcp: list_plays", "error", err)
		return nil, fmt.Errorf("failed to list plays")
	}
	return map[string]any{
		"plays": list,
		"count": len(list),
		"total": total,
	}, nil
}

func mcpShelfStats(s collection.ShelfStats) map[string]any {
	var longest any
	if s.LongestUnplayed != nil {
		longest = toMCPGame(*s.LongestUnplayed)
	}
	return map[string]any{
		"owned":                      s.Owned,
		"unplayed":                   s.Unplayed,
		"plays_this_year":            s.PlaysThisYear,
		"wishlist":                   s.Wishlist,
		"total_plays":                s.TotalPlays,
		"longest_unplayed":           longest,
		"longest_wait_days":          s.LongestWaitDays,
		"longest_wait_since":         s.LongestWaitSince,
		"total_paid_cents":           s.TotalPaidPence,
		"paid_games":                 s.PaidGames,
		"unplayed_capital_cents":     s.UnplayedCapitalPence,
		"median_cost_per_play_cents": round2Ptr(s.MedianCostPerPlayPence),
	}
}

func (m *MCPHandler) toolCollectionStats(ctx context.Context, userID string) (any, error) {
	shelf, err := m.Games.Stats(ctx, userID)
	if err != nil {
		slog.Warn("mcp: collection_stats", "error", err)
		return nil, fmt.Errorf("failed to compute collection stats")
	}
	return mcpShelfStats(shelf), nil
}

func (m *MCPHandler) toolGetPlayStats(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Year int `json:"year"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.Year < 0 {
		return nil, fmt.Errorf("year must be a positive integer")
	}
	year := args.Year
	if year == 0 {
		year = time.Now().Year()
	}
	stats, err := m.Plays.Stats(ctx, userID, year)
	if err != nil {
		slog.Warn("mcp: get_play_stats", "error", err)
		return nil, fmt.Errorf("failed to compute play stats")
	}
	shelf, err := m.Games.Stats(ctx, userID)
	if err != nil {
		slog.Warn("mcp: get_play_stats shelf", "error", err)
		return nil, fmt.Errorf("failed to compute shelf stats")
	}
	monthly := make([]map[string]any, 0, len(stats.Monthly))
	for _, mc := range stats.Monthly {
		monthly = append(monthly, map[string]any{"month": mc.Month, "label": mc.Label, "count": mc.Count})
	}
	topGames := make([]map[string]any, 0, len(stats.TopGames))
	for _, tg := range stats.TopGames {
		topGames = append(topGames, map[string]any{"name": tg.Name, "count": tg.Count})
	}
	leaderboard := make([]map[string]any, 0, len(stats.Leaderboard))
	for _, le := range stats.Leaderboard {
		leaderboard = append(leaderboard, map[string]any{"name": le.Name, "wins": le.Wins, "plays": le.Plays})
	}
	weightBands := make([]map[string]any, 0, len(stats.WeightBands))
	for _, wb := range stats.WeightBands {
		weightBands = append(weightBands, map[string]any{"label": wb.Label, "count": wb.Count})
	}
	return map[string]any{
		"year":           stats.Year,
		"monthly":        monthly,
		"total_plays":    stats.TotalPlays,
		"total_sessions": stats.TotalSessions,
		"first_plays":    stats.FirstPlays,
		"top_games":      topGames,
		"leaderboard":    leaderboard,
		"weight_bands":   weightBands,
		"shelf":          mcpShelfStats(shelf),
	}, nil
}

func toMCPLoan(l loans.Loan) map[string]any {
	game := map[string]any{
		"id": l.GameID, "bgg_id": l.BGGID, "name": l.GameName,
	}
	if l.ThumbnailURL != "" {
		game["thumbnail_url"] = "/media/bgg/" + fmt.Sprintf("%d", l.BGGID) + ".jpg"
	}
	return map[string]any{
		"id":            l.ID,
		"game":          game,
		"borrower":      l.Borrower,
		"contact":       l.Contact,
		"lent_at":       l.LentAt,
		"due_at":        l.DueAt,
		"returned_at":   l.ReturnedAt,
		"notes":         l.Notes,
		"closed_reason": l.ClosedReason,
		"overdue":       l.Overdue,
		"days_out":      l.DaysOut,
		"days_overdue":  l.DaysOverdue,
		"notified_at":   l.NotifiedAt,
	}
}

func (m *MCPHandler) toolListLoans(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Status string `json:"status"`
		Limit  int    `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(args.Status))
	if status == "" {
		status = "open"
	}
	if status != "open" && status != "closed" && status != "all" {
		return nil, fmt.Errorf("status must be open, closed, or all")
	}
	limit := clampMCPLimit(args.Limit)
	out := make([]map[string]any, 0)
	if status == "open" || status == "all" {
		open, err := m.Loans.Open(ctx, userID)
		if err != nil {
			slog.Warn("mcp: list open loans", "error", err)
			return nil, fmt.Errorf("failed to list loans")
		}
		for _, l := range open {
			out = append(out, toMCPLoan(l))
		}
	}
	if status == "closed" || status == "all" {
		closed, err := m.Loans.Closed(ctx, userID, limit)
		if err != nil {
			slog.Warn("mcp: list closed loans", "error", err)
			return nil, fmt.Errorf("failed to list loans")
		}
		for _, l := range closed {
			out = append(out, toMCPLoan(l))
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return map[string]any{
		"loans": out,
		"count": len(out),
	}, nil
}

func (m *MCPHandler) toolPipeline(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Limit int `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	limit := clampMCPLimit(args.Limit)
	buckets, err := m.Games.Pipeline(ctx, userID, limit, collection.Filters{})
	if err != nil {
		slog.Warn("mcp: pipeline", "error", err)
		return nil, fmt.Errorf("failed to compute pipeline")
	}
	out := make([]map[string]any, 0, len(buckets))
	for _, b := range buckets {
		out = append(out, map[string]any{
			"state": b.State,
			"label": b.Label,
			"count": b.Count,
			"games": toMCPGames(b.Games),
		})
	}
	return map[string]any{"buckets": out}, nil
}

func (m *MCPHandler) toolListVenues(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Limit int `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	limit := clampMCPLimit(args.Limit)
	stats, err := m.Venues.Stats(ctx, userID)
	if err != nil {
		slog.Warn("mcp: list_venues", "error", err)
		return nil, fmt.Errorf("failed to list venues")
	}
	total := len(stats)
	if len(stats) > limit {
		stats = stats[:limit]
	}
	out := make([]map[string]any, 0, len(stats))
	for _, v := range stats {
		out = append(out, map[string]any{
			"id":             v.LocationID,
			"name":           v.Name,
			"plays":          v.Plays,
			"distinct_games": v.DistinctGames,
			"last_played_at": v.LastPlayedAt,
			"wins":           v.Wins,
			"decided_plays":  v.DecidedPlays,
		})
	}
	return map[string]any{
		"venues": out,
		"count":  len(out),
		"total":  total,
	}, nil
}
