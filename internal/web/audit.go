package web

import (
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"boardgames/internal/audit"
	"boardgames/internal/auth"
)

// recordAudit appends one rich audit row attributed to the request's actor and
// flags the request so the fallback middleware does not add a generic row.
func (h *Handler) recordAudit(r *http.Request, ev audit.Event) {
	if h.DB == nil {
		return
	}
	actor := audit.Actor{Type: audit.ActorAnonymous, AuthMethod: "none"}
	if h.Auth != nil {
		actor = h.Auth.ActorFromRequest(r)
	}
	if ev.ActorType == "" {
		ev.ActorType = actor.Type
	}
	if ev.ActorID == "" {
		ev.ActorID = actor.ID
	}
	if ev.ActorUsername == "" {
		ev.ActorUsername = actor.Username
	}
	if ev.ActorName == "" {
		ev.ActorName = actor.Name
	}
	if ev.ActorRole == "" {
		ev.ActorRole = actor.Role
	}
	if ev.AuthMethod == "" {
		ev.AuthMethod = actor.AuthMethod
	}
	if ev.IP == "" {
		ev.IP = actor.IP
	}
	if ev.UserAgent == "" {
		ev.UserAgent = actor.UserAgent
	}
	if ev.Status == "" {
		ev.Status = audit.StatusSuccess
	}
	// Every summary names the actor, so the sentence reads on its own.
	if actor.Username != "" && !strings.Contains(ev.Summary, actor.Username) {
		ev.Summary = actor.Username + " " + ev.Summary
	} else if actor.Username == "" && actor.Name != "" && !strings.Contains(ev.Summary, actor.Name) {
		ev.Summary = actor.Name + " " + ev.Summary
	}
	audit.MarkRecorded(r.Context())
	if err := audit.Record(r.Context(), h.DB, ev); err != nil {
		slog.Warn("record audit event", "action", ev.Action, "error", err)
	}
}

// isMutatingMethod reports whether an HTTP method can change state.
func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// statusRecorder remembers the status code for the fallback audit row.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// routeAction turns a ServeMux pattern such as "POST /games/{id}/setup" into a
// dotted fallback action such as "games.id.setup".
func routeAction(pattern string) string {
	path := pattern
	if i := strings.IndexByte(path, ' '); i >= 0 {
		path = strings.TrimSpace(path[i+1:])
	}
	path = strings.Trim(path, "/")
	path = strings.NewReplacer("/", ".", "{", "", "}", "", "$", "").Replace(path)
	if path == "" {
		return "root"
	}
	return path
}

// auditFallback records a generic row for any mutating request whose handler
// did not write an explicit audit event, so no mutation route is silently
// unaudited. It runs after authentication so the actor is known, and skips
// requests that matched no route (probes and 404s).
func (h *Handler) auditFallback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.DB == nil || !isMutatingMethod(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, _ := audit.WithRecorder(r.Context())
		r = r.WithContext(ctx)
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if audit.Recorded(r.Context()) || r.Pattern == "" || r.Pattern == "/" {
			return
		}
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		outcome := audit.StatusSuccess
		switch {
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			outcome = audit.StatusDenied
		case status >= 400:
			outcome = audit.StatusFailure
		}
		actor := audit.Actor{Type: audit.ActorAnonymous, AuthMethod: "none"}
		if h.Auth != nil {
			actor = h.Auth.ActorFromRequest(r)
		}
		route := r.Pattern
		action := "http." + strings.ToLower(r.Method) + "." + routeAction(route)
		summary := r.Method + " " + r.URL.Path
		if actor.Username != "" {
			summary = actor.Username + " " + r.Method + " " + r.URL.Path
		}
		ev := audit.Event{
			ActorType: actor.Type, ActorID: actor.ID, ActorUsername: actor.Username, ActorName: actor.Name,
			ActorRole: actor.Role, AuthMethod: actor.AuthMethod, IP: actor.IP, UserAgent: actor.UserAgent,
			Action: action, EntityType: "request", Summary: summary,
			Metadata: map[string]any{"method": r.Method, "route": route, "status": status},
			Status:   outcome,
		}
		if err := audit.Record(r.Context(), h.DB, ev); err != nil {
			slog.Warn("record fallback audit event", "action", action, "error", err)
		}
	})
}

