package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"boardgames/internal/config"
	"boardgames/internal/db"
)

func testManager(t *testing.T) (*Manager, *User) {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Env = "test"
	cfg.SessionSecret = "test-secret"
	database, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	m := New(database, cfg)
	u, err := m.UpsertUser(context.Background(), "owner@example.com", "Owner", "", true)
	if err != nil {
		t.Fatal(err)
	}
	return m, u
}

func TestUpsertFirstUserIsAdmin(t *testing.T) {
	m, u := testManager(t)
	if u.Role != "admin" {
		t.Fatalf("expected admin, got %s", u.Role)
	}
	u2, err := m.UpsertUser(context.Background(), "second@example.com", "Second", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if u2.Role != "member" {
		t.Fatalf("expected member, got %s", u2.Role)
	}
}

func TestAllowlist(t *testing.T) {
	cfg, _ := config.Load()
	cfg.AllowedEmails = []string{"owner@example.com"}
	database, _ := db.OpenMemory(context.Background())
	defer database.Close()
	m := New(database, cfg)
	if _, err := m.UpsertUser(context.Background(), "other@example.com", "Other", "", true); err != ErrForbidden {
		t.Fatalf("expected forbidden, got %v", err)
	}
	if _, err := m.UpsertUser(context.Background(), "OWNER@example.com", "Owner", "", true); err != nil {
		t.Fatalf("expected allowed, got %v", err)
	}
}

func TestSessionAndCSRF(t *testing.T) {
	m, u := testManager(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	if err := m.StartSession(rec, req, u.ID); err != nil {
		t.Fatal(err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("no session cookie")
	}
	cookie := cookies[0]
	if !cookie.HttpOnly {
		t.Fatal("session cookie must be HttpOnly")
	}

	protected := m.LoadSession(m.RequireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))

	// Missing CSRF token on an unsafe request.
	bad := httptest.NewRequest(http.MethodPost, "http://localhost/plays", nil)
	bad.AddCookie(cookie)
	rr := httptest.NewRecorder()
	protected.ServeHTTP(rr, bad)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF, got %d", rr.Code)
	}

	// Load a valid CSRF token through a GET.
	get := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	get.AddCookie(cookie)
	gr := httptest.NewRecorder()
	var csrf string
	reader := m.LoadSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := FromContext(r.Context()); a != nil {
			csrf = a.CSRFToken
		}
	}))
	reader.ServeHTTP(gr, get)
	if csrf == "" {
		t.Fatal("no CSRF token in session")
	}

	ok := httptest.NewRequest(http.MethodPost, "http://localhost/plays", strings.NewReader(url.Values{"csrf_token": {csrf}}.Encode()))
	ok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ok.AddCookie(cookie)
	orr := httptest.NewRecorder()
	protected.ServeHTTP(orr, ok)
	if orr.Code != http.StatusNoContent {
		t.Fatalf("expected 204 with CSRF, got %d", orr.Code)
	}
}

func TestBearerBypassesCSRF(t *testing.T) {
	m, u := testManager(t)
	raw, _, err := m.CreateToken(context.Background(), u.ID, "test", []string{"read", "write"})
	if err != nil {
		t.Fatal(err)
	}
	called := false
	handler := m.AuthenticateBearer(m.LoadSession(m.RequireCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if !HasScope(r.Context(), "write") {
			t.Error("write scope missing")
		}
		w.WriteHeader(http.StatusOK)
	}))))
	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/plays", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+raw)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if !called || rr.Code != http.StatusOK {
		t.Fatalf("bearer request failed: called=%v status=%d body=%s", called, rr.Code, rr.Body.String())
	}
}

func TestExpiredSession(t *testing.T) {
	m, u := testManager(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := m.StartSession(rec, req, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec(`UPDATE sessions SET expires_at=?`, db.Now()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(rec.Result().Cookies()[0])
	rr := httptest.NewRecorder()
	m.LoadSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if FromContext(r.Context()) != nil {
			t.Error("expired session should not authenticate")
		}
	})).ServeHTTP(rr, r)
	var remaining int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("expired session row remaining = %d, want 0", remaining)
	}
}

