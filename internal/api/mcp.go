package api

import (
	"bytes"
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

	"boardgames/internal/account"
	"boardgames/internal/auth"
	"boardgames/internal/collection"
	"boardgames/internal/config"
	"boardgames/internal/loans"
	"boardgames/internal/plays"
	"boardgames/internal/push"
	"boardgames/internal/venues"
	"boardgames/internal/yearreview"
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

// MCPHandler serves a Model Context Protocol server over Streamable HTTP at
// /api/mcp. It is authenticated with a static bearer token (MCP_TOKEN) and
// reads (and, when MCP_WRITES is enabled, writes) the data of the primary user
// (MCP_USER_ID, or the oldest admin/owner account when unset).
type MCPHandler struct {
	DB         *sql.DB
	Games      *collection.Repo
	Plays      *plays.Repo
	Loans      *loans.Repo
	Venues     *venues.Repo
	Sync       *collection.SyncService
	Account    *account.Service
	Push       *push.Store
	YearReview *yearreview.Store
	Auth       *auth.Manager
	Config     *config.Config
	Token      string
	UserID     string
	// Writes is the startup snapshot of MCP_WRITES. The live environment is
	// consulted first so tests and long-lived processes stay consistent.
	Writes bool
}

// newMCPHandler wires the MCP surface to the API handler's dependencies.
func newMCPHandler(h *Handler) *MCPHandler {
	m := &MCPHandler{
		DB:         h.DB,
		Games:      h.Games,
		Plays:      h.Plays,
		Loans:      h.Loans,
		Venues:     h.Venues,
		Sync:       h.Sync,
		Account:    h.Account,
		Push:       h.Push,
		YearReview: yearreview.NewStore(h.DB),
		Auth:       h.Auth,
		Config:     h.Config,
	}
	// Prefer the environment directly so tests and long-lived processes always
	// observe the current MCP_TOKEN / MCP_USER_ID / MCP_WRITES values, then
	// fall back to the snapshot loaded into config at startup.
	m.Token = strings.TrimSpace(os.Getenv("MCP_TOKEN"))
	m.UserID = strings.TrimSpace(os.Getenv("MCP_USER_ID"))
	m.Writes = mcpWritesTruthy(os.Getenv("MCP_WRITES"))
	if h.Config != nil {
		if m.Token == "" {
			m.Token = h.Config.MCPToken
		}
		if m.UserID == "" {
			m.UserID = h.Config.MCPUserID
		}
		if _, ok := os.LookupEnv("MCP_WRITES"); !ok {
			m.Writes = h.Config.MCPWrites
		}
	}
	return m
}

func mcpWritesTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "enabled":
		return true
	default:
		return false
	}
}

// writesEnabled reads the gate live when the environment variable is set, so
// flipping MCP_WRITES takes effect without rebuilding the handler. When it is
// unset the startup/config snapshot applies.
func (m *MCPHandler) writesEnabled() bool {
	if v, ok := os.LookupEnv("MCP_WRITES"); ok {
		return mcpWritesTruthy(v)
	}
	return m.Writes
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
			"instructions": m.instructions(),
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": m.toolDefinitions()}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return nil, &mcpRPCError{Code: -32602, Message: "tools/call requires a tool name"}
		}
		if !m.toolExists(params.Name) {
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

func (m *MCPHandler) instructions() string {
	base := "Read-only access to the primary user's board game shelf: collection, games, plays, play statistics, loans, acquisition pipeline, and venues. Use list_games or get_game to inspect the shelf, list_plays and get_play_stats for play history, list_loans for borrowed games, collection_stats for overview figures, pipeline for acquisition states, and list_venues for play locations."
	if !m.writesEnabled() {
		return base
	}
	return base + " Write tools are enabled for the same primary user: update collection entries, record/edit/delete local plays, lend/return games, remove a player name from the primary user's plays, start a collection sync, manage year-review share links and analytics opt-out, and register/unregister this user's push device."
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

func (m *MCPHandler) toolDefinitions() []map[string]any {
	defs := mcpReadToolDefinitions()
	if m.writesEnabled() {
		defs = append(defs, mcpWriteToolDefinitions()...)
	}
	return defs
}

func (m *MCPHandler) toolExists(name string) bool {
	for _, t := range m.toolDefinitions() {
		if t["name"] == name {
			return true
		}
	}
	return false
}

func mcpReadToolDefinitions() []map[string]any {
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

func mcpPlayPlayerSchema() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"name":          map[string]any{"type": "string", "description": "Player display name."},
			"score":         map[string]any{"type": "string", "description": "Optional score or notes."},
			"is_winner":     map[string]any{"type": "boolean", "description": "Whether this player won."},
			"is_first_play": map[string]any{"type": "boolean", "description": "Whether this was the player's first play of the game."},
		},
		"required": []string{"name"},
	}
}

func mcpWriteToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "update_collection",
			"description": "Update shelf fields for a game that already exists for the primary user. Only supplied fields change; rating accepts 1-10 in half-point steps or clear_rating, price_paid_cents is cleared with clear_price. Applies the same validation as the REST API.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id":               map[string]any{"type": "integer", "minimum": 1, "description": "Game ID from list_games."},
				"owned":            map[string]any{"type": "boolean", "description": "Mark the game owned or not owned."},
				"wishlist":         map[string]any{"type": "boolean", "description": "Wishlist flag."},
				"want_to_play":     map[string]any{"type": "boolean", "description": "Want-to-play flag."},
				"preordered":       map[string]any{"type": "boolean", "description": "Preordered flag."},
				"for_trade":        map[string]any{"type": "boolean", "description": "For-trade flag."},
				"favorite":         map[string]any{"type": "boolean", "description": "Favorite flag."},
				"rating":           map[string]any{"type": "number", "minimum": 1, "maximum": 10, "description": "Personal rating from 1 to 10 in half-point steps."},
				"clear_rating":     map[string]any{"type": "boolean", "description": "Remove the personal rating."},
				"notes":            map[string]any{"type": "string", "description": "Free-text notes."},
				"setup_notes":      map[string]any{"type": "string", "description": "Setup guide (max 5000 characters)."},
				"acquisition_date": map[string]any{"type": "string", "description": "Acquisition date as YYYY-MM-DD, or an empty string to clear."},
				"price_paid_cents": map[string]any{"type": "integer", "minimum": 0, "description": "Price paid in minor currency units (cents/pence)."},
				"clear_price":      map[string]any{"type": "boolean", "description": "Remove the recorded price."},
				"location":         map[string]any{"type": "string", "description": "Physical storage location."},
				"condition":        map[string]any{"type": "string", "description": "Condition notes."},
			}, "id"),
		},
		{
			"name":        "create_play",
			"description": "Record a local play for a game on the primary user's shelf. Applies the same validation as the REST API, including no future dates, duration 0-1440 minutes, quantity 1-50, at most 20 players and client_play_id idempotency.",
			"inputSchema": mcpInputSchema(map[string]any{
				"game_id":          map[string]any{"type": "integer", "minimum": 1, "description": "Game ID on the primary user's shelf."},
				"played_at":        map[string]any{"type": "string", "description": "Play date as YYYY-MM-DD, not in the future."},
				"location":         map[string]any{"type": "string", "description": "Where the play happened."},
				"duration_minutes": map[string]any{"type": "integer", "minimum": 0, "maximum": 1440, "description": "Duration in minutes (0-1440)."},
				"quantity":         map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Number of plays in this session (default 1)."},
				"notes":            map[string]any{"type": "string", "description": "Play notes."},
				"players":          map[string]any{"type": "array", "maxItems": 20, "items": mcpPlayPlayerSchema(), "description": "Players and optional scores/winners."},
				"client_play_id":   map[string]any{"type": "string", "maxLength": 128, "description": "Optional idempotency key; retrying returns the original play."},
			}, "game_id", "played_at"),
		},
		{
			"name":        "update_play",
			"description": "Update a locally-recorded play belonging to the primary user. Imported BoardGameGeek plays are immutable and cannot be edited. Omitted fields keep their current values.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id":               map[string]any{"type": "string", "description": "Play ID from list_plays."},
				"game_id":          map[string]any{"type": "integer", "minimum": 1, "description": "Move the play to another game on the shelf."},
				"played_at":        map[string]any{"type": "string", "description": "Play date as YYYY-MM-DD, not in the future."},
				"location":         map[string]any{"type": "string", "description": "Where the play happened."},
				"duration_minutes": map[string]any{"type": "integer", "minimum": 0, "maximum": 1440, "description": "Duration in minutes (0-1440)."},
				"quantity":         map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "description": "Number of plays in this session (1-50)."},
				"notes":            map[string]any{"type": "string", "description": "Play notes."},
				"players":          map[string]any{"type": "array", "maxItems": 20, "items": mcpPlayPlayerSchema(), "description": "Replacement player list."},
			}, "id"),
		},
		{
			"name":        "delete_play",
			"description": "Delete a locally-recorded play belonging to the primary user. Imported BoardGameGeek plays cannot be deleted.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id": map[string]any{"type": "string", "description": "Play ID from list_plays."},
			}, "id"),
		},
		{
			"name":        "lend_game",
			"description": "Record an open loan of an owned game to a borrower for the primary user. Applies the same validation as the REST API, including one open loan per game.",
			"inputSchema": mcpInputSchema(map[string]any{
				"game_id":  map[string]any{"type": "integer", "minimum": 1, "description": "Owned game ID."},
				"borrower": map[string]any{"type": "string", "description": "Borrower name (required)."},
				"contact":  map[string]any{"type": "string", "description": "Optional contact details."},
				"lent_at":  map[string]any{"type": "string", "description": "Lend date as YYYY-MM-DD (default today)."},
				"due_at":   map[string]any{"type": "string", "description": "Due date as YYYY-MM-DD."},
				"notes":    map[string]any{"type": "string", "description": "Loan notes."},
			}, "game_id", "borrower"),
		},
		{
			"name":        "return_loan",
			"description": "Mark an open loan belonging to the primary user as returned.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id":          map[string]any{"type": "integer", "minimum": 1, "description": "Loan ID from list_loans."},
				"returned_at": map[string]any{"type": "string", "description": "Return date as YYYY-MM-DD (default today)."},
			}, "id"),
		},
		{
			"name":        "remove_player",
			"description": "Remove or anonymise a free-text player name in the primary user's played sessions only. Other accounts' plays are never touched.",
			"inputSchema": mcpInputSchema(map[string]any{
				"name": map[string]any{"type": "string", "description": "Exact player name to remove (case-insensitive)."},
				"mode": map[string]any{"type": "string", "enum": []string{"remove", "anonymise"}, "description": "Remove rows or rename them to Removed player (default remove)."},
			}, "name"),
		},
		{
			"name":        "start_sync",
			"description": "Start a background BoardGameGeek collection and plays sync for the primary user. Requires a connected BGG username and no sync already running.",
			"inputSchema": mcpInputSchema(map[string]any{}),
		},
		{
			"name":        "create_year_share",
			"description": "Create a public year-in-review share link for one of the primary user's years that has a recap.",
			"inputSchema": mcpInputSchema(map[string]any{
				"year":            map[string]any{"type": "integer", "minimum": 1, "description": "Recap year."},
				"include_players": map[string]any{"type": "boolean", "description": "Whether the public recap names players."},
			}, "year"),
		},
		{
			"name":        "revoke_year_share",
			"description": "Revoke one of the primary user's year-in-review share links so the public URL stops working.",
			"inputSchema": mcpInputSchema(map[string]any{
				"id": map[string]any{"type": "integer", "minimum": 1, "description": "Share ID."},
			}, "id"),
		},
		{
			"name":        "set_privacy",
			"description": "Set the primary user's analytics opt-out preference.",
			"inputSchema": mcpInputSchema(map[string]any{
				"analytics_opt_out": map[string]any{"type": "boolean", "description": "True to disable optional analytics for this user."},
			}, "analytics_opt_out"),
		},
		{
			"name":        "register_push_device",
			"description": "Register or refresh a push notification device token for the primary user. The token is stored and never returned.",
			"inputSchema": mcpInputSchema(map[string]any{
				"token":       map[string]any{"type": "string", "description": "FCM registration token."},
				"platform":    map[string]any{"type": "string", "enum": []string{"android"}, "description": "Device platform (android)."},
				"device_name": map[string]any{"type": "string", "description": "Optional device label."},
				"app_version": map[string]any{"type": "string", "description": "Optional app version."},
			}, "token"),
		},
		{
			"name":        "unregister_push_device",
			"description": "Remove a push notification device token owned by the primary user.",
			"inputSchema": mcpInputSchema(map[string]any{
				"token": map[string]any{"type": "string", "description": "FCM registration token to remove."},
			}, "token"),
		},
	}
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

