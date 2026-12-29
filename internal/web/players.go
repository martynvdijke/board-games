package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"boardgames/internal/auth"
	"boardgames/internal/players"
)

// PlayersData is the /players list view: every saved player, the current
// search query, and likely duplicates the user may want to merge.
type PlayersData struct {
	Query      string
	Players    []players.Player
	Total      int
	AllCount   int
	AllEmpty   bool
	Duplicates []players.DuplicateCandidate
}

// PlayerProfileData is the /players/{id} view. MergeTargets are the other
// saved players the profile can be folded into; Duplicates are candidates
// involving this player.
type PlayerProfileData struct {
	Profile      players.Profile
	Duplicates   []players.DuplicateCandidate
	MergeTargets []players.Player
}

// playerRepo returns the configured repo, falling back to a repo over the
// handler's DB so tests that predate the Players field keep working.
func (h *Handler) playerRepo() *players.Repo {
	if h.Players != nil {
		return h.Players
	}
	if h.DB != nil {
		return players.NewRepo(h.DB)
	}
	return nil
}

// knownPlayers returns the saved players shown as "Played with before" chips
// on the play form, ordered by recency then frequency.
func (h *Handler) knownPlayers(ctx context.Context, userID string) []players.Player {
	repo := h.playerRepo()
	if repo == nil {
		return nil
	}
	list, err := repo.Suggest(ctx, userID, "", players.SuggestMaxLimit)
	if err != nil {
		slog.Warn("load player suggestions", "error", err)
		return nil
	}
	return list
}

func (h *Handler) playersPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 15*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	repo := h.playerRepo()
	if repo == nil {
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't load your players", nil)
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	all, err := repo.List(ctx, user.ID)
	if err != nil {
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't load your players", err)
		return
	}
	list := all
	if query != "" {
		list, err = repo.List(ctx, user.ID, query)
		if err != nil {
			h.errorPage(w, r, http.StatusInternalServerError, "We couldn't load your players", err)
			return
		}
	}
	duplicates, err := repo.DuplicateCandidates(ctx, user.ID)
	if err != nil {
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't check for duplicate players", err)
		return
	}
	data := &PlayersData{
		Query:      query,
		Players:    list,
		Total:      len(all),
		AllCount:   len(all),
		AllEmpty:   len(all) == 0,
		Duplicates: duplicates,
	}
	p := h.page(r, "Players", "players", "")
	p.Data = data
	h.render(w, r, "players.html", p)
}

func (h *Handler) playerProfile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 15*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		h.errorPage(w, r, http.StatusNotFound, "That player isn't here", nil)
		return
	}
	repo := h.playerRepo()
	if repo == nil {
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't open that player", nil)
		return
	}
	profile, err := repo.Profile(ctx, user.ID, id)
	if err != nil {
		if errors.Is(err, players.ErrNotFound) {
			h.errorPage(w, r, http.StatusNotFound, "That player isn't here", nil)
			return
		}
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't open that player", err)
		return
	}
	all, err := repo.List(ctx, user.ID)
	if err != nil {
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't load your players", err)
		return
	}
	var targets []players.Player
	for _, p := range all {
		if p.ID != profile.ID {
			targets = append(targets, p)
		}
	}
	var involved []players.DuplicateCandidate
	if candidates, err := repo.DuplicateCandidates(ctx, user.ID); err != nil {
		slog.Warn("check duplicate players", "error", err)
	} else {
		for _, c := range candidates {
			if c.SourceID == profile.ID || c.TargetID == profile.ID {
				involved = append(involved, c)
			}
		}
	}
	data := &PlayerProfileData{Profile: profile, Duplicates: involved, MergeTargets: targets}
	p := h.page(r, profile.Name, "players", "")
	p.Data = data
	h.render(w, r, "player_profile.html", p)
}

// suggestPlayers serves the play form autocomplete: at most ten saved players
// for the signed-in user, filtered by q, ordered by recency then frequency.
func (h *Handler) suggestPlayers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	a := auth.FromContext(r.Context())
	if a == nil || a.User == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	repo := h.playerRepo()
	if repo == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "players unavailable"})
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	limit := parseInt(r.URL.Query().Get("limit"), 0)
	if limit <= 0 || limit > players.SuggestMaxLimit {
		limit = players.SuggestMaxLimit
	}
	list, err := repo.Suggest(ctx, a.User.ID, query, limit)
	if err != nil {
		slog.Warn("player suggestions", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not load players"})
		return
	}
	if list == nil {
		list = []players.Player{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"players": list})
}

// mergePlayers folds source_id into target_id after the CSRF middleware has
// validated the form. Missing or foreign players behave as 404; other merge
// rules (same player, already together on a play) return to the list with an
// explanatory error.
func (h *Handler) mergePlayers(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 15*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		h.flashRedirect(w, r, "/players", "That merge form couldn't be read", "error")
		return
	}
	sourceID, errSource := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("source_id")), 10, 64)
	targetID, errTarget := strconv.ParseInt(strings.TrimSpace(r.PostForm.Get("target_id")), 10, 64)
	if errSource != nil || errTarget != nil || sourceID <= 0 || targetID <= 0 {
		h.flashRedirect(w, r, "/players", "Choose both players to merge", "error")
		return
	}
	repo := h.playerRepo()
	if repo == nil {
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't merge those players", nil)
		return
	}
	source, err := repo.Get(ctx, user.ID, sourceID)
	if err != nil {
		if errors.Is(err, players.ErrNotFound) {
			h.errorPage(w, r, http.StatusNotFound, "That player isn't here", nil)
			return
		}
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't merge those players", err)
		return
	}
	target, err := repo.Get(ctx, user.ID, targetID)
	if err != nil {
		if errors.Is(err, players.ErrNotFound) {
			h.errorPage(w, r, http.StatusNotFound, "That player isn't here", nil)
			return
		}
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't merge those players", err)
		return
	}
	if err := repo.Merge(ctx, user.ID, sourceID, targetID); err != nil {
		switch {
		case errors.Is(err, players.ErrNotFound):
			h.errorPage(w, r, http.StatusNotFound, "That player isn't here", nil)
		case errors.Is(err, players.ErrInvalid):
			h.flashRedirect(w, r, "/players", "Those players couldn't be merged: "+playerMergeReason(err), "error")
		default:
			h.errorPage(w, r, http.StatusInternalServerError, "We couldn't merge those players", err)
		}
		return
	}
	h.flashRedirect(w, r, "/players", "Merged "+source.Name+" into "+target.Name, "success")
}

func playerMergeReason(err error) string {
	msg := err.Error()
	prefix := players.ErrInvalid.Error() + ": "
	if strings.HasPrefix(msg, prefix) {
		return strings.TrimPrefix(msg, prefix)
	}
	return "the merge rules were not met"
}
