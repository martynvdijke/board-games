package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"boardgames/internal/auth"
)

func (h *Handler) renderDevice(w http.ResponseWriter, r *http.Request, title string, status int, data deviceView) {
	p := h.page(r, title, "", nil)
	p.Data = data
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	h.render(w, r, "device.html", p)
}

type deviceView struct {
	State   string // pending, approved, denied, expired, invalid
	Code    string
	Device  string
	Email   string
	Message string
}

// deviceApprovalPage shows the browser half of the Android SSO device flow.
// The user must already be signed in; otherwise they are sent through login
// with the device URL preserved as the return target.
func (h *Handler) deviceApprovalPage(w http.ResponseWriter, r *http.Request) {
	a := auth.FromContext(r.Context())
	if a == nil || a.User == nil {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	data := deviceView{Email: a.User.Email}
	if r.URL.Query().Get("denied") == "1" {
		data.State = "denied"
		h.renderDevice(w, r, "Sign-in cancelled", http.StatusOK, data)
		return
	}
	rawCode := strings.TrimSpace(r.URL.Query().Get("code"))
	if rawCode == "" {
		data.State = "invalid"
		data.Message = "No sign-in code was given. Start again from The Shelf app."
		h.renderDevice(w, r, "Approve sign-in", http.StatusBadRequest, data)
		return
	}
	req, err := h.Auth.GetDeviceRequest(ctx, rawCode)
	if errors.Is(err, auth.ErrNotFound) {
		data.State = "invalid"
		data.Code = rawCode
		data.Message = "That sign-in code is not valid. Start again from The Shelf app."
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
	switch req.State {
	case "approved":
		data.State = "approved"
	case "expired":
		data.State = "expired"
		data.Message = "This sign-in request has expired. Start again from The Shelf app."
		w.WriteHeader(http.StatusBadRequest)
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
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := h.Auth.ApproveDeviceAuthorization(ctx, a.User.ID, code); err != nil {
		if errors.Is(err, auth.ErrNotFound) {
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
	http.Redirect(w, r, "/auth/device?code="+url.QueryEscape(code), http.StatusSeeOther)
}

// deviceDeny cancels a pending request so the app's poll keeps waiting until
// the request expires.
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
	if err := h.Auth.DenyDeviceAuthorization(ctx, a.User.ID, code); err != nil && !errors.Is(err, auth.ErrNotFound) {
		slog.Error("deny device authorization", "error", err)
		h.errorPage(w, r, http.StatusInternalServerError, "The sign-in request couldn't be cancelled", err)
		return
	}
	http.Redirect(w, r, "/auth/device?denied=1", http.StatusSeeOther)
}