func TestSessionSlidingExpiration(t *testing.T) {
	m, u := testManager(t)
	m.cfg.SessionTTL = 90 * 24 * time.Hour
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := m.StartSession(rec, req, u.ID); err != nil {
		t.Fatal(err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("no session cookie")
	}
	cookie := cookies[0]

	// Fresh login cookie carries the full configured TTL.
	if cookie.MaxAge != int(m.cfg.SessionTTL.Seconds()) {
		t.Fatalf("cookie MaxAge = %d, want %d", cookie.MaxAge, int(m.cfg.SessionTTL.Seconds()))
	}
	if d := time.Until(cookie.Expires); d < m.cfg.SessionTTL-time.Minute || d > m.cfg.SessionTTL+time.Minute {
		t.Fatalf("cookie Expires is %s away, want about %s", d, m.cfg.SessionTTL)
	}

	// Put the session inside the second half of its lifetime.
	tokenHash := hashToken(cookie.Value)
	nearExpiry := time.Now().UTC().Add(30 * 24 * time.Hour)
	if _, err := m.db.Exec(`UPDATE sessions SET expires_at=?, last_seen_at=? WHERE token_hash=?`,
		db.Timestamp(nearExpiry), db.Timestamp(time.Now().UTC().Add(-48*time.Hour)), tokenHash); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(cookie)
	rr := httptest.NewRecorder()
	authenticated := false
	m.LoadSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authenticated = FromContext(r.Context()) != nil
	})).ServeHTTP(rr, r)
	if !authenticated {
		t.Fatal("valid session should authenticate")
	}

	var storedExpires, storedSeen string
	if err := m.db.QueryRow(`SELECT expires_at, last_seen_at FROM sessions WHERE token_hash=?`, tokenHash).
		Scan(&storedExpires, &storedSeen); err != nil {
		t.Fatal(err)
	}
	exp, err := time.Parse(time.RFC3339, storedExpires)
	if err != nil {
		t.Fatalf("parse stored expires_at: %v", err)
	}
	wantExpiry := time.Now().UTC().Add(m.cfg.SessionTTL)
	if diff := exp.Sub(wantExpiry); diff < -5*time.Second || diff > 5*time.Second {
		t.Fatalf("slid expires_at = %s, want about %s (diff %s)", exp, wantExpiry, diff)
	}
	seen, err := time.Parse(time.RFC3339, storedSeen)
	if err != nil {
		t.Fatalf("parse stored last_seen_at: %v", err)
	}
	if time.Since(seen) > 5*time.Second {
		t.Fatalf("last_seen_at = %s, want recent", seen)
	}

	// The browser cookie is refreshed to match the slid session.
	var refreshed *http.Cookie
	for _, c := range rr.Result().Cookies() {
		if c.Name == SessionCookie {
			refreshed = c
		}
	}
	if refreshed == nil {
		t.Fatal("sliding session did not refresh the cookie")
	}
	if refreshed.Value != cookie.Value {
		t.Fatal("refreshed cookie changed the session token")
	}
	if refreshed.MaxAge != int(m.cfg.SessionTTL.Seconds()) {
		t.Fatalf("refreshed MaxAge = %d, want %d", refreshed.MaxAge, int(m.cfg.SessionTTL.Seconds()))
	}
	if d := time.Until(refreshed.Expires); d < m.cfg.SessionTTL-time.Minute || d > m.cfg.SessionTTL+time.Minute {
		t.Fatalf("refreshed Expires is %s away, want about %s", d, m.cfg.SessionTTL)
	}
}

func TestSessionNotExtendedInFirstHalf(t *testing.T) {
	m, u := testManager(t)
	m.cfg.SessionTTL = 90 * 24 * time.Hour
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := m.StartSession(rec, req, u.ID); err != nil {
		t.Fatal(err)
	}
	cookie := rec.Result().Cookies()[0]
	tokenHash := hashToken(cookie.Value)
	originalExpiry := db.Timestamp(time.Now().UTC().Add(60 * 24 * time.Hour))
	if _, err := m.db.Exec(`UPDATE sessions SET expires_at=? WHERE token_hash=?`, originalExpiry, tokenHash); err != nil {
		t.Fatal(err)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(cookie)
	rr := httptest.NewRecorder()
	authenticated := false
	m.LoadSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authenticated = FromContext(r.Context()) != nil
	})).ServeHTTP(rr, r)
	if !authenticated {
		t.Fatal("valid session should authenticate")
	}
	var storedExpires string
	if err := m.db.QueryRow(`SELECT expires_at FROM sessions WHERE token_hash=?`, tokenHash).Scan(&storedExpires); err != nil {
		t.Fatal(err)
	}
	if storedExpires != originalExpiry {
		t.Fatalf("expires_at = %s, want unchanged %s", storedExpires, originalExpiry)
	}
	if rr.Header().Get("Set-Cookie") != "" {
		t.Fatalf("session in its first half should not refresh the cookie, got %q", rr.Header().Get("Set-Cookie"))
	}
}

func TestRevokedToken(t *testing.T) {
	m, u := testManager(t)
	raw, token, err := m.CreateToken(context.Background(), u.ID, "test", []string{"read"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RevokeToken(context.Background(), u.ID, token.ID); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	rr := httptest.NewRecorder()
	m.AuthenticateBearer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("revoked token authenticated")
	})).ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rr.Code)
	}
}

