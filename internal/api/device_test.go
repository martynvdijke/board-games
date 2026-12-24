package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"boardgames/internal/db"
)

func TestAuthConfigReportsSSOAvailability(t *testing.T) {
	cases := []struct {
		name       string
		fake       bool
		issuer     string
		clientID   string
		wantEnable bool
	}{
		{name: "disabled", wantEnable: false},
		{name: "fake auth", fake: true, wantEnable: true},
		{name: "oidc configured", issuer: "https://id.example.com", clientID: "shelf", wantEnable: true},
		{name: "oidc issuer only", issuer: "https://id.example.com", wantEnable: false},
		{name: "oidc client only", clientID: "shelf", wantEnable: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := setupAPI(t)
			f.handler.Config.DevFakeAuth = tc.fake
			f.handler.Config.OIDCIssuer = tc.issuer
			f.handler.Config.OIDCClientID = tc.clientID
			rr := f.request(t, http.MethodGet, "/v1/auth/config", "", nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("auth config: %d %s", rr.Code, rr.Body)
			}
			sso := decode(t, rr)["data"].(map[string]any)["sso"].(map[string]any)
			if sso["enabled"] != tc.wantEnable {
				t.Errorf("sso.enabled = %v, want %v", sso["enabled"], tc.wantEnable)
			}
			// The demo shape stays present alongside sso.
			if _, ok := decode(t, rr)["data"].(map[string]any)["demo"]; !ok {
				t.Error("auth config lost the demo object")
			}
		})
	}
}

func TestDeviceStartIsPublicAndUncacheable(t *testing.T) {
	f := setupAPI(t)
	rr := f.request(t, http.MethodPost, "/v1/auth/device/start", "", map[string]string{"device_name": "The Shelf Android"})
	if rr.Code != http.StatusOK {
		t.Fatalf("device start = %d %s", rr.Code, rr.Body)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	data := decode(t, rr)["data"].(map[string]any)
	for _, key := range []string{"device_code", "user_code", "verification_uri", "verification_uri_complete", "expires_in", "interval"} {
		if _, ok := data[key]; !ok {
			t.Errorf("device start missing %q", key)
		}
	}
	if data["expires_in"].(float64) != 600 || data["interval"].(float64) != 2 {
		t.Errorf("expires_in=%v interval=%v", data["expires_in"], data["interval"])
	}
	if !strings.HasSuffix(data["verification_uri"].(string), "/auth/device") {
		t.Errorf("verification_uri = %v", data["verification_uri"])
	}
	if !strings.Contains(data["verification_uri_complete"].(string), "?code=") {
		t.Errorf("verification_uri_complete = %v", data["verification_uri_complete"])
	}

	// An empty body is accepted too.
	rr = f.request(t, http.MethodPost, "/v1/auth/device/start", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("device start without body = %d %s", rr.Code, rr.Body)
	}
}

func startDevice(t *testing.T, f *fixture) (deviceCode, userCode string) {
	t.Helper()
	rr := f.request(t, http.MethodPost, "/v1/auth/device/start", "", map[string]string{"device_name": "The Shelf Android"})
	if rr.Code != http.StatusOK {
		t.Fatalf("device start = %d %s", rr.Code, rr.Body)
	}
	data := decode(t, rr)["data"].(map[string]any)
	return data["device_code"].(string), data["user_code"].(string)
}

func TestDeviceTokenPendingThenApprovedIssuesBearerSession(t *testing.T) {
	f := setupAPI(t)
	deviceCode, userCode := startDevice(t, f)

	rr := f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": deviceCode})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("pending token = %d %s", rr.Code, rr.Body)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	errObj := decode(t, rr)["error"].(map[string]any)
	if errObj["code"] != "authorization_pending" {
		t.Errorf("pending code = %v, want authorization_pending", errObj["code"])
	}

	if err := f.handler.Auth.ApproveDeviceAuthorization(context.Background(), f.user.ID, userCode); err != nil {
		t.Fatal(err)
	}
	rr = f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": deviceCode})
	if rr.Code != http.StatusOK {
		t.Fatalf("approved token = %d %s", rr.Code, rr.Body)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	data := decode(t, rr)["data"].(map[string]any)
	token, _ := data["token"].(string)
	if token == "" || strings.HasPrefix(token, "bg_") {
		t.Fatalf("token = %q, want a non-bg_ session token", token)
	}
	if data["token_type"] != "Bearer" {
		t.Errorf("token_type = %v", data["token_type"])
	}
	if int(data["expires_in"].(float64)) != int(f.handler.Config.SessionTTL.Seconds()) {
		t.Errorf("expires_in = %v, want %d", data["expires_in"], int(f.handler.Config.SessionTTL.Seconds()))
	}
	user := data["user"].(map[string]any)
	if user["id"] != f.user.ID || user["email"] != f.user.Email {
		t.Errorf("user = %v", user)
	}

	// The bearer session authenticates /v1/me with read/write/trmnl scopes.
	me := f.request(t, http.MethodGet, "/v1/me", token, nil)
	if me.Code != http.StatusOK {
		t.Fatalf("GET /v1/me with device token = %d %s", me.Code, me.Body)
	}
	scopes := decode(t, me)["data"].(map[string]any)["scopes"].([]any)
	got := map[string]bool{}
	for _, s := range scopes {
		got[s.(string)] = true
	}
	for _, want := range []string{"read", "write", "trmnl"} {
		if !got[want] {
			t.Errorf("missing scope %q in %v", want, scopes)
		}
	}

	// Reusing the device code is rejected.
	again := f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": deviceCode})
	if again.Code != http.StatusBadRequest {
		t.Fatalf("reused device code = %d %s", again.Code, again.Body)
	}
	if code := decode(t, again)["error"].(map[string]any)["code"]; code != "invalid_grant" {
		t.Errorf("reused code error = %v, want invalid_grant", code)
	}
}

func TestDeviceTokenInvalidAndExpiredCodes(t *testing.T) {
	f := setupAPI(t)
	rr := f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": "nope"})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid token = %d %s", rr.Code, rr.Body)
	}
	if code := decode(t, rr)["error"].(map[string]any)["code"]; code != "invalid_grant" {
		t.Errorf("invalid error = %v, want invalid_grant", code)
	}

	rr = f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("missing device_code = %d %s", rr.Code, rr.Body)
	}
	if code := decode(t, rr)["error"].(map[string]any)["code"]; code != "invalid_request" {
		t.Errorf("missing code error = %v, want invalid_request", code)
	}

	deviceCode, _ := startDevice(t, f)
	if _, err := f.db.Exec(`UPDATE device_authorizations SET expires_at=?`, db.Timestamp(time.Now().UTC().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	rr = f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": deviceCode})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expired token = %d %s", rr.Code, rr.Body)
	}
	if code := decode(t, rr)["error"].(map[string]any)["code"]; code != "expired_token" {
		t.Errorf("expired error = %v, want expired_token", code)
	}
}