// decodeMCPWriteArgs decodes write-tool arguments strictly: unknown fields,
// wrong types and trailing data are rejected so a typo cannot silently drop a
// requested change.
func decodeMCPWriteArgs(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %v", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("invalid tool arguments: unexpected trailing data")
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
	case "update_collection":
		return m.toolUpdateCollection(ctx, userID, rawArgs)
	case "create_play":
		return m.toolCreatePlay(ctx, userID, rawArgs)
	case "update_play":
		return m.toolUpdatePlay(ctx, userID, rawArgs)
	case "delete_play":
		return m.toolDeletePlay(ctx, userID, rawArgs)
	case "lend_game":
		return m.toolLendGame(ctx, userID, rawArgs)
	case "return_loan":
		return m.toolReturnLoan(ctx, userID, rawArgs)
	case "remove_player":
		return m.toolRemovePlayer(ctx, userID, rawArgs)
	case "start_sync":
		return m.toolStartSync(ctx, userID, rawArgs)
	case "create_year_share":
		return m.toolCreateYearShare(ctx, userID, rawArgs)
	case "revoke_year_share":
		return m.toolRevokeYearShare(ctx, userID, rawArgs)
	case "set_privacy":
		return m.toolSetPrivacy(ctx, userID, rawArgs)
	case "register_push_device":
		return m.toolRegisterPushDevice(ctx, userID, rawArgs)
	case "unregister_push_device":
		return m.toolUnregisterPushDevice(ctx, userID, rawArgs)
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

func (m *MCPHandler) userTimezone(ctx context.Context, userID string) string {
	if m.Auth != nil {
		if settings, err := m.Auth.Settings(ctx, userID); err == nil && strings.TrimSpace(settings.Timezone) != "" {
			return settings.Timezone
		}
	}
	if m.Config != nil && strings.TrimSpace(m.Config.Timezone) != "" {
		return m.Config.Timezone
	}
	return "UTC"
}

type mcpPlayPlayer struct {
	Name     string `json:"name"`
	Score    string `json:"score"`
	IsWinner bool   `json:"is_winner"`
	IsFirst  bool   `json:"is_first_play"`
}

func toPlayPlayers(in []mcpPlayPlayer) []plays.Player {
	out := make([]plays.Player, 0, len(in))
	for _, p := range in {
		out = append(out, plays.Player{Name: strings.TrimSpace(p.Name), Score: strings.TrimSpace(p.Score), IsWinner: p.IsWinner, IsFirst: p.IsFirst})
	}
	return out
}

func mcpPlayValidationText(err error) string {
	msg := err.Error()
	for _, prefix := range []string{plays.ErrInvalid.Error() + ": ", plays.ErrInvalid.Error()} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return msg
}

func mcpLoanValidationText(err error) string {
	msg := err.Error()
	for _, prefix := range []string{"loans: invalid loan: ", "loans: "} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return msg
}

func (m *MCPHandler) toolUpdateCollection(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		ID              int64    `json:"id"`
		Owned           *bool    `json:"owned"`
		Wishlist        *bool    `json:"wishlist"`
		WantToPlay      *bool    `json:"want_to_play"`
		Preordered      *bool    `json:"preordered"`
		ForTrade        *bool    `json:"for_trade"`
		Favorite        *bool    `json:"favorite"`
		Rating          *float64 `json:"rating"`
		ClearRating     bool     `json:"clear_rating"`
		Notes           *string  `json:"notes"`
		SetupNotes      *string  `json:"setup_notes"`
		AcquisitionDate *string  `json:"acquisition_date"`
		PricePaidCents  *int     `json:"price_paid_cents"`
		ClearPrice      bool     `json:"clear_price"`
		Location        *string  `json:"location"`
		Condition       *string  `json:"condition"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if _, err := m.Games.Get(ctx, userID, args.ID); err != nil {
		if errors.Is(err, collection.ErrNotFound) {
			return nil, fmt.Errorf("game %d not found", args.ID)
		}
		slog.Warn("mcp: update_collection lookup", "error", err)
		return nil, fmt.Errorf("failed to load game")
	}
	patch := collection.CollectionPatch{
		Owned: args.Owned, Wishlist: args.Wishlist, WantToPlay: args.WantToPlay,
		Preordered: args.Preordered, ForTrade: args.ForTrade, Favorite: args.Favorite,
		UserRating: args.Rating, ClearRating: args.ClearRating,
		Notes: args.Notes, SetupNotes: args.SetupNotes, AcquisitionDate: args.AcquisitionDate,
		PricePaid: args.PricePaidCents, ClearPrice: args.ClearPrice,
		Location: args.Location, Condition: args.Condition,
	}
	if err := m.Games.Apply(ctx, userID, args.ID, patch); err != nil {
		if errors.Is(err, collection.ErrNotFound) {
			return nil, fmt.Errorf("game %d not found", args.ID)
		}
		msg := err.Error()
		for _, prefix := range []string{"cannot set and clear", "rating must be", "setup guide must be", "acquisition date must be", "price cannot be negative"} {
			if strings.HasPrefix(msg, prefix) {
				return nil, errors.New(msg)
			}
		}
		slog.Warn("mcp: update_collection", "error", err)
		return nil, fmt.Errorf("failed to update collection")
	}
	game, err := m.Games.Get(ctx, userID, args.ID)
	if err != nil {
		slog.Warn("mcp: update_collection reload", "error", err)
		return nil, fmt.Errorf("failed to reload game")
	}
	return map[string]any{"game": toMCPGame(game.GameCard)}, nil
}

func (m *MCPHandler) toolCreatePlay(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		GameID          int64           `json:"game_id"`
		PlayedAt        string          `json:"played_at"`
		Location        string          `json:"location"`
		DurationMinutes *int            `json:"duration_minutes"`
		Quantity        *int            `json:"quantity"`
		Notes           string          `json:"notes"`
		Players         []mcpPlayPlayer `json:"players"`
		ClientPlayID    string          `json:"client_play_id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.GameID <= 0 {
		return nil, fmt.Errorf("game_id is required and must be a positive integer")
	}
	if strings.TrimSpace(args.PlayedAt) == "" {
		return nil, fmt.Errorf("played_at is required as YYYY-MM-DD")
	}
	duration := 0
	if args.DurationMinutes != nil {
		duration = *args.DurationMinutes
	}
	if duration < 0 || duration > 1440 {
		return nil, fmt.Errorf("duration_minutes must be between 0 and 1440")
	}
	quantity := 1
	if args.Quantity != nil {
		quantity = *args.Quantity
	}
	if quantity < 1 || quantity > 50 {
		return nil, fmt.Errorf("quantity must be between 1 and 50")
	}
	if len(args.Players) > 20 {
		return nil, fmt.Errorf("at most 20 players are supported")
	}
	if len([]rune(strings.TrimSpace(args.ClientPlayID))) > 128 {
		return nil, fmt.Errorf("client_play_id must be 128 characters or fewer")
	}
	in := plays.Input{
		GameID: args.GameID, PlayedAt: strings.TrimSpace(args.PlayedAt), Location: args.Location,
		Duration: duration, Quantity: quantity, Notes: args.Notes,
		Players: toPlayPlayers(args.Players), ClientID: args.ClientPlayID,
	}
	play, err := m.Plays.Create(ctx, userID, in, m.userTimezone(ctx, userID))
	if err != nil {
		if errors.Is(err, plays.ErrInvalid) {
			return nil, errors.New(mcpPlayValidationText(err))
		}
		slog.Warn("mcp: create_play", "error", err)
		return nil, fmt.Errorf("failed to create play")
	}
	return map[string]any{"play": toMCPPlay(*play)}, nil
}