func TestCallbackRejectsMissingState(t *testing.T) {
	m, _ := testManager(t)
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?code=abc&state=forged", nil)
	rec := httptest.NewRecorder()
	m.Callback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestCallbackRejectsMismatchedState(t *testing.T) {
	m, _ := testManager(t)
	stateRec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
	if err := m.writeStateCookie(stateRec, statePayload{State: "expected", Verifier: "verifier", Nonce: "nonce", Expires: time.Now().Add(time.Minute).Unix()}); err != nil {
		t.Fatal(err)
	}
	cookies := stateRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("no state cookie")
	}
	req.AddCookie(cookies[0])
	req.URL = mustURL(t, "/auth/callback?code=abc&state=forged")
	rec := httptest.NewRecorder()
	m.Callback(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestFirstUserOnboardingCreatesAdminSettings(t *testing.T) {
	m, u := testManager(t)
	if u.Role != "admin" {
		t.Fatalf("expected first user to be admin, got %s", u.Role)
	}
	if u.LastLoginAt == "" {
		t.Fatal("first sign-in should set last_login_at")
	}

	var theme, timezone string
	var enabled, interval int
	if err := m.db.QueryRow(`SELECT theme, timezone, bgg_sync_enabled, bgg_sync_interval_seconds FROM user_settings WHERE user_id=?`, u.ID).
		Scan(&theme, &timezone, &enabled, &interval); err != nil {
		t.Fatalf("onboarding should create user_settings: %v", err)
	}
	if theme != "system" {
		t.Errorf("expected system theme, got %q", theme)
	}
	if timezone == "" {
		t.Error("expected a timezone default")
	}
	if enabled != 1 || interval != 21600 {
		t.Errorf("expected sync enabled every 6h, got enabled=%d interval=%d", enabled, interval)
	}

	settings, err := m.Settings(context.Background(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if settings.BGGUsername != "" || settings.Theme != "system" || !settings.SyncEnabled {
		t.Fatalf("unexpected onboarding defaults: %+v", settings)
	}
}

func TestSecondUserOnboardingIsMemberWithOwnSettings(t *testing.T) {
	m, first := testManager(t)
	second, err := m.UpsertUser(context.Background(), "Partner@Example.com", "Sam", "https://example.com/sam.png", true)
	if err != nil {
		t.Fatal(err)
	}
	if second.Role != "member" {
		t.Fatalf("expected member, got %s", second.Role)
	}
	if second.Email != "partner@example.com" {
		t.Fatalf("expected normalized email, got %s", second.Email)
	}
	if second.ID == first.ID {
		t.Fatal("second user reused the first user's ID")
	}
	var count int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM user_settings WHERE user_id=?`, second.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected one settings row for second user, got %d", count)
	}
	var firstSettings int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM user_settings WHERE user_id=?`, first.ID).Scan(&firstSettings); err != nil {
		t.Fatal(err)
	}
	if firstSettings != 1 {
		t.Fatalf("first user settings changed: %d", firstSettings)
	}
}

func TestRepeatSignInPreservesRoleAndPreferences(t *testing.T) {
	m, u := testManager(t)
	if _, err := m.db.Exec(`UPDATE user_settings SET theme='dark', bgg_username='alexplays' WHERE user_id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec(`UPDATE users SET avatar_url='https://example.com/owner.png' WHERE id=?`, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := m.EnsureSettings(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}

	again, err := m.UpsertUser(context.Background(), "OWNER@example.com", "Alex Updated", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != u.ID {
		t.Fatal("repeat sign-in created a new account")
	}
	if again.Role != "admin" {
		t.Fatalf("repeat sign-in changed role to %s", again.Role)
	}
	if again.Name != "Alex Updated" {
		t.Fatalf("expected updated display name, got %q", again.Name)
	}
	if again.AvatarURL != "https://example.com/owner.png" {
		t.Fatalf("empty repeat-login avatar erased the existing one: %q", again.AvatarURL)
	}

	settings, err := m.Settings(context.Background(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Theme != "dark" || settings.BGGUsername != "alexplays" {
		t.Fatalf("repeat sign-in overwrote preferences: %+v", settings)
	}
	var users, settingsRows int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM user_settings`).Scan(&settingsRows); err != nil {
		t.Fatal(err)
	}
	if users != 1 || settingsRows != 1 {
		t.Fatalf("expected one user and one settings row, got users=%d settings=%d", users, settingsRows)
	}
}

func TestAllowlistRequiresVerifiedDomainEmail(t *testing.T) {
	cfg, _ := config.Load()
	cfg.AllowedDomains = []string{"@example.com"}
	database, _ := db.OpenMemory(context.Background())
	defer database.Close()
	m := New(database, cfg)

	if _, err := m.UpsertUser(context.Background(), "person@example.com", "Person", "", false); err != ErrForbidden {
		t.Fatalf("expected unverified domain email to be rejected, got %v", err)
	}
	if _, err := m.UpsertUser(context.Background(), "person@example.com", "Person", "", true); err != nil {
		t.Fatalf("expected verified domain email to be allowed, got %v", err)
	}
	if _, err := m.UpsertUser(context.Background(), "person@other.test", "Person", "", true); err != ErrForbidden {
		t.Fatalf("expected outside domain to be rejected, got %v", err)
	}
}

func TestFakeAuthLoginOnboardsAdmin(t *testing.T) {
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Env = "test"
	cfg.SessionSecret = "test-secret"
	cfg.DevFakeAuth = true
	cfg.DevFakeEmail = "new-owner@example.com"
	cfg.DevFakeName = "New Owner"
	database, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	m := New(database, cfg)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/auth/login?next=/settings", nil)
	m.Login(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected redirect, got %d: %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/settings" {
		t.Fatalf("expected safe return-to, got %q", loc)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("login did not create a session")
	}

	var got *User
	load := m.LoadSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = UserFromContext(r.Context())
	}))
	sessionReq := httptest.NewRequest(http.MethodGet, "/", nil)
	sessionReq.AddCookie(cookies[0])
	load.ServeHTTP(httptest.NewRecorder(), sessionReq)
	if got == nil {
		t.Fatal("login session did not authenticate")
	}
	if got.Email != "new-owner@example.com" || got.Role != "admin" {
		t.Fatalf("unexpected onboarded user: %+v", got)
	}
	if _, err := m.Settings(context.Background(), got.ID); err != nil {
		t.Fatalf("onboarded user has no usable settings: %v", err)
	}
}

