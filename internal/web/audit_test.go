package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"boardgames/internal/audit"
	"boardgames/internal/auth"
	"boardgames/internal/config"
	"boardgames/internal/db"
)

type auditFixture struct {
	handler *Handler
	db      *sql.DB
	auth    *auth.Manager
	admin   *auth.User
	member  *auth.User
	adminCk *http.Cookie
	adminCS string
	memCk   *http.Cookie
	memCS   string
}

func setupAudit(t *testing.T) *auditFixture {
	t.Helper()
	ctx := context.Background()
	cfg := &config.Config{AppName: "The Shelf", BaseURL: "http://localhost:6270", SessionTTL: time.Hour,
		Timezone: "UTC", LegalHostingRegion: "the European Union"}
	database, err := db.OpenMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	manager := auth.New(database, cfg)
	admin, err := manager.UpsertUser(ctx, "admin@example.com", "Admin", "", true)
	if err != nil {
		t.Fatal(err)
	}
	member, err := manager.UpsertUser(ctx, "member@example.com", "Member", "", true)
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{Config: cfg, Auth: manager, DB: database}
	f := &auditFixture{handler: h, db: database, auth: manager, admin: admin, member: member}
	f.adminCk, f.adminCS = sessionFor(t, database, manager, admin.ID)
	f.memCk, f.memCS = sessionFor(t, database, manager, member.ID)
	// Drop the session-creation rows from the fixture setup so each test starts
	// from a known trail (the production table is append-only).
	if _, err := database.Exec(`DELETE FROM audit_log`); err != nil {
		t.Fatal(err)
	}
	return f
}

func sessionFor(t *testing.T, database *sql.DB, manager *auth.Manager, userID string) (*http.Cookie, string) {
	t.Helper()
	rr := httptest.NewRecorder()
	if err := manager.StartSession(rr, httptest.NewRequest(http.MethodGet, "/", nil), userID); err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	for _, c := range rr.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("session cookie was not set")
	}
	var csrf string
	if err := database.QueryRow(`SELECT csrf_token FROM sessions WHERE user_id = ?`, userID).Scan(&csrf); err != nil {
		t.Fatal(err)
	}
	return cookie, csrf
}

func (f *auditFixture) get(t *testing.T, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	req.RemoteAddr = "203.0.113.77:1234"
	req.Header.Set("User-Agent", "AuditTest/1.0")
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	return rr
}

func TestAdminAuditViewerAndJSON(t *testing.T) {
	f := setupAudit(t)
	ctx := context.Background()
	events := []audit.Event{
		{ActorType: audit.ActorUser, ActorID: f.admin.ID, ActorUsername: "admin@example.com", ActorName: "Admin", ActorRole: "admin",
			AuthMethod: "session", IP: "203.0.113.5", Action: "play.create", EntityType: "play", EntityID: "p1",
			Summary: "admin@example.com logged a play", Metadata: map[string]any{"game_id": 3}, Status: audit.StatusSuccess,
			CreatedAt: "2026-02-01T09:00:00Z"},
		{ActorType: audit.ActorUser, ActorID: f.member.ID, ActorUsername: "member@example.com", ActorName: "Member", ActorRole: "member",
			AuthMethod: "session", IP: "198.51.100.8", Action: "play.delete", EntityType: "play", EntityID: "p2",
			Summary: "member@example.com deleted a play", Status: audit.StatusDenied, CreatedAt: "2026-02-02T09:00:00Z"},
		{ActorType: audit.ActorUser, ActorID: f.member.ID, ActorUsername: "member@example.com", ActorName: "Member", ActorRole: "member",
			AuthMethod: "session", IP: "198.51.100.8", Action: "loan.create", EntityType: "loan", EntityID: "9",
			Summary: "member@example.com lent a game", Status: audit.StatusSuccess, CreatedAt: "2026-02-03T09:00:00Z"},
	}
	for _, ev := range events {
		if err := audit.Record(ctx, f.db, ev); err != nil {
			t.Fatal(err)
		}
	}

	rr := f.get(t, "/admin/audit", f.adminCk)
	if rr.Code != http.StatusOK {
		t.Fatalf("admin audit page: %d %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, "play.create") || !strings.Contains(body, "member@example.com") || !strings.Contains(body, "Audit log") {
		t.Fatalf("audit page missing entries: %s", body[:min(len(body), 500)])
	}

	// JSON endpoint, filtered and paginated newest first.
	rr = f.get(t, "/admin/audit.json?actor=member&limit=1&offset=0", f.adminCk)
	if rr.Code != http.StatusOK {
		t.Fatalf("admin audit json: %d %s", rr.Code, rr.Body.String())
	}
	var page struct {
		Entries []audit.Entry `json:"entries"`
		Total   int           `json:"total"`
		Limit   int           `json:"limit"`
		Offset  int           `json:"offset"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &page); err != nil {
		t.Fatalf("invalid JSON: %v: %s", err, rr.Body.String())
	}
	if page.Total != 2 || len(page.Entries) != 1 || page.Entries[0].Action != "loan.create" {
		t.Fatalf("filtered page wrong: %+v", page)
	}
	if page.Limit != 1 || page.Offset != 0 {
		t.Fatalf("pagination fields wrong: %+v", page)
	}
	rr = f.get(t, "/admin/audit.json?actor=member&limit=1&offset=1", f.adminCk)
	if err := json.Unmarshal(rr.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Action != "play.delete" {
		t.Fatalf("second page wrong: %+v", page)
	}
	// Filters: action family, entity, ip and status.
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"action=play", 2},
		{"action=play.create", 1},
		{"entity_type=loan&entity_id=9", 1},
		{"ip=203.0.113.5", 1},
		{"status=denied", 1},
		{"from=2026-02-02&to=2026-02-02", 1},
		{"from=2026-02-03", 1},
		{"actor=admin@example.com", 1},
	} {
		rr = f.get(t, "/admin/audit.json?"+tc.query, f.adminCk)
		var p struct {
			Total int `json:"total"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &p); err != nil {
			t.Fatalf("%s: invalid JSON: %v", tc.query, err)
		}
		if p.Total != tc.want {
			t.Errorf("filter %q: got total %d, want %d", tc.query, p.Total, tc.want)
		}
	}
}