func (m *MCPHandler) toolUpdatePlay(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		ID              string           `json:"id"`
		GameID          *int64           `json:"game_id"`
		PlayedAt        *string          `json:"played_at"`
		Location        *string          `json:"location"`
		DurationMinutes *int             `json:"duration_minutes"`
		Quantity        *int             `json:"quantity"`
		Notes           *string          `json:"notes"`
		Players         *[]mcpPlayPlayer `json:"players"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, fmt.Errorf("id is required")
	}
	current, err := m.Plays.Get(ctx, userID, id)
	if err != nil {
		if errors.Is(err, plays.ErrNotFound) {
			return nil, fmt.Errorf("play %s not found", id)
		}
		slog.Warn("mcp: update_play lookup", "error", err)
		return nil, fmt.Errorf("failed to load play")
	}
	if current.Origin != "local" {
		return nil, fmt.Errorf("plays imported from BoardGameGeek cannot be edited")
	}
	in := plays.Input{
		GameID: current.GameID, PlayedAt: current.PlayedAt, Location: current.Location,
		Duration: current.Duration, Quantity: current.Quantity, Notes: current.Notes,
		Players: current.Players,
	}
	if args.GameID != nil {
		if *args.GameID <= 0 {
			return nil, fmt.Errorf("game_id must be a positive integer")
		}
		in.GameID = *args.GameID
	}
	if args.PlayedAt != nil {
		if strings.TrimSpace(*args.PlayedAt) == "" {
			return nil, fmt.Errorf("played_at must be YYYY-MM-DD")
		}
		in.PlayedAt = strings.TrimSpace(*args.PlayedAt)
	}
	if args.Location != nil {
		in.Location = *args.Location
	}
	if args.DurationMinutes != nil {
		if *args.DurationMinutes < 0 || *args.DurationMinutes > 1440 {
			return nil, fmt.Errorf("duration_minutes must be between 0 and 1440")
		}
		in.Duration = *args.DurationMinutes
	}
	if args.Quantity != nil {
		if *args.Quantity < 1 || *args.Quantity > 50 {
			return nil, fmt.Errorf("quantity must be between 1 and 50")
		}
		in.Quantity = *args.Quantity
	}
	if args.Notes != nil {
		in.Notes = *args.Notes
	}
	if args.Players != nil {
		if len(*args.Players) > 20 {
			return nil, fmt.Errorf("at most 20 players are supported")
		}
		in.Players = toPlayPlayers(*args.Players)
	}
	updated, err := m.Plays.Update(ctx, userID, id, in, m.userTimezone(ctx, userID))
	if err != nil {
		if errors.Is(err, plays.ErrInvalid) {
			return nil, errors.New(mcpPlayValidationText(err))
		}
		if errors.Is(err, plays.ErrNotFound) {
			return nil, fmt.Errorf("play %s not found or imported from BoardGameGeek", id)
		}
		slog.Warn("mcp: update_play", "error", err)
		return nil, fmt.Errorf("failed to update play")
	}
	return map[string]any{"play": toMCPPlay(*updated)}, nil
}

func (m *MCPHandler) toolDeletePlay(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		ID string `json:"id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, fmt.Errorf("id is required")
	}
	current, err := m.Plays.Get(ctx, userID, id)
	if err != nil {
		if errors.Is(err, plays.ErrNotFound) {
			return nil, fmt.Errorf("play %s not found", id)
		}
		slog.Warn("mcp: delete_play lookup", "error", err)
		return nil, fmt.Errorf("failed to load play")
	}
	if current.Origin != "local" {
		return nil, fmt.Errorf("plays imported from BoardGameGeek cannot be deleted")
	}
	if err := m.Plays.Delete(ctx, userID, id); err != nil {
		if errors.Is(err, plays.ErrNotFound) {
			return nil, fmt.Errorf("play %s not found or imported from BoardGameGeek", id)
		}
		slog.Warn("mcp: delete_play", "error", err)
		return nil, fmt.Errorf("failed to delete play")
	}
	return map[string]any{"deleted": true, "id": id}, nil
}