func TestEnsureAdminLeavesEmptyInstanceAlone(t *testing.T) {
	cfg, _ := config.Load()
	cfg.Env = "test"
	database, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	promoted, err := New(database, cfg).EnsureAdmin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if promoted != "" {
		t.Fatalf("promoted %q on an empty instance", promoted)
	}
}

func TestEnsureAdminLeavesExistingAdminAlone(t *testing.T) {
	m, u := testManager(t)
	if _, err := m.UpsertUser(context.Background(), "second@example.com", "Second", "", true); err != nil {
		t.Fatal(err)
	}
	promoted, err := m.EnsureAdmin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if promoted != "" {
		t.Fatalf("promoted %q while an admin existed", promoted)
	}
	var role string
	if err := m.db.QueryRow(`SELECT role FROM users WHERE id=?`, u.ID).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role != "admin" {
		t.Fatalf("existing admin role = %q", role)
	}
}

func TestEnsureAdminPromotesOldestMember(t *testing.T) {
	cfg, _ := config.Load()
	cfg.Env = "test"
	database, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, row := range []struct{ id, email, created string }{
		{"newer", "newer@example.com", "2026-02-01T00:00:00Z"},
		{"older", "older@example.com", "2026-01-01T00:00:00Z"},
	} {
		if _, err := database.Exec(`INSERT INTO users(id,email,name,role,created_at,updated_at) VALUES(?,?,'', 'member',?,?)`,
			row.id, row.email, row.created, row.created); err != nil {
			t.Fatal(err)
		}
	}
	promoted, err := New(database, cfg).EnsureAdmin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if promoted != "older" {
		t.Fatalf("promoted %q, want the oldest account", promoted)
	}
	var admins int
	if err := database.QueryRow(`SELECT COUNT(*) FROM users WHERE role='admin'`).Scan(&admins); err != nil {
		t.Fatal(err)
	}
	if admins != 1 {
		t.Fatalf("admins = %d, want 1", admins)
	}
}

// startTestSession creates a session for userID with the given client details
// and returns the derived public identifier and stored token hash.
func startTestSession(t *testing.T, m *Manager, userID, ip, ua string) (id, tokenHash string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = ip
	req.Header.Set("User-Agent", ua)
	rec := httptest.NewRecorder()
	if err := m.StartSession(rec, req, userID); err != nil {
		t.Fatal(err)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie {
			tokenHash = hashToken(c.Value)
			return SessionID(tokenHash), tokenHash
		}
	}
	t.Fatal("session cookie was not set")
	return "", ""
}

