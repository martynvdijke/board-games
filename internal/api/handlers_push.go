package api

import (
	"net/http"
	"strconv"
	"strings"

	"boardgames/internal/audit"
	"boardgames/internal/auth"
	"boardgames/internal/push"
)

// testNotification is what the admin "send test" action delivers.
var testNotification = push.Notification{
	Title: "Test notification",
	Body:  "The Shelf notifications are working.",
}

// pushConfig is the client-safe Firebase configuration. The Android app starts
// Firebase from these values, so no google-services.json is compiled in.
type pushConfig struct {
	Enabled  bool            `json:"enabled"`
	Firebase pushFirebaseOpt `json:"firebase"`
}

type pushFirebaseOpt struct {
	APIKey            string `json:"api_key"`
	AppID             string `json:"app_id"`
	MessagingSenderID string `json:"messaging_sender_id"`
	ProjectID         string `json:"project_id"`
}

// handlePushConfig serves the public Firebase options. It is intentionally
// unauthenticated: the values are embedded in every app build anyway and a
// fresh install needs them before it has a token.
func (h *Handler) handlePushConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg, err := h.Push.ClientConfig(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "Push configuration is unavailable.", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": pushConfig{
		Enabled: cfg.Enabled,
		Firebase: pushFirebaseOpt{
			APIKey:            cfg.APIKey,
			AppID:             cfg.AppID,
			MessagingSenderID: cfg.SenderID,
			ProjectID:         cfg.ProjectID,
		},
	}})
}

type pushDeviceRequest struct {
	Token      string `json:"token"`
	Platform   string `json:"platform"`
	DeviceName string `json:"device_name"`
	AppVersion string `json:"app_version"`
}

// handleUpsertPushDevice registers or refreshes this user's FCM token.
func (h *Handler) handleUpsertPushDevice(w http.ResponseWriter, r *http.Request) {
	var input pushDeviceRequest
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	user := auth.UserFromContext(r.Context())
	token := strings.TrimSpace(input.Token)
	if token == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "token is required", map[string]string{"token": "required"})
		return
	}
	platform := strings.TrimSpace(input.Platform)
	if platform == "" {
		platform = "android"
	}
	if platform != "android" {
		writeError(w, http.StatusBadRequest, "invalid_request", "platform must be android", map[string]string{"platform": "must be android"})
		return
	}
	device, err := h.Push.UpsertDevice(r.Context(), user.ID, push.Device{
		Token:      token,
		Platform:   platform,
		DeviceName: strings.TrimSpace(input.DeviceName),
		AppVersion: strings.TrimSpace(input.AppVersion),
	})
	if err != nil {
		h.recordAudit(r, audit.Event{Action: "push.device.register", EntityType: "push_device", Status: audit.StatusFailure,
			Summary: "tried to register a push device", Metadata: map[string]any{"platform": platform, "reason": "register failed"}})
		writeError(w, http.StatusInternalServerError, "internal_error", "The device could not be registered.", nil)
		return
	}
	// The FCM registration token is a credential and is never written to the audit log.
	h.recordAudit(r, audit.Event{Action: "push.device.register", EntityType: "push_device", EntityID: strconv.FormatInt(device.ID, 10),
		Summary: "registered a push device",
		Metadata: map[string]any{"device_id": device.ID, "platform": platform, "device_name": strings.TrimSpace(input.DeviceName),
			"app_version": strings.TrimSpace(input.AppVersion)}})
	writeJSON(w, http.StatusCreated, map[string]any{"data": map[string]any{"id": device.ID}})
}

// handleDeletePushDevice removes a token owned by the caller. Idempotent.
func (h *Handler) handleDeletePushDevice(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(w, r, &input); err != nil {
		return
	}
	token := strings.TrimSpace(input.Token)
	if token == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "token is required", map[string]string{"token": "required"})
		return
	}
	user := auth.UserFromContext(r.Context())
	if err := h.Push.DeleteDevice(r.Context(), user.ID, token); err != nil {
		h.recordAudit(r, audit.Event{Action: "push.device.delete", EntityType: "push_device", Status: audit.StatusFailure,
			Summary: "tried to remove a push device", Metadata: map[string]any{"reason": "delete failed"}})
		writeError(w, http.StatusInternalServerError, "internal_error", "The device could not be removed.", nil)
		return
	}
	h.recordAudit(r, audit.Event{Action: "push.device.delete", EntityType: "push_device",
		Summary: "removed a push device", Metadata: map[string]any{"reason": "user request"}})
	w.WriteHeader(http.StatusNoContent)
}

// handlePushTest sends a test notification to every registered device. Only an
// administrator may trigger it.
func (h *Handler) handlePushTest(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Role != "admin" {
		h.recordAudit(r, audit.Event{Action: "push.test", EntityType: "push_device", Status: audit.StatusDenied,
			Summary:  "a non-admin tried to send a test notification through the API",
			Metadata: map[string]any{"reason": "admin required"}})
		writeError(w, http.StatusForbidden, "forbidden", "Only an administrator can send a test notification.", nil)
		return
	}
	sent, failed, err := h.PushNotifier.Send(r.Context(), testNotification)
	if err != nil {
		h.recordAudit(r, audit.Event{Action: "push.test", EntityType: "push_device", Status: audit.StatusFailure,
			Summary:  "tried to send a test notification through the API",
			Metadata: map[string]any{"sent": sent, "failed": failed, "reason": "push unavailable"}})
		writeError(w, http.StatusConflict, "push_unavailable", err.Error(), nil)
		return
	}
	h.recordAudit(r, audit.Event{Action: "push.test", EntityType: "push_device",
		Summary: "sent a test notification through the API", Metadata: map[string]any{"sent": sent, "failed": failed}})
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]int{"sent": sent, "failed": failed}})
}