func (m *MCPHandler) toolLendGame(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		GameID   int64  `json:"game_id"`
		Borrower string `json:"borrower"`
		Contact  string `json:"contact"`
		LentAt   string `json:"lent_at"`
		DueAt    string `json:"due_at"`
		Notes    string `json:"notes"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.GameID <= 0 {
		return nil, fmt.Errorf("game_id is required and must be a positive integer")
	}
	loan, err := m.Loans.Lend(ctx, userID, loans.NewLoan{
		GameID: args.GameID, Borrower: args.Borrower, Contact: args.Contact,
		LentAt: args.LentAt, DueAt: args.DueAt, Notes: args.Notes,
	})
	if err != nil {
		switch {
		case errors.Is(err, loans.ErrOpenLoanExists):
			return nil, fmt.Errorf("that game already has an open loan; mark it returned first")
		case errors.Is(err, loans.ErrNotOwned):
			return nil, fmt.Errorf("the game must be on the primary user's owned shelf")
		case errors.Is(err, loans.ErrInvalid):
			return nil, errors.New(mcpLoanValidationText(err))
		default:
			slog.Warn("mcp: lend_game", "error", err)
			return nil, fmt.Errorf("failed to lend game")
		}
	}
	return map[string]any{"loan": toMCPLoan(*loan)}, nil
}

func (m *MCPHandler) toolReturnLoan(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		ID         int64  `json:"id"`
		ReturnedAt string `json:"returned_at"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	loan, err := m.Loans.Return(ctx, userID, args.ID, args.ReturnedAt)
	if err != nil {
		switch {
		case errors.Is(err, loans.ErrNotFound):
			return nil, fmt.Errorf("loan %d not found", args.ID)
		case errors.Is(err, loans.ErrInvalid):
			return nil, errors.New(mcpLoanValidationText(err))
		default:
			slog.Warn("mcp: return_loan", "error", err)
			return nil, fmt.Errorf("failed to return loan")
		}
	}
	return map[string]any{"loan": toMCPLoan(*loan)}, nil
}

