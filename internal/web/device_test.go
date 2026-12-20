package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestDevicePageRedirectsUnauthenticatedToLoginWithNext(t *testing.T) {
	f := setupSettings(t)
	req := httptest.NewRequest(http.MethodGet, "/auth/device?code=ABCD-EFGH", nil)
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
	if next != "/auth/device?code=ABCD-EFGH" {
		t.Fatalf("next = %q, want the device URL preserved", next)
	}
}

func TestDevicePageRendersPendingCode(t *testing.T) {
	f := setupSettings(t)
	start, err := f.auth.StartDeviceAuthorization(context.Background(), "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	rr := f.get(t, "/auth/device?code="+url.QueryEscape(start.UserCode))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET pending device page = %d %s", rr.Code, rr.Body)
	}
	body := rr.Body.String()
	for _, want := range []string{start.UserCode, "The Shelf Android", f.owner.Email, "90 days", `name="csrf_token"`, `action="/auth/device/approve"`, `action="/auth/device/deny"`} {
		if !strings.Contains(body, want) {
			t.Errorf("device page missing %q", want)
		}
	}
}

func TestDevicePageInvalidCodeIsFriendly(t *testing.T) {
	f := setupSettings(t)
	rr := f.get(t, "/auth/device?code=NOPE-NOPE")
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
	if loc := rr.Header().Get("Location"); loc != "/auth/device?denied=1" {
		t.Fatalf("deny redirect = %q", loc)
	}
	if _, err := f.auth.GetDeviceRequest(context.Background(), start.UserCode); err == nil {
		t.Fatal("denied request still exists")
	}
	rr = f.get(t, "/auth/device?denied=1")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "Sign-in cancelled") {
		t.Fatalf("denied page = %d", rr.Code)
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
