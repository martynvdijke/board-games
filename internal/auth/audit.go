package auth

import (
	"context"
	"log/slog"
	"net/http"

	"boardgames/internal/audit"
	"boardgames/internal/observability"
)

// AuditMethod maps the auth context's Via value onto the audit vocabulary.
func AuditMethod(via string) string {
	switch via {
	case "cookie", "session":
		return "session"
	case "token":
		return "api_token"
	case "jwt":
		return "oidc"
	case "":
		return "none"
	default:
		return via
	}
}

// RequestIP resolves the caller's address behind the configured proxies, the
// same way the rate limiters do. It never trusts forwarded headers from an
// address outside TrustedProxies.
func (m *Manager) RequestIP(r *http.Request) string {
	return observability.RealIP(r, observability.ParseTrustedProxies(m.cfg.TrustedProxies))
}

// ActorFromRequest snapshots the authenticated actor for an audit row. An
// unauthenticated request yields an anonymous actor so failures and public
// endpoints can still be recorded.
func (m *Manager) ActorFromRequest(r *http.Request) audit.Actor {
	a := FromContext(r.Context())
	if a == nil || a.User == nil {
		return audit.Actor{
			Type:       audit.ActorAnonymous,
			AuthMethod: "none",
			IP:         m.RequestIP(r),
			UserAgent:  r.UserAgent(),
		}
	}
	method := AuditMethod(a.Via)
	return audit.Actor{
		Type:       audit.ActorUser,
		ID:         a.User.ID,
		Username:   a.User.Email,
		Name:       a.User.Name,
		Role:       a.User.Role,
		AuthMethod: method,
		IP:         m.RequestIP(r),
		UserAgent:  r.UserAgent(),
	}
}

// RecordAudit appends an auth or account event supplied by a handler in this
// package. An explicit actor in ev wins; otherwise the request's authenticated
// actor is used. The error is logged and swallowed: an audit write must never
// turn a completed login or logout into a server error.
func (m *Manager) RecordAudit(ctx context.Context, r *http.Request, ev audit.Event) {
	if m.db == nil {
		return
	}
	if ev.ActorType == "" && r != nil {
		actor := m.ActorFromRequest(r)
		ev.ActorType = actor.Type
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
	}
	if r != nil {
		if ev.IP == "" {
			ev.IP = m.RequestIP(r)
		}
		if ev.UserAgent == "" {
			ev.UserAgent = r.UserAgent()
		}
	}
	audit.MarkRecorded(ctx)
	if err := audit.Record(ctx, m.db, ev); err != nil {
		slog.Warn("record audit event", "action", ev.Action, "error", err)
	}
}

type auditActorKey struct{}

// WithAuditActor attaches the request's actor snapshot to ctx so methods that
// do not take an *http.Request (token creation, revocation, device approval)
// still record the caller's address and user agent.
func WithAuditActor(ctx context.Context, a audit.Actor) context.Context {
	return context.WithValue(ctx, auditActorKey{}, a)
}

func auditActorFromContext(ctx context.Context) (audit.Actor, bool) {
	a, ok := ctx.Value(auditActorKey{}).(audit.Actor)
	return a, ok
}

// actorForUser returns the request actor when it belongs to userID (or has no
// id yet), otherwise a snapshot loaded from the users row. It is used by auth
// methods called with a bare context.
func (m *Manager) actorForUser(ctx context.Context, userID string) audit.Actor {
	if a, ok := auditActorFromContext(ctx); ok && (a.ID == "" || a.ID == userID) {
		if a.ID == "" {
			a.ID = userID
		}
		if a.Type == "" {
			a.Type = audit.ActorUser
		}
		return a
	}
	a := audit.Actor{Type: audit.ActorUser, ID: userID, AuthMethod: "session"}
	if m.db != nil {
		var username, name, role string
		if err := m.db.QueryRowContext(ctx, `SELECT email,name,role FROM users WHERE id=?`, userID).Scan(&username, &name, &role); err == nil {
			a.Username, a.Name, a.Role = username, name, role
		}
	}
	return a
}

// recordForUser appends an event attributed to userID and swallows write
// errors so an audit failure never breaks the account operation.
func (m *Manager) recordForUser(ctx context.Context, userID string, ev audit.Event) {
	if m.db == nil {
		return
	}
	actor := m.actorForUser(ctx, userID)
	ev.ActorType = actor.Type
	ev.ActorID = actor.ID
	ev.ActorUsername = actor.Username
	ev.ActorName = actor.Name
	ev.ActorRole = actor.Role
	ev.AuthMethod = actor.AuthMethod
	ev.IP = actor.IP
	ev.UserAgent = actor.UserAgent
	audit.MarkRecorded(ctx)
	if err := audit.Record(ctx, m.db, ev); err != nil {
		slog.Warn("record audit event", "action", ev.Action, "error", err)
	}
}

// RecordAuditActor records an event for an explicitly identified actor (for
// example a login attempt whose email did not resolve to an account).
func (m *Manager) RecordAuditActor(ctx context.Context, r *http.Request, actor audit.Actor, ev audit.Event) {
	if m.db == nil {
		return
	}
	if r != nil {
		if actor.IP == "" {
			actor.IP = m.RequestIP(r)
		}
		if actor.UserAgent == "" {
			actor.UserAgent = r.UserAgent()
		}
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
	audit.MarkRecorded(ctx)
	if err := audit.Record(ctx, m.db, ev); err != nil {
		slog.Warn("record audit event", "action", ev.Action, "error", err)
	}
}