func (m *MCPHandler) toolRemovePlayer(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Name string `json:"name"`
		Mode string `json:"mode"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(args.Name)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		mode = "remove"
	}
	if mode != "remove" && mode != "anonymise" {
		return nil, fmt.Errorf("mode must be remove or anonymise")
	}
	if m.Account == nil {
		return nil, fmt.Errorf("player removal is not configured")
	}
	// Always scope to the primary user's own plays. Even when that user is an
	// administrator, the MCP surface must never mutate another account's log.
	changed, err := m.Account.RemovePlayerName(ctx, userID, false, name, mode == "anonymise")
	if err != nil {
		if errors.Is(err, account.ErrInvalid) {
			return nil, errors.New(err.Error())
		}
		slog.Warn("mcp: remove_player", "error", err)
		return nil, fmt.Errorf("failed to remove player")
	}
	return map[string]any{"changed": changed, "name": name, "mode": mode}, nil
}

func (m *MCPHandler) toolStartSync(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct{}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if m.Sync == nil {
		return nil, fmt.Errorf("sync service is not configured")
	}
	run, err := m.Sync.Start(userID, "api")
	if err != nil {
		switch {
		case errors.Is(err, collection.ErrNoBGGUsername):
			return nil, fmt.Errorf("connect a BoardGameGeek username in settings first")
		case errors.Is(err, collection.ErrSyncRunning):
			return nil, fmt.Errorf("a sync is already running")
		default:
			slog.Warn("mcp: start_sync", "error", err)
			return nil, fmt.Errorf("failed to start sync")
		}
	}
	return map[string]any{"run": map[string]any{
		"id": run.ID, "status": run.Status, "phase": run.Phase,
		"trigger": run.Trigger, "started_at": run.StartedAt,
	}}, nil
}

func (m *MCPHandler) toolCreateYearShare(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Year           int  `json:"year"`
		IncludePlayers bool `json:"include_players"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.Year <= 0 {
		return nil, fmt.Errorf("year is required and must be a positive integer")
	}
	if m.YearReview == nil {
		return nil, fmt.Errorf("year review sharing is not configured")
	}
	loc := yearreview.Location(m.userTimezone(ctx, userID))
	if _, err := yearreview.ComputeAt(ctx, m.DB, userID, args.Year, loc); err != nil {
		if errors.Is(err, yearreview.ErrYearOutOfRange) {
			return nil, fmt.Errorf("that year has no recap to share")
		}
		slog.Warn("mcp: create_year_share validate", "error", err)
		return nil, fmt.Errorf("failed to build year recap")
	}
	share, err := m.YearReview.Create(ctx, userID, args.Year, args.IncludePlayers)
	if err != nil {
		slog.Warn("mcp: create_year_share", "error", err)
		return nil, fmt.Errorf("failed to create year share")
	}
	out := map[string]any{
		"id": share.ID, "year": share.Year, "token": share.Token,
		"include_players": share.IncludePlayers, "created_at": share.CreatedAt,
	}
	if m.Config != nil && strings.TrimSpace(m.Config.BaseURL) != "" {
		out["url"] = strings.TrimRight(m.Config.BaseURL, "/") + "/s/" + share.Token
	}
	return map[string]any{"share": out}, nil
}

