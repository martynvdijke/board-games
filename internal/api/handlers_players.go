package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"boardgames/internal/auth"
	"boardgames/internal/players"
)

// playerSummaryJSON is the list and autocomplete representation of a player.
// Aliases is always an array, empty when a player has no aliases.
type playerSummaryJSON struct {
	ID           int64    `json:"id"`
	Name         string   `json:"name"`
	Plays        int      `json:"plays"`
	Wins         int      `json:"wins"`
	LastPlayedAt string   `json:"last_played_at"`
	Aliases      []string `json:"aliases"`
}

func toPlayerSummary(p players.Player) playerSummaryJSON {
	aliases := p.Aliases
	if aliases == nil {
		aliases = []string{}
	}
	return playerSummaryJSON{
		ID: p.ID, Name: p.Name, Plays: p.Plays, Wins: p.Wins,
		LastPlayedAt: p.LastPlayedAt, Aliases: aliases,
	}
}

func toPlayerSummaries(list []players.Player) []playerSummaryJSON {
	out := make([]playerSummaryJSON, 0, len(list))
	for _, p := range list {
		out = append(out, toPlayerSummary(p))
	}
	return out
}

// parseClampedLimit parses an optional positive limit query parameter, using
// fallback when empty and clamping numeric values into [min, max]. A
// non-numeric value is a 400 validation error, matching the loans endpoint.
func parseClampedLimit(w http.ResponseWriter, raw string, fallback, min, max int) (int, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "The limit must be a number.",
			map[string]string{"limit": "must be a number"})
		return 0, false
	}
	switch {
	case n < min:
		return min, true
	case n > max:
		return max, true
	default:
		return n, true
	}
}

func (h *Handler) listPlayers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	q := r.URL.Query()
	limit, ok := parseClampedLimit(w, q.Get("limit"), 50, 1, 200)
	if !ok {
		return
	}
	list, err := h.Players.List(ctx, user.ID, strings.TrimSpace(q.Get("q")))
	if err != nil {
		serverError(w, "list players", err)
		return
	}
	if len(list) > limit {
		list = list[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]any{"players": toPlayerSummaries(list)})
}

func (h *Handler) suggestPlayers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	q := r.URL.Query()
	raw := strings.TrimSpace(q.Get("limit"))
	limit := players.SuggestDefaultLimit
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "The limit must be a number.",
				map[string]string{"limit": "must be a number"})
			return
		}
		// Suggest treats non-positive and oversized limits as the maximum of 10.
		if n > 0 && n <= players.SuggestMaxLimit {
			limit = n
		}
	}
	list, err := h.Players.Suggest(ctx, user.ID, strings.TrimSpace(q.Get("q")), limit)
	if err != nil {
		serverError(w, "suggest players", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"players": toPlayerSummaries(list)})
}

func (h *Handler) getPlayer(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "Player not found.", nil)
		return
	}
	profile, err := h.Players.Profile(ctx, user.ID, id)
	if err != nil {
		if errors.Is(err, players.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "Player not found.", nil)
			return
		}
		serverError(w, "get player", err)
		return
	}
	if profile.Aliases == nil {
		profile.Aliases = []string{}
	}
	if profile.PerGame == nil {
		profile.PerGame = []players.GameStat{}
	}
	if profile.HeadToHead == nil {
		profile.HeadToHead = []players.HeadToHead{}
	}
	if profile.RecentPlays == nil {
		profile.RecentPlays = []players.RecentPlay{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"player": profile})
}

type playerMergeJSON struct {
	SourceID int64 `json:"source_id"`
	TargetID int64 `json:"target_id"`
}

func (h *Handler) mergePlayers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	var body playerMergeJSON
	if err := decodeJSON(w, r, &body); err != nil {
		return
	}
	if err := h.Players.Merge(ctx, user.ID, body.SourceID, body.TargetID); err != nil {
		switch {
		case errors.Is(err, players.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", "Player not found.", nil)
		case errors.Is(err, players.ErrInvalid):
			msg := strings.TrimPrefix(err.Error(), players.ErrInvalid.Error()+": ")
			if strings.Contains(msg, "already linked") {
				writeError(w, http.StatusConflict, "conflict", msg, playerMergeFields(msg, body))
			} else {
				writeError(w, http.StatusBadRequest, "invalid_request", msg, playerMergeFields(msg, body))
			}
		default:
			serverError(w, "merge players", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"merged": true, "source_id": body.SourceID, "target_id": body.TargetID,
	})
}

// playerMergeFields attributes merge validation errors to the field that
// caused them so clients can highlight the right input.
func playerMergeFields(message string, body playerMergeJSON) map[string]string {
	switch {
	case strings.Contains(message, "both players are required"):
		fields := map[string]string{}
		if body.SourceID <= 0 {
			fields["source_id"] = "must be a positive player id"
		}
		if body.TargetID <= 0 {
			fields["target_id"] = "must be a positive player id"
		}
		if len(fields) == 0 {
			return nil
		}
		return fields
	case strings.Contains(message, "itself"):
		return map[string]string{"target_id": "must differ from source_id"}
	case strings.Contains(message, "already linked"):
		return map[string]string{"target_id": "both players are already linked on the same play"}
	default:
		return nil
	}
}
