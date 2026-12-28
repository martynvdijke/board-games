package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"boardgames/internal/audit"
)

func listAudit(t *testing.T, m *Manager, q audit.Query) audit.Page {
	t.Helper()
	page, err := audit.List(context.Background(), m.db, q)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// TestSessionCreateAuditSnapshot records a browser session and checks that the
// audit row snapshots the actor and never stores the session/CSRF secrets.
func TestSessionCreateAuditSnapshot(t *testing.T) {
	m, u := testManager(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", nil)
	req.RemoteAddr = "203.0.113.9:44321"
	req.Header.Set("User-Agent", "AuditTest/1.0")
	if err := m.StartSession(rec, req, u.ID); err != nil {
		t.Fatal(err)
	}
	page := listAudit(t, m, audit.Query{Action: "auth.session.create"})
	if page.Total != 1 {
		t.Fatalf("expected one session.create row, got %d", page.Total)
	}
	e := page.Entries[0]
	if e.ActorID != u.ID || e.ActorUsername != "owner@example.com" || e.ActorRole != "admin" {
		t.Fatalf("actor snapshot wrong: %+v", e)
	}
	if e.IP != "203.0.113.9" || e.UserAgent != "AuditTest/1.0" {
		t.Fatalf("request metadata wrong: ip=%q ua=%q", e.IP, e.UserAgent)
	}
	if e.AuthMethod != "session" || e.Status != audit.StatusSuccess {
		t.Fatalf("method/status wrong: %+v", e)
	}
	// Nothing in the row may contain the raw cookie value or the CSRF token.
	var csrf string
	if err := m.db.QueryRow(`SELECT csrf_token FROM sessions WHERE user_id=?`, u.ID).Scan(&csrf); err != nil {
		t.Fatal(err)
	}
	cookie := ""
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatal("session cookie was not set")
	}
	var row string
	if err := m.db.QueryRow(`SELECT actor_username||user_agent||metadata||summary FROM audit_log WHERE action='auth.session.create'`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, cookie) || strings.Contains(row, csrf) {
		t.Fatalf("audit row leaked session secret: %s", row)
	}
}

// TestTokenAndLogoutAudit covers token create/revoke and logout events, and
// proves the raw API token never appears in the stored audit rows.
func TestTokenAndLogoutAudit(t *testing.T) {
	m, u := testManager(t)
	ctx := context.Background()
	raw, tok, err := m.CreateToken(ctx, u.ID, "Android", []string{"read", "write"})
	if err != nil {
		t.Fatal(err)
	}
	created := listAudit(t, m, audit.Query{Action: "auth.token.create"})
	if created.Total != 1 {
		t.Fatalf("expected one token.create row, got %d", created.Total)
	}
	e := created.Entries[0]
	if e.EntityType != "token" || e.EntityID != tok.ID {
		t.Fatalf("token entity wrong: %+v", e)
	}
	if !strings.Contains(e.Metadata, tok.Prefix) {
		t.Fatalf("expected the safe token prefix in metadata: %s", e.Metadata)
	}
	if strings.Contains(e.Summary+e.Metadata, raw) {
		t.Fatalf("raw API token leaked into the audit row: summary=%q meta=%q", e.Summary, e.Metadata)
	}
	if err := m.RevokeToken(ctx, u.ID, tok.ID); err != nil {
		t.Fatal(err)
	}
	if page := listAudit(t, m, audit.Query{Action: "auth.token.revoke"}); page.Total != 1 || page.Entries[0].Status != audit.StatusSuccess {
		t.Fatalf("expected a successful revoke row: %+v", page)
	}
	// Revoking again fails and records the failure.
	if err := m.RevokeToken(ctx, u.ID, tok.ID); err == nil {
		t.Fatal("expected a second revoke to fail")
	}
	revoked := listAudit(t, m, audit.Query{Action: "auth.token.revoke", Status: audit.StatusFailure})
	if revoked.Total != 1 {
		t.Fatalf("expected a failed revoke row, got %d", revoked.Total)
	}

	// Logout records the actor and clears the session.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	if err := m.StartSession(rec, req, u.ID); err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie {
			cookie = c
		}
	}
	logoutReq := httptest.NewRequest(http.MethodPost, "/logout", nil)
	logoutReq.AddCookie(cookie)
	logoutReq.Header.Set("User-Agent", "AuditTest/1.0")
	logoutReq = logoutReq.WithContext(WithAuth(logoutReq.Context(), &AuthContext{User: u, Via: "cookie"}))
	logoutRec := httptest.NewRecorder()
	m.Logout(logoutRec, logoutReq)
	page := listAudit(t, m, audit.Query{Action: "auth.logout"})
	if page.Total != 1 {
		t.Fatalf("expected one logout row, got %d", page.Total)
	}
	le := page.Entries[0]
	if le.ActorUsername != "owner@example.com" || le.AuthMethod != "session" {
		t.Fatalf("logout actor wrong: %+v", le)
	}
	if !strings.Contains(le.Metadata, `"removed":true`) {
		t.Fatalf("expected the removed-session flag: %s", le.Metadata)
	}
	if strings.Contains(le.Metadata+le.Summary, cookie.Value) {
		t.Fatal("logout row leaked the session cookie")
	}
}

// TestFailedLoginAudit records an unauthenticated denial the way the OIDC
// callback does and checks it is queryable with the attempted identity.
func TestFailedLoginAudit(t *testing.T) {
	m, _ := testManager(t)
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?error=access_denied", nil)
	req.RemoteAddr = "198.51.100.7:1234"
	req.Header.Set("User-Agent", "AuditTest/1.0")
	m.RecordAudit(context.Background(), req, audit.Event{
		ActorType: audit.ActorAnonymous, ActorUsername: "intruder@example.com", AuthMethod: "oidc",
		Action: "auth.oidc.callback.denied", EntityType: "user", Summary: "OIDC sign-in denied",
		Status: audit.StatusDenied, Metadata: map[string]any{"reason": "allowlist"},
	})
	page := listAudit(t, m, audit.Query{Action: "auth.oidc", Status: audit.StatusDenied})
	if page.Total != 1 {
		t.Fatalf("expected one denied OIDC row, got %d", page.Total)
	}
	e := page.Entries[0]
	if e.ActorType != audit.ActorAnonymous || e.ActorUsername != "intruder@example.com" {
		t.Fatalf("denied login actor wrong: %+v", e)
	}
	if e.IP != "198.51.100.7" || e.AuthMethod != "oidc" {
		t.Fatalf("denied login request fields wrong: %+v", e)
	}
}
