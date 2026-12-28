package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"boardgames/internal/audit"
	"boardgames/internal/auth"
	"boardgames/internal/observability"
	"boardgames/internal/ratelimit"
)

func (h *Handler) renderDevice(w http.ResponseWriter, r *http.Request, title string, status int, data deviceView) {
	w.Header().Set("Cache-Control", "no-store")
	p := h.page(r, title, "", nil)
	p.Data = data
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	h.render(w, r, "device.html", p)
}

type deviceView struct {
	State       string // pending, approved, denied, expired, invalid, or "" for the entry form
	Code        string
	Device      string
	Email       string
	IP          string
	RequestedAt string
	Message     string
}

// deviceApprovalPage shows the browser half of the device pairing flow. The
// user must already be signed in; otherwise they are sent through login with
// the device URL preserved as the return target. Without ?code= the page
// renders a manual code entry form.
func (h *Handler) deviceApprovalPage(w http.ResponseWriter, r *http.Request) {
	a := auth.FromContext(r.Context())
	if a == nil || a.User == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	q := r.URL.Query()
	data := deviceView{Email: a.User.Email}
	if q.Get("denied") == "1" || q.Get("status") == "denied" {
		data.State = "denied"
		data.Code = strings.TrimSpace(q.Get("code"))
		h.renderDevice(w, r, "Sign-in cancelled", http.StatusOK, data)
		return
	}
	rawCode := strings.TrimSpace(q.Get("code"))
	if rawCode == "" {
		// Manual entry: no code yet, show the form on a successful page.
		data.State = ""
		h.renderDevice(w, r, "Approve sign-in", http.StatusOK, data)
		return
	}
	req, err := h.Auth.GetDeviceRequest(ctx, rawCode)
	if errors.Is(err, auth.ErrNotFound) {
		data.State = "invalid"
		data.Code = rawCode
		data.Message = "That sign-in code is not valid. Check the code on your device and try again."
		h.renderDevice(w, r, "Approve sign-in", http.StatusBadRequest, data)
		return
	}
	if err != nil {
		slog.Error("lookup device request", "error", err)
		h.errorPage(w, r, http.StatusInternalServerError, "The sign-in request couldn't be checked", err)
		return
	}
	data.Code = req.UserCode
	data.Device = deviceLabel(req.Device)
	data.IP = req.IP
	if t, err := time.Parse(time.RFC3339, req.CreatedAt); err == nil {
		data.RequestedAt = t.UTC().Format("2 Jan 2006 15:04 UTC")
	}
	switch req.State {
	case "approved":
		data.State = "approved"
	case "denied":
		data.State = "denied"
	case "expired":
		data.State = "expired"
		data.Message = "This sign-in request has expired. Start again from The Shelf app."
		h.renderDevice(w, r, "Approve sign-in", http.StatusBadRequest, data)
		return
	default:
		data.State = "pending"
	}
	h.renderDevice(w, r, "Approve sign-in", http.StatusOK, data)
}

// deviceApprove binds a pending request to the signed-in user and sends them
// back to the status page.
func (h *Handler) deviceApprove(w http.ResponseWriter, r *http.Request) {
	a := auth.FromContext(r.Context())
	if a == nil || a.User == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	attemptKey := a.User.ID + "|" + observability.RealIP(r, observability.ParseTrustedProxies(h.Config.TrustedProxies))
	h.deviceLimitMu.Lock()
	if h.deviceFails == nil {
		h.deviceFails = newAttemptLimiter(10, 15*time.Minute)
	}
	fails := h.deviceFails
	h.deviceLimitMu.Unlock()
	if fails.Blocked(attemptKey) {
		w.Header().Set("Retry-After", "900")
		http.Error(w, "Too many failed approval attempts. Try again later.", http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	ctx = auth.WithAuditActor(ctx, h.Auth.ActorFromRequest(r))
	audit.MarkRecorded(r.Context())
	if err := h.Auth.ApproveDeviceAuthorization(ctx, a.User.ID, code); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			fails.RecordFailure(attemptKey)
			data := deviceView{
				State:   "invalid",
				Code:    code,
				Email:   a.User.Email,
				Message: "This sign-in request is no longer valid. It may have expired, been cancelled, or already been approved by another account.",
			}
			h.renderDevice(w, r, "Approve sign-in", http.StatusBadRequest, data)
			return
		}
		slog.Error("approve device authorization", "error", err)
		h.errorPage(w, r, http.StatusInternalServerError, "The sign-in request couldn't be approved", err)
		return
	}
	http.Redirect(w, r, "/auth/device?code="+url.QueryEscape(code)+"&status=approved", http.StatusSeeOther)
}

// deviceDeny cancels a pending request so the app's poll reports access_denied.
func (h *Handler) deviceDeny(w http.ResponseWriter, r *http.Request) {
	a := auth.FromContext(r.Context())
	if a == nil || a.User == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	code := strings.TrimSpace(r.FormValue("code"))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	ctx = auth.WithAuditActor(ctx, h.Auth.ActorFromRequest(r))
	audit.MarkRecorded(r.Context())
	if err := h.Auth.DenyDeviceAuthorization(ctx, a.User.ID, code); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
			data := deviceView{
				State:   "invalid",
				Code:    code,
				Email:   a.User.Email,
				Message: "This sign-in request is no longer valid. It may have expired, been cancelled, or already been approved.",
			}
			h.renderDevice(w, r, "Approve sign-in", http.StatusBadRequest, data)
			return
		}
		slog.Error("deny device authorization", "error", err)
		h.errorPage(w, r, http.StatusInternalServerError, "The sign-in request couldn't be cancelled", err)
		return
	}
	http.Redirect(w, r, "/auth/device?code="+url.QueryEscape(code)+"&status=denied", http.StatusSeeOther)
}