func TestDeviceSessionRevocationRejectsBearer(t *testing.T) {
	f := setupAPI(t)
	deviceCode, userCode := startDevice(t, f)
	if err := f.handler.Auth.ApproveDeviceAuthorization(context.Background(), f.user.ID, userCode); err != nil {
		t.Fatal(err)
	}
	rr := f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": deviceCode})
	if rr.Code != http.StatusOK {
		t.Fatalf("approved token = %d %s", rr.Code, rr.Body)
	}
	token := decode(t, rr)["data"].(map[string]any)["token"].(string)
	if me := f.request(t, http.MethodGet, "/v1/me", token, nil); me.Code != http.StatusOK {
		t.Fatalf("GET /v1/me = %d", me.Code)
	}
	if _, err := f.db.Exec(`DELETE FROM sessions`); err != nil {
		t.Fatal(err)
	}
	if me := f.request(t, http.MethodGet, "/v1/me", token, nil); me.Code != http.StatusUnauthorized {
		t.Fatalf("GET /v1/me after revoke = %d, want 401", me.Code)
	}
}

func TestDeviceTokenDeniedAndNormalizedCodes(t *testing.T) {
	f := setupAPI(t)
	deviceCode, userCode := startDevice(t, f)
	if len(userCode) != 6 {
		t.Fatalf("user_code = %q, want 6 characters", userCode)
	}
	if err := f.handler.Auth.DenyDeviceAuthorization(context.Background(), f.user.ID, userCode); err != nil {
		t.Fatal(err)
	}
	rr := f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": deviceCode})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("denied token = %d %s", rr.Code, rr.Body)
	}
	if code := decode(t, rr)["error"].(map[string]any)["code"]; code != "access_denied" {
		t.Errorf("denied error = %v, want access_denied", code)
	}

	// Approving with lowercase and spaced input matches the stored hash.
	deviceCode2, userCode2 := startDevice(t, f)
	messy := strings.ToLower(userCode2[:3] + " " + userCode2[3:])
	if err := f.handler.Auth.ApproveDeviceAuthorization(context.Background(), f.user.ID, messy); err != nil {
		t.Fatalf("approve normalized code: %v", err)
	}
	rr = f.request(t, http.MethodPost, "/v1/auth/device/token", "", map[string]string{"device_code": deviceCode2})
	if rr.Code != http.StatusOK {
		t.Fatalf("approved token = %d %s", rr.Code, rr.Body)
	}
}