func (m *MCPHandler) toolRevokeYearShare(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		ID int64 `json:"id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.ID <= 0 {
		return nil, fmt.Errorf("id is required and must be a positive integer")
	}
	if m.YearReview == nil {
		return nil, fmt.Errorf("year review sharing is not configured")
	}
	if err := m.YearReview.Revoke(ctx, userID, args.ID); err != nil {
		if errors.Is(err, yearreview.ErrNotFound) {
			return nil, fmt.Errorf("share %d not found", args.ID)
		}
		slog.Warn("mcp: revoke_year_share", "error", err)
		return nil, fmt.Errorf("failed to revoke year share")
	}
	return map[string]any{"revoked": true, "id": args.ID}, nil
}

func (m *MCPHandler) toolSetPrivacy(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		AnalyticsOptOut *bool `json:"analytics_opt_out"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.AnalyticsOptOut == nil {
		return nil, fmt.Errorf("analytics_opt_out is required")
	}
	if m.Auth == nil {
		return nil, fmt.Errorf("privacy settings are not configured")
	}
	if err := m.Auth.SetAnalyticsOptOut(ctx, userID, *args.AnalyticsOptOut); err != nil {
		slog.Warn("mcp: set_privacy", "error", err)
		return nil, fmt.Errorf("failed to save privacy setting")
	}
	return map[string]any{"analytics_opt_out": *args.AnalyticsOptOut}, nil
}