// deviceStartJSON is the spec-shaped public JSON alias at
// POST /auth/device/start. It shares the same service as the /api/v1 route.
func (h *Handler) deviceStartJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	trusted := observability.ParseTrustedProxies(h.Config.TrustedProxies)
	ip := observability.RealIP(r, trusted)
	if !h.deviceStartLimiter().Allow(ip+"|h", 10, time.Hour) || !h.deviceStartLimiter().Allow(ip+"|m", 5, time.Minute) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited", "error_description": "Too many sign-in attempts. Try again later."})
		return
	}
	var body struct {
		DeviceName string `json:"device_name"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "The request body must be a JSON object."})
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
	startCtx := auth.WithAuditActor(r.Context(), h.Auth.ActorFromRequest(r))
	audit.MarkRecorded(r.Context())
	start, err := h.Auth.StartDeviceAuthorization(startCtx, ip, deviceName)
	if err != nil {
		slog.Error("start device authorization", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error", "error_description": "Could not start sign-in."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code":               start.DeviceCode,
		"user_code":                 start.UserCode,
		"verification_uri":          start.VerificationURI,
		"verification_uri_complete": start.VerificationURIComplete,
		"expires_in":                start.ExpiresIn,
		"interval":                  start.Interval,
	})
}

// devicePollJSON is the spec-shaped public JSON alias at
// POST /auth/device/poll.
func (h *Handler) devicePollJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	trusted := observability.ParseTrustedProxies(h.Config.TrustedProxies)
	ip := observability.RealIP(r, trusted)
	if !h.devicePollLimiter().Allow(ip, 60, time.Minute) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "rate_limited", "error_description": "Too many polls. Try again shortly."})
		return
	}
	var body struct {
		DeviceCode string `json:"device_code"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "The request body must be a JSON object."})
		return
	}
	if strings.TrimSpace(body.DeviceCode) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request", "error_description": "device_code is required."})
		return
	}
	pollCtx := auth.WithAuditActor(r.Context(), h.Auth.ActorFromRequest(r))
	audit.MarkRecorded(r.Context())
	token, err := h.Auth.PollDeviceAuthorization(pollCtx, body.DeviceCode)
	if err != nil {
		status := http.StatusBadRequest
		payload := map[string]any{}
		switch {
		case errors.Is(err, auth.ErrDevicePending):
			w.Header().Set("Retry-After", "2")
			payload = map[string]any{"error": "authorization_pending", "error_description": "Waiting for approval in the browser."}
		case errors.Is(err, auth.ErrDeviceDenied):
			payload = map[string]any{"error": "access_denied", "error_description": "The sign-in request was cancelled in the browser."}
		case errors.Is(err, auth.ErrDeviceExpired):
			payload = map[string]any{"error": "expired_token", "error_description": "This sign-in request has expired. Start again."}
		case errors.Is(err, auth.ErrDeviceInvalid):
			payload = map[string]any{"error": "invalid_grant", "error_description": "This sign-in request is invalid or was already used."}
		default:
			slog.Error("poll device authorization", "error", err)
			status = http.StatusInternalServerError
			payload = map[string]any{"error": "server_error", "error_description": "Something went wrong on our side."}
		}
		writeJSON(w, status, payload)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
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
	})
}

// attemptLimiter counts failed attempts per key within a sliding window.
type attemptLimiter struct {
	mu     chan struct{}
	limit  int
	window time.Duration
	events map[string][]time.Time
}

func newAttemptLimiter(limit int, window time.Duration) *attemptLimiter {
	ch := make(chan struct{}, 1)
	ch <- struct{}{}
	return &attemptLimiter{mu: ch, limit: limit, window: window, events: map[string][]time.Time{}}
}

func (l *attemptLimiter) lock()   { <-l.mu }
func (l *attemptLimiter) unlock() { l.mu <- struct{}{} }

func (l *attemptLimiter) pruneLocked(key string, now time.Time) {
	cutoff := now.Add(-l.window)
	events := l.events[key]
	keep := events[:0]
	for _, t := range events {
		if t.After(cutoff) {
			keep = append(keep, t)
		}
	}
	l.events[key] = keep
}

func (l *attemptLimiter) Blocked(key string) bool {
	l.lock()
	defer l.unlock()
	now := time.Now()
	l.pruneLocked(key, now)
	return len(l.events[key]) >= l.limit
}

func (l *attemptLimiter) RecordFailure(key string) {
	l.lock()
	defer l.unlock()
	now := time.Now()
	l.pruneLocked(key, now)
	l.events[key] = append(l.events[key], now)
}

func (h *Handler) deviceStartLimiter() *ratelimit.Limiter {
	h.deviceLimitMu.Lock()
	defer h.deviceLimitMu.Unlock()
	if h.deviceStartLim == nil {
		h.deviceStartLim = ratelimit.New()
	}
	return h.deviceStartLim
}

func (h *Handler) devicePollLimiter() *ratelimit.Limiter {
	h.deviceLimitMu.Lock()
	defer h.deviceLimitMu.Unlock()
	if h.devicePollLim == nil {
		h.devicePollLim = ratelimit.New()
	}
	return h.devicePollLim
}
