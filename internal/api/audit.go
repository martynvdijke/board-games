package api

import (
	"log/slog"
	"net/http"
	"strings"

	"boardgames/internal/audit"
)

// recordAudit appends one rich audit row attributed to the request's actor
// (token, session or anonymous for public endpoints) and marks the request so
// the fallback middleware does not add a generic row.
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

func apiIsMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

type apiStatusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *apiStatusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *apiStatusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *apiStatusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// apiRouteAction converts a method+path mux pattern into a dotted action. The
// "/v1/" prefix is stripped because the API mux is mounted under it.
func apiRouteAction(pattern string) string {
	path := pattern
	if i := strings.IndexByte(path, ' '); i >= 0 {
		path = strings.TrimSpace(path[i+1:])
	}
	path = strings.TrimPrefix(path, "/")
	path = strings.NewReplacer("/", ".", "{", "", "}", "", "$", "").Replace(path)
	if path == "" {
		return "root"
	}
	return path
}

// auditFallback records a generic row for a mutating API request whose handler
// wrote no explicit audit event. It must sit after bearer authentication so the
// actor snapshot is available; unmatched routes (r.Pattern empty) are skipped.
func (h *Handler) auditFallback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.DB == nil || !apiIsMutating(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, _ := audit.WithRecorder(r.Context())
		r = r.WithContext(ctx)
		rec := &apiStatusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		if audit.Recorded(r.Context()) || r.Pattern == "" {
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
		action := "http." + strings.ToLower(r.Method) + "." + apiRouteAction(route)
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