func (m *MCPHandler) toolRegisterPushDevice(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Token      string `json:"token"`
		Platform   string `json:"platform"`
		DeviceName string `json:"device_name"`
		AppVersion string `json:"app_version"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	token := strings.TrimSpace(args.Token)
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	platform := strings.ToLower(strings.TrimSpace(args.Platform))
	if platform == "" {
		platform = "android"
	}
	if platform != "android" {
		return nil, fmt.Errorf("platform must be android")
	}
	if m.Push == nil {
		return nil, fmt.Errorf("push device registration is not configured")
	}
	device, err := m.Push.UpsertDevice(ctx, userID, push.Device{
		Token: token, Platform: platform,
		DeviceName: strings.TrimSpace(args.DeviceName), AppVersion: strings.TrimSpace(args.AppVersion),
	})
	if err != nil {
		slog.Warn("mcp: register_push_device", "error", err)
		return nil, fmt.Errorf("failed to register push device")
	}
	// Never echo the registration token back through the MCP response.
	return map[string]any{"device": map[string]any{
		"id": device.ID, "platform": device.Platform,
		"device_name": device.DeviceName, "app_version": device.AppVersion,
	}}, nil
}

func (m *MCPHandler) toolUnregisterPushDevice(ctx context.Context, userID string, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Token string `json:"token"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	token := strings.TrimSpace(args.Token)
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	if m.Push == nil {
		return nil, fmt.Errorf("push device registration is not configured")
	}
	if err := m.Push.DeleteDevice(ctx, userID, token); err != nil {
		slog.Warn("mcp: unregister_push_device", "error", err)
		return nil, fmt.Errorf("failed to unregister push device")
	}
	return map[string]any{"removed": true}, nil
}