func TestListSessionsScopesToUserAndOrdersByActivity(t *testing.T) {
	m, owner := testManager(t)
	other, err := m.UpsertUser(context.Background(), "other@example.com", "Other", "", true)
	if err != nil {
		t.Fatal(err)
	}
	chromeID, chromeHash := startTestSession(t, m, owner.ID, "203.0.113.4:5000", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36")
	safariID, safariHash := startTestSession(t, m, owner.ID, "198.51.100.9:6000", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1")
	startTestSession(t, m, other.ID, "192.0.2.7:7000", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Firefox/127.0")

	// Safari was active more recently than Chrome.
	if _, err := m.db.Exec(`UPDATE sessions SET last_seen_at=? WHERE token_hash=?`, "2026-03-02T10:00:00Z", safariHash); err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec(`UPDATE sessions SET last_seen_at=? WHERE token_hash=?`, "2026-03-01T10:00:00Z", chromeHash); err != nil {
		t.Fatal(err)
	}

	sessions, err := m.ListSessions(context.Background(), owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %d, want 2 (the other user's row must be excluded)", len(sessions))
	}
	if sessions[0].ID != safariID || sessions[1].ID != chromeID {
		t.Fatalf("order = [%s %s], want newest activity first [%s %s]", sessions[0].ID, sessions[1].ID, safariID, chromeID)
	}
	if sessions[0].UserAgent == "" || sessions[0].IP != "198.51.100.9:6000" {
		t.Fatalf("session metadata missing: %+v", sessions[0])
	}
	if sessions[0].ID == sessions[0].UserAgent || sessions[0].ID == "" {
		t.Fatalf("session ID must be derived, got %q", sessions[0].ID)
	}
}

func TestRevokeSessionOnlyDeletesOwnedRow(t *testing.T) {
	m, owner := testManager(t)
	other, err := m.UpsertUser(context.Background(), "other@example.com", "Other", "", true)
	if err != nil {
		t.Fatal(err)
	}
	ownedID, _ := startTestSession(t, m, owner.ID, "203.0.113.4:5000", "Chrome")
	otherID, otherHash := startTestSession(t, m, other.ID, "192.0.2.7:7000", "Firefox")

	if err := m.RevokeSession(context.Background(), owner.ID, otherID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoking another user's session = %v, want ErrNotFound", err)
	}
	var remaining int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash=?`, otherHash).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatal("another user's session must survive the failed revoke")
	}

	if err := m.RevokeSession(context.Background(), owner.ID, "does-not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session = %v, want ErrNotFound", err)
	}

	if err := m.RevokeSession(context.Background(), owner.ID, ownedID); err != nil {
		t.Fatal(err)
	}
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id=?`, owner.ID).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("owned sessions remaining = %d, want 0", remaining)
	}
}

func TestDeviceAuthorizationStartShapeAndHashedStorage(t *testing.T) {
	m, _ := testManager(t)
	ctx := context.Background()
	start, err := m.StartDeviceAuthorization(ctx, strings.Repeat("1", 150), strings.Repeat("d", 400))
	if err != nil {
		t.Fatal(err)
	}
	if start.DeviceCode == "" || len(start.DeviceCode) < 32 {
		t.Fatalf("device code too short: %q", start.DeviceCode)
	}
	if len(start.UserCode) != 6 {
		t.Fatalf("user code shape = %q, want 6 characters without a dash", start.UserCode)
	}
	for _, r := range start.UserCode {
		if !strings.ContainsRune(deviceUserCodeAlphabet, r) {
			t.Fatalf("user code %q uses a character outside the pairing alphabet", start.UserCode)
		}
	}
	if start.ExpiresIn != 600 || start.Interval != 2 {
		t.Fatalf("expires_in=%d interval=%d, want 600/2", start.ExpiresIn, start.Interval)
	}
	wantURI := strings.TrimRight(m.cfg.BaseURL, "/") + "/auth/device"
	if start.VerificationURI != wantURI {
		t.Fatalf("verification_uri = %q, want %q", start.VerificationURI, wantURI)
	}
	if start.VerificationURIComplete != wantURI+"?code="+url.QueryEscape(start.UserCode) {
		t.Fatalf("verification_uri_complete = %q", start.VerificationURIComplete)
	}
	var storedHash, expiresAt, ip, ua string
	if err := m.db.QueryRow(`SELECT device_code_hash,expires_at,ip,user_agent FROM device_authorizations WHERE user_code=?`, hashToken(start.UserCode)).
		Scan(&storedHash, &expiresAt, &ip, &ua); err != nil {
		t.Fatal(err)
	}
	if storedHash != hashToken(start.DeviceCode) {
		t.Fatal("stored hash does not match hashToken(device code)")
	}
	if storedHash == start.DeviceCode {
		t.Fatal("raw device code was stored")
	}
	exp, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(exp); d < DeviceCodeTTL-time.Minute || d > DeviceCodeTTL+time.Minute {
		t.Fatalf("expires_at is %s away, want about %s", d, DeviceCodeTTL)
	}
	if len(ip) != 100 || len(ua) != 300 {
		t.Fatalf("truncation ip=%d ua=%d, want 100/300", len(ip), len(ua))
	}
}

func approveAndPollToken(t *testing.T, m *Manager, userID string) *DeviceToken {
	t.Helper()
	ctx := context.Background()
	start, err := m.StartDeviceAuthorization(ctx, "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ApproveDeviceAuthorization(ctx, userID, start.UserCode); err != nil {
		t.Fatal(err)
	}
	tok, err := m.PollDeviceAuthorization(ctx, start.DeviceCode)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestDeviceAuthorizationApproveAndPollIssuesSessionBearer(t *testing.T) {
	m, u := testManager(t)
	m.cfg.SessionTTL = 90 * 24 * time.Hour
	ctx := context.Background()
	start, err := m.StartDeviceAuthorization(ctx, "203.0.113.4", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	// Pending polls report pending.
	if _, err := m.PollDeviceAuthorization(ctx, start.DeviceCode); !errors.Is(err, ErrDevicePending) {
		t.Fatalf("pending poll = %v, want ErrDevicePending", err)
	}
	if err := m.ApproveDeviceAuthorization(ctx, u.ID, strings.ToLower(start.UserCode)); err != nil {
		t.Fatalf("approve with lowercase code: %v", err)
	}
	tok, err := m.PollDeviceAuthorization(ctx, start.DeviceCode)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(tok.Token, "bg_") {
		t.Fatal("device flow must not issue a bg_ personal token")
	}
	if tok.User == nil || tok.User.ID != u.ID {
		t.Fatalf("poll user = %+v, want %s", tok.User, u.ID)
	}
	if d := time.Until(tok.ExpiresAt); d < m.cfg.SessionTTL-time.Minute || d > m.cfg.SessionTTL+time.Minute {
		t.Fatalf("token expiry is %s away, want about %s", d, m.cfg.SessionTTL)
	}
	var hash, ip, ua string
	if err := m.db.QueryRow(`SELECT token_hash,ip,user_agent FROM sessions WHERE user_id=?`, u.ID).Scan(&hash, &ip, &ua); err != nil {
		t.Fatal(err)
	}
	if hash != hashToken(tok.Token) {
		t.Fatal("session row hash does not match returned token")
	}
	if ip != "203.0.113.4" || ua != "The Shelf Android" {
		t.Fatalf("session metadata ip=%q ua=%q", ip, ua)
	}
	// The raw token authenticates as a session bearer with full scopes.
	a, err := m.TokenAuth(ctx, tok.Token)
	if err != nil {
		t.Fatal(err)
	}
	if a.Via != "session" || a.Session == nil || a.User == nil || a.User.ID != u.ID {
		t.Fatalf("auth context = %+v", a)
	}
	for _, scope := range []string{"read", "write", "trmnl"} {
		if !HasScope(WithAuth(ctx, a), scope) {
			t.Errorf("missing scope %q", scope)
		}
	}
	// The same device code cannot be redeemed twice.
	if _, err := m.PollDeviceAuthorization(ctx, start.DeviceCode); !errors.Is(err, ErrDeviceInvalid) {
		t.Fatalf("second poll = %v, want ErrDeviceInvalid", err)
	}
}

func TestDeviceAuthorizationExpiredAndInvalid(t *testing.T) {
	m, u := testManager(t)
	ctx := context.Background()
	if _, err := m.PollDeviceAuthorization(ctx, "not-a-real-code"); !errors.Is(err, ErrDeviceInvalid) {
		t.Fatalf("unknown code = %v, want ErrDeviceInvalid", err)
	}
	start, err := m.StartDeviceAuthorization(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec(`UPDATE device_authorizations SET expires_at=? WHERE user_code=?`, db.Timestamp(time.Now().UTC().Add(-time.Minute)), hashToken(start.UserCode)); err != nil {
		t.Fatal(err)
	}
	if err := m.ApproveDeviceAuthorization(ctx, u.ID, start.UserCode); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approving expired = %v, want ErrNotFound", err)
	}
	if _, err := m.PollDeviceAuthorization(ctx, start.DeviceCode); !errors.Is(err, ErrDeviceExpired) {
		t.Fatalf("expired poll = %v, want ErrDeviceExpired", err)
	}
	var n int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM device_authorizations WHERE user_code=?`, hashToken(start.UserCode)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("expired row count = %d, want deleted", n)
	}
}

func TestDeviceAuthorizationApproveIdempotencyAndOwnership(t *testing.T) {
	m, owner := testManager(t)
	other, err := m.UpsertUser(context.Background(), "other@example.com", "Other", "", true)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	start, err := m.StartDeviceAuthorization(ctx, "", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ApproveDeviceAuthorization(ctx, owner.ID, start.UserCode); err != nil {
		t.Fatal(err)
	}
	// Repeating the same user's approval is idempotent.
	if err := m.ApproveDeviceAuthorization(ctx, owner.ID, start.UserCode); err != nil {
		t.Fatalf("idempotent approve = %v, want nil", err)
	}
	// Another user cannot take over an approved request.
	if err := m.ApproveDeviceAuthorization(ctx, other.ID, start.UserCode); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user approve = %v, want ErrNotFound", err)
	}
	// The browser still sees approved after the app has consumed it.
	if _, err := m.PollDeviceAuthorization(ctx, start.DeviceCode); err != nil {
		t.Fatal(err)
	}
	req, err := m.GetDeviceRequest(ctx, start.UserCode)
	if err != nil {
		t.Fatal(err)
	}
	if req.State != "approved" || req.Device != "The Shelf Android" {
		t.Fatalf("request after consume = %+v", req)
	}
	// Approving a consumed request is refused.
	if err := m.ApproveDeviceAuthorization(ctx, owner.ID, start.UserCode); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve consumed = %v, want ErrNotFound", err)
	}
}

func TestDeviceAuthorizationDenyAndLookup(t *testing.T) {
	m, _ := testManager(t)
	ctx := context.Background()
	if _, err := m.GetDeviceRequest(ctx, "NOPE"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("malformed lookup = %v, want ErrNotFound", err)
	}
	start, err := m.StartDeviceAuthorization(ctx, "", "The Shelf Android")
	if err != nil {
		t.Fatal(err)
	}
	// Lookup normalises spaces and case.
	req, err := m.GetDeviceRequest(ctx, strings.ToLower(strings.ReplaceAll(start.UserCode, "-", " ")))
	if err != nil {
		t.Fatal(err)
	}
	if req.State != "pending" || req.UserCode != start.UserCode {
		t.Fatalf("pending lookup = %+v", req)
	}
	if err := m.DenyDeviceAuthorization(ctx, "someone", start.UserCode); err != nil {
		t.Fatal(err)
	}
	if err := m.DenyDeviceAuthorization(ctx, "someone", start.UserCode); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second deny = %v, want ErrNotFound", err)
	}
	deniedReq, err := m.GetDeviceRequest(ctx, start.UserCode)
	if err != nil {
		t.Fatal(err)
	}
	if deniedReq.State != "denied" {
		t.Fatalf("lookup after deny state = %q, want denied", deniedReq.State)
	}
	if _, err := m.PollDeviceAuthorization(ctx, start.DeviceCode); !errors.Is(err, ErrDeviceDenied) {
		t.Fatalf("poll after deny = %v, want ErrDeviceDenied", err)
	}
	// An approved request cannot be denied.
	start2, err := m.StartDeviceAuthorization(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := m.UpsertUser(ctx, "owner2@example.com", "Owner", "", true)
	if err := m.ApproveDeviceAuthorization(ctx, owner.ID, start2.UserCode); err != nil {
		t.Fatal(err)
	}
	if err := m.DenyDeviceAuthorization(ctx, owner.ID, start2.UserCode); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deny approved = %v, want ErrNotFound", err)
	}
}

func TestDeviceUserCodeValidationAndLegacyOverlap(t *testing.T) {
	ctx := context.Background()
	if _, _, ok := normalizeUserCode("K7M4QX"); !ok {
		t.Fatal("valid 6-character code rejected")
	}
	if _, _, ok := normalizeUserCode("k7m 4qx"); !ok {
		t.Fatal("6-character code with spaces/lowercase rejected")
	}
	if _, _, ok := normalizeUserCode("k7m-4qx"); !ok {
		t.Fatal("6-character code with dash rejected")
	}
	for _, bad := range []string{"K7M4Q", "K7M4QXX", "IIIIII", "OOOOOO", "000000", "111111", "ABC12"} {
		if _, _, ok := normalizeUserCode(bad); ok {
			t.Errorf("malformed code %q accepted", bad)
		}
	}

	m, u := testManager(t)
	// Seed a legacy 8-character row exactly as the previous release stored it.
	now := db.Now()
	if _, err := m.db.Exec(`INSERT INTO device_authorizations(device_code_hash,user_code,created_at,expires_at,ip,user_agent) VALUES(?,?,?,?,?,?)`,
		hashToken("legacy-device-code"), "ABCD-EFGH", now, db.Timestamp(time.Now().UTC().Add(DeviceCodeTTL)), "203.0.113.4", "Old App"); err != nil {
		t.Fatal(err)
	}
	req, err := m.GetDeviceRequest(ctx, "abcd-efgh")
	if err != nil {
		t.Fatalf("legacy lookup: %v", err)
	}
	if req.State != "pending" || req.UserCode != "ABCD-EFGH" {
		t.Fatalf("legacy request = %+v", req)
	}
	if err := m.ApproveDeviceAuthorization(ctx, u.ID, "abcd efgh"); err != nil {
		t.Fatalf("legacy approve: %v", err)
	}
	tok, err := m.PollDeviceAuthorization(ctx, "legacy-device-code")
	if err != nil || tok.Token == "" {
		t.Fatalf("legacy poll: %v", err)
	}
	var method string
	if err := m.db.QueryRow(`SELECT auth_method FROM sessions WHERE token_hash=?`, hashToken(tok.Token)).Scan(&method); err != nil {
		t.Fatal(err)
	}
	if method != "device" {
		t.Fatalf("auth_method = %q, want device", method)
	}
}

func TestDeviceAuthorizationCleanupRemovesExpiredRows(t *testing.T) {
	m, u := testManager(t)
	ctx := context.Background()
	expired, err := m.StartDeviceAuthorization(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	live, err := m.StartDeviceAuthorization(ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec(`UPDATE device_authorizations SET expires_at=? WHERE user_code=?`, db.Timestamp(time.Now().UTC().Add(-time.Minute)), hashToken(expired.UserCode)); err != nil {
		t.Fatal(err)
	}
	// An expired session row is also removed by the same cleanup call.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	if err := m.StartSession(rec, req, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.db.Exec(`UPDATE sessions SET expires_at=?`, db.Timestamp(time.Now().UTC().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err := m.CleanupSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var expiredN, liveN, sessionsN int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM device_authorizations WHERE user_code=?`, hashToken(expired.UserCode)).Scan(&expiredN); err != nil {
		t.Fatal(err)
	}
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM device_authorizations WHERE user_code=?`, hashToken(live.UserCode)).Scan(&liveN); err != nil {
		t.Fatal(err)
	}
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&sessionsN); err != nil {
		t.Fatal(err)
	}
	if expiredN != 0 || liveN != 1 || sessionsN != 0 {
		t.Fatalf("after cleanup expired=%d live=%d sessions=%d, want 0/1/0", expiredN, liveN, sessionsN)
	}
}

func TestSessionBearerSlidesExpiryAndRejectsExpired(t *testing.T) {
	m, u := testManager(t)
	m.cfg.SessionTTL = 90 * 24 * time.Hour
	ctx := context.Background()
	tok := approveAndPollToken(t, m, u.ID)
	hash := hashToken(tok.Token)

	nearExpiry := time.Now().UTC().Add(30 * 24 * time.Hour)
	if _, err := m.db.Exec(`UPDATE sessions SET expires_at=?, last_seen_at=? WHERE token_hash=?`,
		db.Timestamp(nearExpiry), db.Timestamp(time.Now().UTC().Add(-48*time.Hour)), hash); err != nil {
		t.Fatal(err)
	}
	a, err := m.TokenAuth(ctx, tok.Token)
	if err != nil {
		t.Fatal(err)
	}
	if a.Via != "session" {
		t.Fatalf("Via = %q, want session", a.Via)
	}
	var storedExpires, storedSeen string
	if err := m.db.QueryRow(`SELECT expires_at,last_seen_at FROM sessions WHERE token_hash=?`, hash).Scan(&storedExpires, &storedSeen); err != nil {
		t.Fatal(err)
	}
	exp, err := time.Parse(time.RFC3339, storedExpires)
	if err != nil {
		t.Fatal(err)
	}
	wantExpiry := time.Now().UTC().Add(m.cfg.SessionTTL)
	if diff := exp.Sub(wantExpiry); diff < -5*time.Second || diff > 5*time.Second {
		t.Fatalf("slid expires_at = %s, want about %s", exp, wantExpiry)
	}
	seen, err := time.Parse(time.RFC3339, storedSeen)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(seen) > 5*time.Second {
		t.Fatalf("last_seen_at = %s, want recent", seen)
	}

	// Once expired the bearer is rejected and the row is deleted.
	if _, err := m.db.Exec(`UPDATE sessions SET expires_at=? WHERE token_hash=?`, db.Timestamp(time.Now().UTC().Add(-time.Minute)), hash); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TokenAuth(ctx, tok.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expired bearer = %v, want ErrUnauthenticated", err)
	}
	var n int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE token_hash=?`, hash).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("expired session rows = %d, want 0", n)
	}
}

func TestRevokingDeviceSessionInvalidatesBearer(t *testing.T) {
	m, u := testManager(t)
	ctx := context.Background()
	tok := approveAndPollToken(t, m, u.ID)
	sessions, err := m.ListSessions(ctx, u.ID)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %v err=%v, want 1", sessions, err)
	}
	if sessions[0].UserAgent != "The Shelf Android" {
		t.Fatalf("device session user agent = %q", sessions[0].UserAgent)
	}
	if err := m.RevokeSession(ctx, u.ID, sessions[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.TokenAuth(ctx, tok.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("revoked bearer = %v, want ErrUnauthenticated", err)
	}
}
