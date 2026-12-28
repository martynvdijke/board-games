package web

import (
	"net/http"
	"time"

	"boardgames/internal/audit"
	"boardgames/internal/auth"
)

// savePrivacy records the analytics opt-out preference from the settings page.
func (h *Handler) savePrivacy(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 10*time.Second)
	defer cancel()
	user := auth.UserFromContext(r.Context())
	_ = r.ParseForm()
	optOut := r.PostForm.Get("analytics_opt_out") == "1"
	if err := h.Auth.SetAnalyticsOptOut(ctx, user.ID, optOut); err != nil {
		h.recordAudit(r, audit.Event{Action: "settings.privacy", EntityType: "settings", Status: audit.StatusFailure,
			Summary: "tried to save privacy settings", Metadata: map[string]any{"analytics_opt_out": optOut, "reason": "save failed"}})
		h.flashRedirect(w, r, "/settings#privacy-controls", "Privacy settings couldn't be saved.", "error")
		return
	}
	h.recordAudit(r, audit.Event{Action: "settings.privacy", EntityType: "settings",
		Summary: "changed the analytics opt-out preference", Metadata: map[string]any{"analytics_opt_out": optOut}})
	message := "Analytics enabled."
	if optOut {
		message = "Analytics disabled."
	}
	h.flashRedirect(w, r, "/settings#privacy-controls", message, "success")
}
