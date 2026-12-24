package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"boardgames/internal/auth"
)

func TestDevicePageRedirectsUnauthenticatedToLoginWithNext(t *testing.T) {
	f := setupSettings(t)
	req := httptest.NewRequest(http.MethodGet, "/auth/device?code=K7M4QX", nil)
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("GET /auth/device unauthenticated = %d, want 303", rr.Code)
	}
	loc := rr.Header().Get("Location")
	if !strings.HasPrefix(loc, "/login?next=") {
		t.Fatalf("redirect = %q, want /login?next=...", loc)
	}
	next, err := url.QueryUnescape(strings.TrimPrefix(loc, "/login?next="))
	if err != nil {
		t.Fatal(err)
	}
	if next != "/auth/device?code=K7M4QX" {
		t.Fatalf("next = %q, want the device URL preserved", next)
	}
}

func TestDevicePageRendersManualEntryFormWithoutCode(t *testing.T) {
	f := setupSettings(t)
	rr := f.get(t, "/auth/device")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /auth/device without code = %d %s", rr.Code, rr.Body)
	}
	body := rr.Body.String()
	for _, want := range []string{`name="code"`, `maxlength="9"`, `autocomplete="off"`, `placeholder="ABC123"`, `action="/auth/device"`} {
		if !strings.Contains(body, want) {
			t.Errorf("manual entry page missing %q", want)
		}
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestDevicePageRendersPendingCode(t *testing.T) {
	f := setupSettings(t)
	start, err := f.auth.StartDeviceAuthorization(context.Background(), "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	if len(start.UserCode) != 6 {
		t.Fatalf("user code = %q, want 6 characters", start.UserCode)
	}
	rr := f.get(t, "/auth/device?code="+url.QueryEscape(start.UserCode))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET pending device page = %d %s", rr.Code, rr.Body)
	}
	body := rr.Body.String()
	for _, want := range []string{start.UserCode, "The Shelf Android", "203.0.113.4", f.owner.Email, "90 days", `name="csrf_token"`, `action="/auth/device/approve"`, `action="/auth/device/deny"`, `name="code"`, `maxlength="9"`} {
		if !strings.Contains(body, want) {
			t.Errorf("device page missing %q", want)
		}
	}
}

func TestDevicePageInvalidCodeIsFriendly(t *testing.T) {
	f := setupSettings(t)
	rr := f.get(t, "/auth/device?code=NOPE")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid code page = %d, want 400", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "not valid") {
		t.Errorf("invalid code page missing friendly copy: %s", body)
	}
	if strings.Contains(body, "panic") || strings.Contains(body, "goroutine") {
		t.Error("invalid code page leaked diagnostics")
	}
}

func TestDeviceApproveRequiresCSRFAndMarksApproved(t *testing.T) {
	f := setupSettings(t)
	start, err := f.auth.StartDeviceAuthorization(context.Background(), "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"code": {start.UserCode}, "csrf_token": {f.csrf}}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(f.cookie)
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d %s", rr.Code, rr.Body)
	}
	if loc := rr.Header().Get("Location"); !strings.HasPrefix(loc, "/auth/device?code=") {
		t.Fatalf("approve redirect = %q", loc)
	}
	// Without CSRF the request is refused and nothing is approved.
	start2, err := f.auth.StartDeviceAuthorization(context.Background(), "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	form = url.Values{"code": {start2.UserCode}}
	req = httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(f.cookie)
	rr = httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("approve without CSRF = %d, want 403", rr.Code)
	}
	req2, err := f.auth.GetDeviceRequest(context.Background(), start2.UserCode)
	if err != nil {
		t.Fatal(err)
	}
	if req2.State != "pending" {
		t.Fatalf("state without CSRF = %q, want pending", req2.State)
	}

	// The approved page shows success even after the app consumes the code.
	tok, err := f.auth.PollDeviceAuthorization(context.Background(), start.DeviceCode)
	if err != nil || tok.Token == "" {
		t.Fatalf("poll after approve: %v", err)
	}
	rr = f.get(t, "/auth/device?code="+url.QueryEscape(start.UserCode))
	if rr.Code != http.StatusOK {
		t.Fatalf("approved page = %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "You're signed in.") {
		t.Error("approved page missing success copy")
	}
}

func TestDeviceApproveAcceptsLowercaseAndSpaces(t *testing.T) {
	f := setupSettings(t)
	start, err := f.auth.StartDeviceAuthorization(context.Background(), "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	typed := strings.ToLower(start.UserCode[:3] + " " + start.UserCode[3:])
	form := url.Values{"code": {typed}, "csrf_token": {f.csrf}}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(f.cookie)
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("approve normalized code = %d %s", rr.Code, rr.Body)
	}
	req2, err := f.auth.GetDeviceRequest(context.Background(), start.UserCode)
	if err != nil {
		t.Fatal(err)
	}
	if req2.State != "approved" {
		t.Fatalf("state = %q, want approved", req2.State)
	}
}

func TestDeviceDenyCancelsPendingRequest(t *testing.T) {
	f := setupSettings(t)
	start, err := f.auth.StartDeviceAuthorization(context.Background(), "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"code": {start.UserCode}, "csrf_token": {f.csrf}}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/deny", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(f.cookie)
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("deny = %d %s", rr.Code, rr.Body)
	}
	if loc := rr.Header().Get("Location"); !strings.Contains(loc, "status=denied") {
		t.Fatalf("deny redirect = %q", loc)
	}
	req2, err := f.auth.GetDeviceRequest(context.Background(), start.UserCode)
	if err != nil {
		t.Fatal(err)
	}
	if req2.State != "denied" {
		t.Fatalf("state after deny = %q, want denied", req2.State)
	}
	if _, err := f.auth.PollDeviceAuthorization(context.Background(), start.DeviceCode); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("poll after deny = %v, want denied", err)
	}
	rr = f.get(t, "/auth/device?denied=1")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Sign-in cancelled") {
		t.Fatalf("denied page = %d", rr.Code)
	}
}