func TestAdminAuditViewerRefusesNonAdminAndAnonymous(t *testing.T) {
	f := setupAudit(t)
	// Anonymous is redirected to login and never sees audit data.
	rr := f.get(t, "/admin/audit.json", nil)
	if rr.Code == http.StatusOK || strings.Contains(rr.Body.String(), "play.create") {
		t.Fatalf("anonymous must not read audit data: %d %s", rr.Code, rr.Body.String())
	}
	// A member is refused with 403 and the denial is itself audited.
	rr = f.get(t, "/admin/audit", f.memCk)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("member audit page: expected 403, got %d", rr.Code)
	}
	rr = f.get(t, "/admin/audit.json", f.memCk)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("member audit json: expected 403, got %d", rr.Code)
	}
	page, err := audit.List(context.Background(), f.db, audit.Query{Action: "audit.view.denied", Status: audit.StatusDenied})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("expected two audit.view.denied rows, got %d", page.Total)
	}
	e := page.Entries[0]
	if e.ActorUsername != "member@example.com" || e.ActorRole != "member" || e.IP != "203.0.113.77" {
		t.Fatalf("denied viewer row wrong: %+v", e)
	}
	// The admin nav link is rendered for admins only.
	adminHTML := f.get(t, "/privacy", f.adminCk).Body.String()
	if !strings.Contains(adminHTML, `href="/admin/audit"`) {
		t.Fatal("expected the audit nav link for an admin")
	}
	memberHTML := f.get(t, "/privacy", f.memCk).Body.String()
	if strings.Contains(memberHTML, `href="/admin/audit"`) {
		t.Fatal("member must not see the audit nav link")
	}
}

// TestPrivacyChangeAudit captures actor, IP, entity and metadata for a web
// mutation and proves the request is not double-logged by the fallback.
func TestPrivacyChangeAudit(t *testing.T) {
	f := setupAudit(t)
	form := url.Values{"analytics_opt_out": {"1"}, "csrf_token": {f.memCS}}
	req := httptest.NewRequest(http.MethodPost, "/settings/privacy", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(auth.CSRFHeader, f.memCS)
	req.AddCookie(f.memCk)
	req.RemoteAddr = "203.0.113.77:1234"
	req.Header.Set("User-Agent", "AuditTest/1.0")
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("privacy save: %d %s", rr.Code, rr.Body.String())
	}
	page, err := audit.List(context.Background(), f.db, audit.Query{Action: "settings.privacy"})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 {
		t.Fatalf("expected one settings.privacy row, got %d", page.Total)
	}
	e := page.Entries[0]
	if e.ActorUsername != "member@example.com" || e.ActorID != f.member.ID || e.ActorRole != "member" || e.AuthMethod != "session" {
		t.Fatalf("actor snapshot wrong: %+v", e)
	}
	if e.IP != "203.0.113.77" || e.UserAgent != "AuditTest/1.0" || e.EntityType != "settings" {
		t.Fatalf("request/entity fields wrong: %+v", e)
	}
	if !strings.Contains(e.Metadata, `"analytics_opt_out":true`) {
		t.Fatalf("metadata wrong: %s", e.Metadata)
	}
	if !strings.Contains(e.Summary, "member@example.com") {
		t.Fatalf("summary should name the actor: %q", e.Summary)
	}
	if generic, _ := audit.List(context.Background(), f.db, audit.Query{Action: "http.post"}); generic.Total != 0 {
		t.Fatalf("expected no generic fallback row, got %d", generic.Total)
	}
}
