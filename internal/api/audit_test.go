package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"boardgames/internal/audit"
)

func auditPage(t *testing.T, f *fixture, q audit.Query) audit.Page {
	t.Helper()
	page, err := audit.List(context.Background(), f.db, q)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// TestPatchGameAuditsActorEntityAndMetadata exercises a business mutation
// through the API and checks the actor snapshot, client IP, entity and safe
// metadata captured in the audit trail.
func TestPatchGameAuditsActorEntityAndMetadata(t *testing.T) {
	f := setupAPI(t)
	req := httptest.NewRequest("PATCH", "/v1/games/"+strconv.FormatInt(f.gameID, 10),
		strings.NewReader(`{"notes":"near mint","favorite":true}`))
	req.Header.Set("Authorization", "Bearer "+f.write)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "AuditTest/1.0")
	req.RemoteAddr = "203.0.113.50:12345"
	rr := httptest.NewRecorder()
	f.handler.Routes().ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Fatalf("patch failed: %d %s", rr.Code, rr.Body.String())
	}
	page := auditPage(t, f, audit.Query{Action: "collection.update"})
	if page.Total != 1 {
		t.Fatalf("expected one collection.update row, got %d", page.Total)
	}
	e := page.Entries[0]
	if e.ActorType != audit.ActorUser || e.ActorID != f.user.ID || e.ActorUsername != "owner@example.com" || e.ActorRole != "admin" {
		t.Fatalf("actor snapshot wrong: %+v", e)
	}
	if e.AuthMethod != "api_token" || e.ActorUsername == "owner@example.com" && e.EntityType != "game" {
		t.Fatalf("method/entity wrong: %+v", e)
	}
	if e.EntityType != "game" || e.EntityID != strconv.FormatInt(f.gameID, 10) {
		t.Fatalf("entity wrong: %+v", e)
	}
	if e.IP != "203.0.113.50" || e.UserAgent != "AuditTest/1.0" || e.Status != audit.StatusSuccess {
		t.Fatalf("request fields wrong: ip=%q ua=%q status=%q", e.IP, e.UserAgent, e.Status)
	}
	if !strings.Contains(e.Summary, "owner@example.com") || !strings.Contains(e.Summary, "game #") {
		t.Fatalf("summary should name actor and game: %q", e.Summary)
	}
	if !strings.Contains(e.Metadata, `"favorite"`) || !strings.Contains(e.Metadata, `"notes"`) {
		t.Fatalf("metadata should list patched fields: %s", e.Metadata)
	}
	// The explicit record must prevent the fallback middleware double-logging.
	if generic := auditPage(t, f, audit.Query{Action: "http.patch"}); generic.Total != 0 {
		t.Fatalf("expected no generic fallback row, got %d", generic.Total)
	}
}

// TestFailedMutationAudited checks a denied/failed mutation is recorded with
// the token owner's identity rather than silently dropped.
func TestFailedMutationAudited(t *testing.T) {
	f := setupAPI(t)
	rr := f.request(t, "DELETE", "/v1/plays/does-not-exist", f.write, nil)
	if rr.Code != 404 {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
	page := auditPage(t, f, audit.Query{Action: "play.delete", Status: audit.StatusDenied})
	if page.Total != 1 {
		t.Fatalf("expected one denied play.delete row, got %d", page.Total)
	}
	if page.Entries[0].ActorID != f.user.ID || page.Entries[0].EntityID != "does-not-exist" {
		t.Fatalf("failed mutation row wrong: %+v", page.Entries[0])
	}
}

// TestFallbackMiddlewareCoversUnrecordedMutation proves a mutating route with
// no explicit audit call still gets a generic http.<method>.<route> row.
func TestFallbackMiddlewareCoversUnrecordedMutation(t *testing.T) {
	f := setupAPI(t)
	// POST /v1/sync with no BGG username records explicitly, so use the generic
	// v1 route by asking for a method the play route doesn't support: the mux
	// answers 405 and the fallback is bypassed for unmatched patterns. Instead
	// exercise auditFallback directly around a handler that records nothing.
	inner := f.handler.auditFallback(f.handler.rateLimit(authedNoop()))
	req := httptest.NewRequest("POST", "/v1/plays", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+f.write)
	req.Header.Set("User-Agent", "AuditTest/1.0")
	req.RemoteAddr = "203.0.113.51:9999"
	rr := httptest.NewRecorder()
	// AuthenticateBearer sets the actor context the fallback reads after the
	// handler returns.
	f.handler.Auth.AuthenticateBearer(inner).ServeHTTP(rr, req)
	if rr.Code != 204 {
		t.Fatalf("expected 204 from noop handler, got %d", rr.Code)
	}
	page := auditPage(t, f, audit.Query{Action: "http.post.v1.plays"})
	if page.Total != 1 {
		t.Fatalf("expected one fallback row, got %d", page.Total)
	}
	e := page.Entries[0]
	if e.ActorID != f.user.ID || e.AuthMethod != "api_token" || e.IP != "203.0.113.51" {
		t.Fatalf("fallback row wrong: %+v", e)
	}
	if !strings.Contains(e.Metadata, `"status":204`) || !strings.Contains(e.Metadata, `"route":"POST /v1/plays"`) {
		t.Fatalf("fallback metadata wrong: %s", e.Metadata)
	}
}

// authedNoop mimics a mutating handler that changed data without calling the
// audit helper, so the fallback must supply the generic row. The pattern is
// set the way ServeMux sets it.
func authedNoop() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Pattern = "POST /v1/plays"
		w.WriteHeader(204)
	})
}