func TestDeviceJSONAliasesStartPollAndDeny(t *testing.T) {
	f := setupSettings(t)
	body, _ := json.Marshal(map[string]string{"device_name": "Living room TV"})
	req := httptest.NewRequest(http.MethodPost, "/auth/device/start", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /auth/device/start = %d %s", rr.Code, rr.Body)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var start struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &start); err != nil {
		t.Fatal(err)
	}
	if len(start.UserCode) != 6 || len(start.DeviceCode) < 32 {
		t.Fatalf("start payload = %+v", start)
	}
	// Pending poll returns the flat spec error.
	body, _ = json.Marshal(map[string]string{"device_code": start.DeviceCode})
	req = httptest.NewRequest(http.MethodPost, "/auth/device/poll", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), `"authorization_pending"`) {
		t.Fatalf("pending poll = %d %s", rr.Code, rr.Body)
	}
	if got := rr.Header().Get("Retry-After"); got != "2" {
		t.Errorf("Retry-After = %q, want 2", got)
	}
	// Approve through the signed-in browser handler, then poll for the token.
	form := url.Values{"code": {start.UserCode}, "csrf_token": {f.csrf}}
	req = httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(f.cookie)
	rr = httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d %s", rr.Code, rr.Body)
	}
	body, _ = json.Marshal(map[string]string{"device_code": start.DeviceCode})
	req = httptest.NewRequest(http.MethodPost, "/auth/device/poll", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr = httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("approved poll = %d %s", rr.Code, rr.Body)
	}
	var tok struct {
		Token     string `json:"token"`
		TokenType string `json:"token_type"`
		User      struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &tok); err != nil {
		t.Fatal(err)
	}
	if tok.Token == "" || tok.TokenType != "Bearer" {
		t.Fatalf("poll payload = %+v", tok)
	}
}

func TestDeviceApproveRequiresSignedInUser(t *testing.T) {
	f := setupSettings(t)
	form := url.Values{"code": {"K7M4QX"}, "csrf_token": {f.csrf}}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated approve = %d, want 401", rr.Code)
	}
}

func TestDeviceLabelRecognisesTheShelfApp(t *testing.T) {
	cases := []struct{ in, want string }{
		{"The Shelf Android", "The Shelf Android"},
		{"The Shelf Android 1.4.2", "The Shelf Android 1.4.2"},
		{"", "Unknown device"},
	}
	for _, tc := range cases {
		if got := deviceLabel(tc.in); got != tc.want {
			t.Errorf("deviceLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	long := "The Shelf " + strings.Repeat("x", 200)
	if got := deviceLabel(long); len(got) > 80 {
		t.Errorf("deviceLabel(long) length = %d, want <= 80", len(got))
	}
}

// Ensure the auth package's error sentinels still compile against the web
// handlers' expectations.
var _ = auth.ErrDeviceDenied