// Audit data model for the admin viewer.
type AuditData struct {
	Entries     []audit.Entry
	Total       int
	Limit       int
	Offset      int
	Page        int
	PageCount   int
	PrevURL     string
	NextURL     string
	Query       audit.Query
	Actions     []string
	EntityTypes []string
	QueryJSON   string
}

func parseAuditQuery(r *http.Request) audit.Query {
	q := r.URL.Query()
	limit := parseInt(q.Get("limit"), audit.DefaultLimit)
	if limit < 1 {
		limit = audit.DefaultLimit
	}
	if limit > audit.MaxLimit {
		limit = audit.MaxLimit
	}
	return audit.Query{
		Actor:      strings.TrimSpace(q.Get("actor")),
		Action:     strings.TrimSpace(q.Get("action")),
		EntityType: strings.TrimSpace(q.Get("entity_type")),
		EntityID:   strings.TrimSpace(q.Get("entity_id")),
		IP:         strings.TrimSpace(q.Get("ip")),
		Status:     strings.TrimSpace(q.Get("status")),
		From:       strings.TrimSpace(q.Get("from")),
		To:         strings.TrimSpace(q.Get("to")),
		Limit:      limit,
		Offset:     parseInt(q.Get("offset"), 0),
	}
}

func auditQueryParams(q audit.Query, offset int) url.Values {
	v := url.Values{}
	if q.Actor != "" {
		v.Set("actor", q.Actor)
	}
	if q.Action != "" {
		v.Set("action", q.Action)
	}
	if q.EntityType != "" {
		v.Set("entity_type", q.EntityType)
	}
	if q.EntityID != "" {
		v.Set("entity_id", q.EntityID)
	}
	if q.IP != "" {
		v.Set("ip", q.IP)
	}
	if q.Status != "" {
		v.Set("status", q.Status)
	}
	if q.From != "" {
		v.Set("from", q.From)
	}
	if q.To != "" {
		v.Set("to", q.To)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if offset > 0 {
		v.Set("offset", strconv.Itoa(offset))
	}
	return v
}

// requireAdmin refuses non-admin callers inline, matching the IsAdmin pattern
// the settings fragments already use. There is no separate admin middleware.
func (h *Handler) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return h.requireUser(func(w http.ResponseWriter, r *http.Request) {
		user := auth.UserFromContext(r.Context())
		if user == nil || user.Role != "admin" {
			h.recordAudit(r, audit.Event{
				Action: "audit.view.denied", EntityType: "audit_log",
				Summary: "a non-admin account tried to open the audit log",
				Status:  audit.StatusDenied,
			})
			h.errorPage(w, r, http.StatusForbidden, "Only an administrator can view the audit log", nil)
			return
		}
		next(w, r)
	})
}

func (h *Handler) auditViewerData(r *http.Request) (*AuditData, error) {
	q := parseAuditQuery(r)
	page, err := audit.List(r.Context(), h.DB, q)
	if err != nil {
		return nil, err
	}
	data := &AuditData{Entries: page.Entries, Total: page.Total, Limit: page.Limit, Offset: page.Offset, Query: q, QueryJSON: "/admin/audit.json?" + auditQueryParams(q, q.Offset).Encode()}
	if data.Limit > 0 {
		data.Page = data.Offset/data.Limit + 1
		data.PageCount = (data.Total + data.Limit - 1) / data.Limit
		if data.PageCount < 1 {
			data.PageCount = 1
		}
		if data.Offset > 0 {
			prev := data.Offset - data.Limit
			if prev < 0 {
				prev = 0
			}
			data.PrevURL = "/admin/audit?" + auditQueryParams(q, prev).Encode()
		}
		if data.Offset+data.Limit < data.Total {
			data.NextURL = "/admin/audit?" + auditQueryParams(q, data.Offset+data.Limit).Encode()
		}
	}
	return data, nil
}

// auditPage renders the admin audit viewer.
func (h *Handler) auditPage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 10*time.Second)
	defer cancel()
	data, err := h.auditViewerData(r.WithContext(ctx))
	if err != nil {
		h.errorPage(w, r, http.StatusInternalServerError, "We couldn't load the audit log", err)
		return
	}
	p := h.page(r, "Audit log", "audit", "")
	p.Data = data
	h.render(w, r, "audit.html", p)
}

// auditJSON returns the same filtered page as JSON for tooling.
func (h *Handler) auditJSON(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 10*time.Second)
	defer cancel()
	q := parseAuditQuery(r)
	page, err := audit.List(ctx, h.DB, q)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "audit log unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, page)
}
