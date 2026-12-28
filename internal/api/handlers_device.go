package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"boardgames/internal/audit"
	"boardgames/internal/auth"
	"boardgames/internal/observability"
)

// deviceStart begins a device authorization request for the Android companion.
// It is public because the app has no credential yet.
func (h *Handler) deviceStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	trusted := observability.ParseTrustedProxies(h.Config.TrustedProxies)
	ip := observability.RealIP(r, trusted)
	if h.deviceStartLimiter != nil && (!h.deviceStartBurst.Allow(ip, 5, time.Minute) || !h.deviceStartLimiter.Allow(ip, 10, time.Hour)) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many sign-in attempts. Try again later.", nil)
		return
	}
	var body struct {
		DeviceName string `json:"device_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid_request", "The request body must be a JSON object.", nil)
		return
	}
	deviceName := strings.TrimSpace(body.DeviceName)
	if len(deviceName) > 200 {
		deviceName = deviceName[:200]
	}
	if deviceName == "" {
		deviceName = strings.TrimSpace(r.UserAgent())
	}
	if deviceName == "" {
		deviceName = r.Host
	}
	authCtx := auth.WithAuditActor(r.Context(), h.Auth.ActorFromRequest(r))
	audit.MarkRecorded(r.Context())
	start, err := h.Auth.StartDeviceAuthorization(authCtx, ip, deviceName)
	if err != nil {
		serverError(w, "start device authorization", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"device_code":               start.DeviceCode,
		"user_code":                 start.UserCode,
		"verification_uri":          start.VerificationURI,
		"verification_uri_complete": start.VerificationURIComplete,
		"expires_in":                start.ExpiresIn,
		"interval":                  start.Interval,
	}})
}

// deviceToken polls for the outcome of a device authorization request. Once
// approved it returns a bearer session token exactly once.
func (h *Handler) deviceToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	trusted := observability.ParseTrustedProxies(h.Config.TrustedProxies)
	ip := observability.RealIP(r, trusted)
	if h.devicePollLimiter != nil && !h.devicePollLimiter.Allow(ip, 60, time.Minute) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "Too many polls. Try again shortly.", nil)
		return
	}
	var body struct {
		DeviceCode string `json:"device_code"`
	}
	if err := decodeJSON(w, r, &body); err != nil {
		return
	}
	if strings.TrimSpace(body.DeviceCode) == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "device_code is required.", map[string]string{"device_code": "required"})
		return
	}
	authCtx := auth.WithAuditActor(r.Context(), h.Auth.ActorFromRequest(r))
	audit.MarkRecorded(r.Context())
	token, err := h.Auth.PollDeviceAuthorization(authCtx, body.DeviceCode)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrDevicePending):
			w.Header().Set("Retry-After", "2")
			writeError(w, http.StatusBadRequest, "authorization_pending", "Waiting for approval in the browser.", nil)
		case errors.Is(err, auth.ErrDeviceDenied):
			writeError(w, http.StatusBadRequest, "access_denied", "The sign-in request was cancelled in the browser.", nil)
		case errors.Is(err, auth.ErrDeviceExpired):
			writeError(w, http.StatusBadRequest, "expired_token", "This sign-in request has expired. Start again.", nil)
		case errors.Is(err, auth.ErrDeviceInvalid):
			writeError(w, http.StatusBadRequest, "invalid_grant", "This sign-in request is invalid or was already used.", nil)
		default:
			serverError(w, "poll device authorization", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": map[string]any{
		"token":      token.Token,
		"token_type": "Bearer",
		"expires_in": int(h.Config.SessionTTL.Seconds()),
		"user": map[string]any{
			"id":         token.User.ID,
			"email":      token.User.Email,
			"name":       token.User.Name,
			"avatar_url": token.User.AvatarURL,
			"role":       token.User.Role,
		},
	}})
}
