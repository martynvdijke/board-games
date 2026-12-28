// Package auth implements OIDC login, database-backed sessions, CSRF
// protection, and scoped personal API tokens.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"boardgames/internal/audit"
	"boardgames/internal/config"
	"boardgames/internal/db"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	SessionCookie = "shelf_session"
	OAuthCookie   = "shelf_oauth"
	CSRFHeader    = "X-CSRF-Token"
)

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrForbidden       = errors.New("forbidden")
	ErrNotFound        = errors.New("not found")
)

type User struct {
	ID          string
	Email       string
	Name        string
	AvatarURL   string
	Role        string
	IsDemo      bool
	CreatedAt   string
	LastLoginAt string
}

type Session struct {
	TokenHash string
	UserID    string
	CSRFToken string
	ExpiresAt time.Time
}

// SessionInfo is a browser session as shown in the settings UI. It carries a
// derived public identifier instead of the token hash or CSRF secret, so
// neither credential can reach a template.
type SessionInfo struct {
	ID         string
	UserID     string
	CreatedAt  string
	LastSeenAt string
	ExpiresAt  string
	IP         string
	UserAgent  string
}

type Token struct {
	ID         string
	UserID     string
	Name       string
	Prefix     string
	Scopes     []string
	CreatedAt  string
	LastUsedAt string
	RevokedAt  string
}

type AuthContext struct {
	User      *User
	Session   *Session
	Token     *Token
	Scopes    []string
	Via       string // cookie, session, token, jwt
	CSRFToken string
}

type ctxKey struct{}

func WithAuth(ctx context.Context, a *AuthContext) context.Context {
	return context.WithValue(ctx, ctxKey{}, a)
}

func FromContext(ctx context.Context) *AuthContext {
	a, _ := ctx.Value(ctxKey{}).(*AuthContext)
	return a
}

func UserFromContext(ctx context.Context) *User {
	if a := FromContext(ctx); a != nil {
		return a.User
	}
	return nil
}

func HasScope(ctx context.Context, scope string) bool {
	a := FromContext(ctx)
	if a == nil {
		return false
	}
	if a.Via == "cookie" {
		return true
	}
	for _, s := range a.Scopes {
		if s == scope || s == "write" && scope == "read" {
			return true
		}
	}
	return false
}

type Manager struct {
	db     *sql.DB
	cfg    *config.Config
	secure bool

	oidcMu      chan struct{}
	provider    *oidc.Provider
	verifier    *oidc.IDTokenVerifier
	oauth       *oauth2.Config
	discoverErr error
}

func New(db *sql.DB, cfg *config.Config) *Manager {
	m := &Manager{db: db, cfg: cfg, secure: cfg.SecureCookies(), oidcMu: make(chan struct{}, 1)}
	m.oidcMu <- struct{}{}
	return m
}

func (m *Manager) Config() *config.Config { return m.cfg }

// Discover resolves OIDC metadata once; failures are retried on the next call.
func (m *Manager) Discover(ctx context.Context) error {
	select {
	case <-m.oidcMu:
		defer func() { m.oidcMu <- struct{}{} }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if m.provider != nil {
		return nil
	}
	if m.cfg.OIDCIssuer == "" {
		m.discoverErr = errors.New("OIDC is not configured")
		return m.discoverErr
	}
	provider, err := oidc.NewProvider(ctx, m.cfg.OIDCIssuer)
	if err != nil {
		m.discoverErr = fmt.Errorf("discover OIDC provider: %w", err)
		return m.discoverErr
	}
	m.provider = provider
	m.verifier = provider.Verifier(&oidc.Config{ClientID: m.cfg.OIDCClientID})
	m.oauth = &oauth2.Config{
		ClientID:     m.cfg.OIDCClientID,
		ClientSecret: m.cfg.OIDCClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  m.cfg.RedirectURI(),
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
	m.discoverErr = nil
	return nil
}

func (m *Manager) OAuthConfig() *oauth2.Config { return m.oauth }

type statePayload struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	ReturnTo string `json:"return_to"`
	Expires  int64  `json:"expires"`
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (m *Manager) sign(payload []byte) string {
	mac := hmac.New(sha256.New, []byte(m.cfg.SessionSecret))
	mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (m *Manager) writeStateCookie(w http.ResponseWriter, p statePayload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	value := base64.RawURLEncoding.EncodeToString(body) + "." + m.sign(body)
	http.SetCookie(w, &http.Cookie{
		Name: OAuthCookie, Value: value, Path: "/", HttpOnly: true, Secure: m.secure,
		SameSite: http.SameSiteLaxMode, MaxAge: 600, Expires: time.Now().Add(10 * time.Minute),
	})
	return nil
}

func (m *Manager) readStateCookie(r *http.Request) (statePayload, error) {
	var p statePayload
	c, err := r.Cookie(OAuthCookie)
	if err != nil {
		return p, errors.New("missing OAuth state")
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 {
		return p, errors.New("invalid OAuth state")
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return p, errors.New("invalid OAuth state")
	}
	if !hmac.Equal([]byte(parts[1]), []byte(m.sign(body))) {
		return p, errors.New("invalid OAuth state signature")
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return p, errors.New("invalid OAuth state payload")
	}
	if time.Now().Unix() > p.Expires {
		return p, errors.New("OAuth state expired")
	}
	return p, nil
}

func (m *Manager) clearStateCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: OAuthCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteLaxMode})
}

// Login starts the Authorization Code + PKCE flow.
func (m *Manager) Login(w http.ResponseWriter, r *http.Request) {
	returnTo := safeReturnTo(r.URL.Query().Get("next"))
	if m.cfg.DevFakeAuth {
		u, err := m.UpsertUser(r.Context(), m.cfg.DevFakeEmail, m.cfg.DevFakeName, "", true)
		if err != nil {
			http.Error(w, "could not sign in", http.StatusInternalServerError)
			return
		}
		if err := m.StartSession(w, r, u.ID); err != nil {
			http.Error(w, "could not create session", http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, returnTo, http.StatusSeeOther)
		return
	}
	if err := m.Discover(r.Context()); err != nil {
		slog.Error("OIDC discovery failed", "error", err)
		http.Error(w, "Sign-in is temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
		return
	}
	state, err := randomString(24)
	if err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	nonce, err := randomString(24)
	if err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	verifier, err := randomString(48)
	if err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	if err := m.writeStateCookie(w, statePayload{State: state, Nonce: nonce, Verifier: verifier, ReturnTo: returnTo, Expires: time.Now().Add(10 * time.Minute).Unix()}); err != nil {
		http.Error(w, "could not start login", http.StatusInternalServerError)
		return
	}
	url := m.oauth.AuthCodeURL(state,
		oauth2.SetAuthURLParam("nonce", nonce),
		oauth2.SetAuthURLParam("code_challenge", challenge),
		oauth2.SetAuthURLParam("code_challenge_method", "S256"),
	)
	http.Redirect(w, r, url, http.StatusFound)
}

// Callback completes the OIDC flow.
func (m *Manager) Callback(w http.ResponseWriter, r *http.Request) {
	if m.cfg.DevFakeAuth {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	deny := func(outcome, reason string) {
		m.RecordAudit(r.Context(), r, audit.Event{
			ActorType:  audit.ActorAnonymous,
			AuthMethod: "oidc",
			Action:     "auth.oidc.callback." + outcome,
			EntityType: "user",
			Summary:    "OIDC sign-in failed: " + reason,
			Metadata:   map[string]any{"reason": reason},
			Status:     audit.StatusDenied,
		})
	}
	state, err := m.readStateCookie(r)
	m.clearStateCookie(w)
	if err != nil {
		slog.Warn("OIDC callback rejected", "error", err)
		deny("failure", "invalid or expired state")
		http.Error(w, "Sign-in could not be verified. Please start again.", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("state") == "" || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(state.State)) != 1 {
		deny("failure", "state mismatch")
		http.Error(w, "Sign-in could not be verified. Please start again.", http.StatusBadRequest)
		return
	}
	if providerErr := r.URL.Query().Get("error"); providerErr != "" {
		slog.Warn("OIDC provider error", "error", providerErr)
		deny("failure", "provider declined the sign-in")
		http.Error(w, "The identity provider declined the sign-in. Please try again.", http.StatusUnauthorized)
		return
	}
	if err := m.Discover(r.Context()); err != nil {
		deny("failure", "identity provider unavailable")
		http.Error(w, "Sign-in is temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		deny("failure", "missing authorization code")
		http.Error(w, "Sign-in could not be completed.", http.StatusBadRequest)
		return
	}
	token, err := m.oauth.Exchange(r.Context(), code, oauth2.SetAuthURLParam("code_verifier", state.Verifier))
	if err != nil {
		slog.Warn("OIDC token exchange failed", "error", err)
		deny("failure", "token exchange failed")
		http.Error(w, "Sign-in could not be completed. Please try again.", http.StatusBadGateway)
		return
	}
	rawID, ok := token.Extra("id_token").(string)
	if !ok || rawID == "" {
		deny("failure", "missing identity token")
		http.Error(w, "The identity provider did not return an identity token.", http.StatusBadGateway)
		return
	}
	idToken, err := m.verifier.Verify(r.Context(), rawID)
	if err != nil {
		slog.Warn("ID token verification failed", "error", err)
		deny("failure", "identity token verification failed")
		http.Error(w, "Sign-in could not be verified. Please try again.", http.StatusUnauthorized)
		return
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified *bool  `json:"email_verified"`
		Name          string `json:"name"`
		PreferredName string `json:"preferred_username"`
		Picture       string `json:"picture"`
	}
	if err := idToken.Claims(&claims); err != nil {
		deny("failure", "unreadable identity claims")
		http.Error(w, "Sign-in could not be completed.", http.StatusBadGateway)
		return
	}
	if !validNonce(idToken, state.Nonce) {
		deny("failure", "nonce mismatch")
		http.Error(w, "Sign-in could not be verified. Please start again.", http.StatusBadRequest)
		return
	}
	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if email == "" {
		deny("failure", "no verified email address")
		http.Error(w, "The identity provider did not share a verified email address.", http.StatusForbidden)
		return
	}
	verified := claims.EmailVerified == nil || *claims.EmailVerified
	if !m.Allowed(email, verified) {
		slog.Warn("login denied by allowlist", "email", email)
		m.RecordAudit(r.Context(), r, audit.Event{
			ActorType:     audit.ActorAnonymous,
			ActorUsername: email,
			AuthMethod:    "oidc",
			Action:        "auth.oidc.callback.denied",
			EntityType:    "user",
			Summary:       "OIDC sign-in denied by allowlist for " + email,
			Metadata:      map[string]any{"reason": "allowlist", "email_verified": verified},
			Status:        audit.StatusDenied,
		})
		http.Error(w, "This account is not allowed to access this shelf.", http.StatusForbidden)
		return
	}
	name := claims.Name
	if name == "" {
		name = claims.PreferredName
	}
	u, err := m.UpsertUser(r.Context(), email, name, claims.Picture, verified)
	if err != nil {
		slog.Error("upsert user failed", "error", err)
		m.RecordAudit(r.Context(), r, audit.Event{
			ActorType:     audit.ActorAnonymous,
			ActorUsername: email,
			AuthMethod:    "oidc",
			Action:        "auth.oidc.callback.failure",
			EntityType:    "user",
			Summary:       "OIDC sign-in failed while provisioning " + email,
			Metadata:      map[string]any{"reason": "provisioning failed"},
			Status:        audit.StatusFailure,
		})
		http.Error(w, "Could not create your account.", http.StatusInternalServerError)
		return
	}
	if err := m.StartSession(w, r, u.ID); err != nil {
		slog.Error("create session failed", "error", err)
		m.RecordAuditActor(r.Context(), r, audit.Actor{Type: audit.ActorUser, ID: u.ID, Username: u.Email, Name: u.Name, Role: u.Role, AuthMethod: "oidc"}, audit.Event{
			Action: "auth.oidc.callback.failure", EntityType: "user", EntityID: u.ID,
			Summary:  u.Email + " signed in but the session could not be created",
			Metadata: map[string]any{"reason": "session creation failed"}, Status: audit.StatusFailure,
		})
		http.Error(w, "Could not start your session.", http.StatusInternalServerError)
		return
	}
	m.RecordAuditActor(r.Context(), r, audit.Actor{Type: audit.ActorUser, ID: u.ID, Username: u.Email, Name: u.Name, Role: u.Role, AuthMethod: "oidc"}, audit.Event{
		Action: "auth.oidc.callback.success", EntityType: "user", EntityID: u.ID,
		Summary:  u.Email + " signed in with OIDC",
		Metadata: map[string]any{"role": u.Role},
		Status:   audit.StatusSuccess,
	})
	http.Redirect(w, r, safeReturnTo(state.ReturnTo), http.StatusSeeOther)
}

func validNonce(token *oidc.IDToken, expected string) bool {
	if expected == "" {
		return true
	}
	// go-oidc does not expose nonce directly; it lives in the raw claims.
	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return false
	}
	got, _ := claims["nonce"].(string)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func safeReturnTo(v string) string {
	if v == "" || !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") || strings.ContainsAny(v, "\\\r\n\t") {
		return "/"
	}
	return v
}

func (m *Manager) Allowed(email string, verified bool) bool {
	if len(m.cfg.AllowedEmails) == 0 && len(m.cfg.AllowedDomains) == 0 {
		return true
	}
	if !verified {
		return false
	}
	for _, e := range m.cfg.AllowedEmails {
		if strings.EqualFold(e, email) {
			return true
		}
	}
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return false
	}
	domain := email[at+1:]
	for _, d := range m.cfg.AllowedDomains {
		if strings.EqualFold(strings.TrimPrefix(d, "@"), domain) {
			return true
		}
	}
	return false
}

// EnsureAdmin promotes the oldest account when an instance has users but no
// administrator, and returns the promoted user ID. The first sign-in normally
// creates an admin; this repairs databases that predate that rule, were
// restored without their admin row, or whose admin account was removed
// out-of-band. It is a no-op when an admin already exists or the instance has
// no users yet.
func (m *Manager) EnsureAdmin(ctx context.Context) (string, error) {
	var promoted string
	err := db.WithTx(ctx, m.db, func(tx *sql.Tx) error {
		var admins int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role='admin' AND is_demo=0`).Scan(&admins); err != nil {
			return err
		}
		if admins > 0 {
			return nil
		}
		var users int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_demo=0`).Scan(&users); err != nil {
			return err
		}
		if users == 0 {
			return nil
		}
		if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE is_demo=0 ORDER BY created_at ASC, id ASC LIMIT 1`).Scan(&promoted); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE users SET role='admin', updated_at=? WHERE id=?`, db.Now(), promoted)
		return err
	})
	if err != nil {
		return "", err
	}
	return promoted, nil
}

// UpsertUser creates or refreshes a local user. The first user becomes admin.
func (m *Manager) UpsertUser(ctx context.Context, email, name, avatar string, emailVerified bool) (*User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return nil, errors.New("email is required")
	}
	if !m.Allowed(email, emailVerified) {
		return nil, ErrForbidden
	}
	now := db.Now()
	var u User
	err := db.WithTx(ctx, m.db, func(tx *sql.Tx) error {
		var existing int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE is_demo=0`).Scan(&existing); err != nil {
			return err
		}
		role := "member"
		if existing == 0 {
			role = "admin"
		}
		var id string
		var matchedDemo int
		err := tx.QueryRowContext(ctx, `SELECT id,is_demo FROM users WHERE email = ?`, email).Scan(&id, &matchedDemo)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			id = newID()
			_, err = tx.ExecContext(ctx, `INSERT INTO users(id,email,name,avatar_url,role,created_at,updated_at,last_login_at) VALUES(?,?,?,?,?,?,?,?)`,
				id, email, name, avatar, role, now, now, now)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO user_settings(user_id, timezone, updated_at) VALUES(?,?,?)`, id, m.cfg.Timezone, now); err != nil {
				return err
			}
		case err != nil:
			return err
		case matchedDemo == 1:
			return fmt.Errorf("email %q belongs to the demo account", email)
		default:
			if _, err := tx.ExecContext(ctx, `UPDATE users SET email=?,
				name=CASE WHEN ?<>'' THEN ? ELSE name END,
				avatar_url=CASE WHEN ?<>'' THEN ? ELSE avatar_url END,
				last_login_at=?, updated_at=? WHERE id=?`,
				email, name, name, avatar, avatar, now, now, id); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, `SELECT id,email,name,avatar_url,role,is_demo,coalesce(last_login_at,'') FROM users WHERE id=?`, id).
			Scan(&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.Role, &u.IsDemo, &u.LastLoginAt)
	})
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// insertSession stores a session row. It takes an execer so browser logins and
// device-code exchange can share one statement without nesting transactions.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (m *Manager) insertSession(ctx context.Context, ex execer, userID, tokenHash, csrf, ip, userAgent string, now, expires time.Time) error {
	_, err := ex.ExecContext(ctx, `INSERT INTO sessions(token_hash,user_id,csrf_token,created_at,expires_at,last_seen_at,ip,user_agent) VALUES(?,?,?,?,?,?,?,?)`,
		tokenHash, userID, csrf, db.Timestamp(now), db.Timestamp(expires), db.Timestamp(now), ip, truncate(userAgent, 300))
	return err
}

// StartSession creates a fresh session and sets the cookie.
func (m *Manager) StartSession(w http.ResponseWriter, r *http.Request, userID string) error {
	raw, err := randomString(32)
	if err != nil {
		return err
	}
	csrf, err := randomString(24)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	expires := now.Add(m.cfg.SessionTTL)
	if err := m.insertSession(r.Context(), m.db, userID, hashToken(raw), csrf, r.RemoteAddr, r.UserAgent(), now, expires); err != nil {
		return err
	}
	m.setSessionCookie(w, raw, expires)
	m.recordSessionCreate(r, userID)
	return nil
}

// recordSessionCreate writes the auth.session.create audit row for a freshly
// minted browser or device session. It never stores the token or CSRF secret.
func (m *Manager) recordSessionCreate(r *http.Request, userID string) {
	actor := m.ActorFromRequest(r)
	if actor.ID == "" || actor.Type == audit.ActorAnonymous {
		actor = m.actorForUser(r.Context(), userID)
		actor.IP = m.RequestIP(r)
		actor.UserAgent = r.UserAgent()
	}
	if actor.AuthMethod == "" || actor.AuthMethod == "none" {
		actor.AuthMethod = "session"
	}
	m.RecordAuditActor(r.Context(), r, actor, audit.Event{
		Action: "auth.session.create", EntityType: "session", EntityID: userID,
		Summary:  actor.Username + " started a session",
		Metadata: map[string]any{"user_id": userID, "role": actor.Role},
		Status:   audit.StatusSuccess,
	})
}

// setSessionCookie writes the browser session cookie with an expiry driven by
// the configured session TTL. It is shared by fresh logins and sliding
// session extensions so every path keeps the same attributes and lifetime.
func (m *Manager) setSessionCookie(w http.ResponseWriter, value string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: value, Path: "/", HttpOnly: true, Secure: m.secure,
		SameSite: http.SameSiteLaxMode, Expires: expires, MaxAge: int(m.cfg.SessionTTL.Seconds()),
	})
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// LoadSession reads the session cookie and attaches auth context when valid.
func (m *Manager) LoadSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(SessionCookie)
		if err == nil && c.Value != "" {
			a, extended, err := m.sessionAuth(r, c.Value)
			if err == nil {
				if extended {
					m.setSessionCookie(w, c.Value, a.Session.ExpiresAt)
				}
				r = r.WithContext(WithAuth(r.Context(), a))
			} else if !errors.Is(err, ErrUnauthenticated) {
				slog.Warn("session lookup failed", "error", err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// sessionAuth validates a raw session token. The returned bool reports whether
// the session was sliding-extended and the caller should refresh the cookie.
func (m *Manager) sessionAuth(r *http.Request, raw string) (*AuthContext, bool, error) {
	u, s, extended, err := m.lookupSession(r.Context(), raw)
	if err != nil {
		return nil, false, err
	}
	return &AuthContext{User: u, Session: s, Via: "cookie", CSRFToken: s.CSRFToken, Scopes: []string{"read", "write", "trmnl"}}, extended, nil
}

// sessionTokenAuth accepts a session token as a bearer credential. It behaves
// like a browser session for validation and sliding expiry but never sets a
// cookie; the API uses it for sessions minted by the device authorization flow.
func (m *Manager) sessionTokenAuth(ctx context.Context, raw string) (*AuthContext, error) {
	u, s, _, err := m.lookupSession(ctx, raw)
	if err != nil {
		return nil, err
	}
	return &AuthContext{User: u, Session: s, Via: "session", CSRFToken: s.CSRFToken, Scopes: []string{"read", "write", "trmnl"}}, nil
}

// lookupSession resolves a raw session token, deleting expired rows and
// sliding the expiry once less than half the lifetime remains.
func (m *Manager) lookupSession(ctx context.Context, raw string) (*User, *Session, bool, error) {
	hash := hashToken(raw)
	nowTime := time.Now().UTC()
	now := db.Timestamp(nowTime)
	var u User
	var s Session
	var expires string
	err := m.db.QueryRowContext(ctx, `SELECT u.id,u.email,u.name,u.avatar_url,u.role,u.is_demo,coalesce(u.last_login_at,''), s.token_hash,s.user_id,s.csrf_token,s.expires_at
		FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token_hash=?`, hash).
		Scan(&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.Role, &u.IsDemo, &u.LastLoginAt, &s.TokenHash, &s.UserID, &s.CSRFToken, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, false, ErrUnauthenticated
	}
	if err != nil {
		return nil, nil, false, err
	}
	if u.IsDemo && !m.cfg.DemoUserEnabled {
		return nil, nil, false, ErrUnauthenticated
	}
	exp, _ := time.Parse(time.RFC3339, expires)
	if nowTime.After(exp) {
		_, _ = m.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=?`, hash)
		return nil, nil, false, ErrUnauthenticated
	}
	s.ExpiresAt = exp
	extended := false
	// Slide the session once less than half of its lifetime remains. This keeps
	// active users signed in while still expiring abandoned sessions.
	if remaining := exp.Sub(nowTime); m.cfg.SessionTTL > 0 && remaining < m.cfg.SessionTTL/2 {
		newExpiry := nowTime.Add(m.cfg.SessionTTL)
		_, _ = m.db.ExecContext(ctx, `UPDATE sessions SET expires_at=?, last_seen_at=? WHERE token_hash=?`,
			db.Timestamp(newExpiry), now, hash)
		s.ExpiresAt = newExpiry
		extended = true
	} else {
		_, _ = m.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at=? WHERE token_hash=? AND last_seen_at < ?`,
			now, hash, db.Timestamp(nowTime.Add(-5*time.Minute)))
	}
	return &u, &s, extended, nil
}

// SessionFromRequest resolves a browser session cookie without requiring the
// caller to be inside LoadSession. It is used by the small number of endpoints
// that must accept either a browser session or an API token.
func (m *Manager) SessionFromRequest(r *http.Request) (*AuthContext, error) {
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return nil, ErrUnauthenticated
	}
	a, _, err := m.sessionAuth(r, c.Value)
	return a, err
}

// ClearSessionCookie removes the browser session cookie.
func (m *Manager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteLaxMode})
}

// Logout deletes the current session and clears the cookie.
func (m *Manager) Logout(w http.ResponseWriter, r *http.Request) {
	actor := m.ActorFromRequest(r)
	removed := false
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		if res, err := m.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE token_hash=?`, hashToken(c.Value)); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				removed = true
			}
		}
	}
	summary := actor.Username + " signed out"
	if actor.Username == "" {
		summary = "Signed out"
	}
	event := audit.Event{
		Action: "auth.logout", EntityType: "session",
		Summary:  summary,
		Metadata: map[string]any{"removed": removed},
		Status:   audit.StatusSuccess,
	}
	m.RecordAuditActor(r.Context(), r, actor, event)
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: m.secure, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// SessionID derives the stable public identifier for a session from its stored
// token hash. Sessions are addressed by this value in the UI; the token hash
// itself never leaves the auth package. The extra hash keeps the derived value
// from being mistaken for a credential and makes collisions vanishingly rare.
func SessionID(tokenHash string) string {
	sum := sha256.Sum256([]byte("session:" + tokenHash))
	return hex.EncodeToString(sum[:12])
}

// ListSessions returns the caller's browser sessions, newest activity first.
// Expired rows are excluded; the cleanup job removes them in the background.
func (m *Manager) ListSessions(ctx context.Context, userID string) ([]SessionInfo, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT token_hash,user_id,created_at,last_seen_at,expires_at,ip,user_agent
		FROM sessions WHERE user_id=? AND expires_at >= ? ORDER BY last_seen_at DESC, created_at DESC`, userID, db.Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionInfo
	for rows.Next() {
		var tokenHash string
		var s SessionInfo
		if err := rows.Scan(&tokenHash, &s.UserID, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt, &s.IP, &s.UserAgent); err != nil {
			return nil, err
		}
		s.ID = SessionID(tokenHash)
		out = append(out, s)
	}
	return out, rows.Err()
}

// RevokeSession deletes one of the caller's sessions, addressed by its public
// identifier. A session belonging to another user, or an unknown identifier,
// yields ErrNotFound so callers render 404 rather than revealing that the row
// exists.
func (m *Manager) RevokeSession(ctx context.Context, userID, sessionID string) error {
	if sessionID == "" {
		return ErrNotFound
	}
	rows, err := m.db.QueryContext(ctx, `SELECT token_hash FROM sessions WHERE user_id=?`, userID)
	if err != nil {
		return err
	}
	var match string
	for rows.Next() {
		var tokenHash string
		if err := rows.Scan(&tokenHash); err != nil {
			rows.Close()
			return err
		}
		if SessionID(tokenHash) == sessionID {
			match = tokenHash
			break
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if match == "" {
		return ErrNotFound
	}
	res, err := m.db.ExecContext(ctx, `DELETE FROM sessions WHERE user_id=? AND token_hash=?`, userID, match)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		m.recordForUser(ctx, userID, audit.Event{
			Action: "auth.session.revoke", EntityType: "session", EntityID: sessionID,
			Summary:  "tried to revoke a session that was not found",
			Metadata: map[string]any{"session_id": sessionID}, Status: audit.StatusFailure,
		})
		return ErrNotFound
	}
	m.recordForUser(ctx, userID, audit.Event{
		Action: "auth.session.revoke", EntityType: "session", EntityID: sessionID,
		Summary:  "revoked a browser session",
		Metadata: map[string]any{"session_id": sessionID}, Status: audit.StatusSuccess,
	})
	return nil
}

// CleanupSessions removes expired session rows and expired device
// authorization requests.
func (m *Manager) CleanupSessions(ctx context.Context) error {
	now := db.Now()
	if _, err := m.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, now); err != nil {
		return err
	}
	m.cleanupDeviceAuthorizations(ctx)
	return nil
}

// RequireCSRF protects unsafe cookie-authenticated requests.
func (m *Manager) RequireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ") {
			next.ServeHTTP(w, r)
			return
		}
		a := FromContext(r.Context())
		if a == nil || a.Session == nil {
			next.ServeHTTP(w, r)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			base, _ := url.Parse(m.cfg.BaseURL)
			if err != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
				m.RecordAudit(r.Context(), r, audit.Event{Action: "auth.csrf.failure", EntityType: "request",
					Status: audit.StatusDenied, Summary: "rejected a cross-origin state-changing request",
					Metadata: map[string]any{"reason": "origin mismatch", "method": r.Method, "path": r.URL.Path}})
				http.Error(w, "cross-origin request rejected", http.StatusForbidden)
				return
			}
		}
		token := r.Header.Get(CSRFHeader)
		if token == "" {
			token = r.FormValue("csrf_token")
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(a.CSRFToken)) != 1 {
			m.RecordAudit(r.Context(), r, audit.Event{Action: "auth.csrf.failure", EntityType: "request",
				Status: audit.StatusDenied, Summary: "rejected a state-changing request with an invalid CSRF token",
				Metadata: map[string]any{"reason": "invalid CSRF token", "method": r.Method, "path": r.URL.Path}})
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// AuthenticateBearer accepts personal tokens, session tokens, or OIDC JWTs.
func (m *Manager) AuthenticateBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if !strings.HasPrefix(header, "Bearer ") {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "A bearer token is required.", nil)
			return
		}
		raw := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		a, err := m.TokenAuth(r.Context(), raw)
		if err != nil {
			switch r.Method {
			case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
				m.RecordAudit(r.Context(), r, audit.Event{
					ActorType: audit.ActorAnonymous, AuthMethod: "bearer", Action: "auth.api.unauthorized",
					EntityType: "request", Status: audit.StatusDenied,
					Summary:  "rejected an unauthenticated " + r.Method + " request to " + r.URL.Path,
					Metadata: map[string]any{"method": r.Method, "path": r.URL.Path, "reason": "invalid or expired token"},
				})
			}
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "The token is invalid or expired.", nil)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithAuth(r.Context(), a)))
	})
}

func (m *Manager) TokenAuth(ctx context.Context, raw string) (*AuthContext, error) {
	if strings.HasPrefix(raw, "bg_") {
		return m.personalTokenAuth(ctx, raw)
	}
	a, err := m.sessionTokenAuth(ctx, raw)
	if err == nil {
		return a, nil
	}
	if !errors.Is(err, ErrUnauthenticated) {
		return nil, err
	}
	return m.jwtAuth(ctx, raw)
}

func (m *Manager) personalTokenAuth(ctx context.Context, raw string) (*AuthContext, error) {
	var t Token
	var u User
	var scopes, lastUsed, revoked sql.NullString
	err := m.db.QueryRowContext(ctx, `SELECT t.id,t.user_id,t.name,t.prefix,t.scopes,t.created_at,t.last_used_at,t.revoked_at,
		u.id,u.email,u.name,u.avatar_url,u.role,u.is_demo,coalesce(u.last_login_at,'')
		FROM api_tokens t JOIN users u ON u.id=t.user_id WHERE t.token_hash=?`, hashToken(raw)).
		Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &scopes, &t.CreatedAt, &lastUsed, &revoked,
			&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.Role, &u.IsDemo, &u.LastLoginAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	if u.IsDemo && !m.cfg.DemoUserEnabled {
		return nil, ErrUnauthenticated
	}
	t.Scopes = strings.Fields(scopes.String)
	if revoked.Valid && revoked.String != "" {
		return nil, ErrUnauthenticated
	}
	t.LastUsedAt = lastUsed.String
	if _, err := m.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=?`, db.Now(), t.ID); err != nil {
		slog.Warn("update token last used", "error", err)
	}
	return &AuthContext{User: &u, Token: &t, Scopes: t.Scopes, Via: "token"}, nil
}

func (m *Manager) jwtAuth(ctx context.Context, raw string) (*AuthContext, error) {
	if err := m.Discover(ctx); err != nil {
		return nil, ErrUnauthenticated
	}
	idToken, err := m.verifier.Verify(ctx, raw)
	if err != nil {
		return nil, ErrUnauthenticated
	}
	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return nil, ErrUnauthenticated
	}
	var u User
	err = m.db.QueryRowContext(ctx, `SELECT id,email,name,avatar_url,role,is_demo,coalesce(last_login_at,'') FROM users WHERE email=?`, strings.ToLower(claims.Email)).
		Scan(&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.Role, &u.IsDemo, &u.LastLoginAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, err
	}
	return &AuthContext{User: &u, Via: "jwt", Scopes: []string{"read", "write"}}, nil
}

// CreateToken returns the raw secret exactly once and stores its hash.
func (m *Manager) CreateToken(ctx context.Context, userID, name string, scopes []string) (string, *Token, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "API token"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	allowed := map[string]bool{"read": true, "write": true, "trmnl": true}
	seen := map[string]bool{}
	clean := make([]string, 0, len(scopes))
	for _, s := range scopes {
		if !allowed[s] {
			return "", nil, fmt.Errorf("unknown scope %q", s)
		}
		if !seen[s] {
			seen[s] = true
			clean = append(clean, s)
		}
	}
	if len(clean) == 0 {
		clean = []string{"read"}
	}
	// A write token implies read access; keep the stored scopes explicit.
	secret, err := randomString(32)
	if err != nil {
		return "", nil, err
	}
	raw := "bg_" + secret
	t := &Token{ID: newID(), UserID: userID, Name: name, Prefix: raw[:11], Scopes: clean, CreatedAt: db.Now()}
	_, err = m.db.ExecContext(ctx, `INSERT INTO api_tokens(id,user_id,name,token_hash,prefix,scopes,created_at) VALUES(?,?,?,?,?,?,?)`,
		t.ID, userID, name, hashToken(raw), t.Prefix, strings.Join(clean, " "), t.CreatedAt)
	if err != nil {
		return "", nil, err
	}
	m.recordForUser(ctx, userID, audit.Event{
		Action: "auth.token.create", EntityType: "token", EntityID: t.ID,
		Summary:  "created API token " + t.Name,
		Metadata: map[string]any{"token_id": t.ID, "token_name": t.Name, "token_prefix": t.Prefix, "scopes": clean},
		Status:   audit.StatusSuccess,
	})
	return raw, t, nil
}

// EnsurePersonalToken creates or replaces a personal token with a known secret.
// It is used by the demo account so the published credential survives restarts.
func (m *Manager) EnsurePersonalToken(ctx context.Context, userID, name, raw string, scopes []string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("token name is required")
	}
	if !strings.HasPrefix(raw, "bg_") {
		return errors.New("token must begin with bg_")
	}
	if len(raw) < 11 {
		return errors.New("token is too short")
	}
	return db.WithTx(ctx, m.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM api_tokens WHERE user_id=? AND name=?`, userID, name); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO api_tokens(id,user_id,name,token_hash,prefix,scopes,created_at) VALUES(?,?,?,?,?,?,?)`,
			newID(), userID, name, hashToken(raw), raw[:11], strings.Join(scopes, " "), db.Now())
		return err
	})
}

func (m *Manager) ListTokens(ctx context.Context, userID string) ([]Token, error) {
	rows, err := m.db.QueryContext(ctx, `SELECT id,user_id,name,prefix,scopes,created_at,coalesce(last_used_at,''),coalesce(revoked_at,'') FROM api_tokens WHERE user_id=? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var t Token
		var scopes string
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &scopes, &t.CreatedAt, &t.LastUsedAt, &t.RevokedAt); err != nil {
			return nil, err
		}
		t.Scopes = strings.Fields(scopes)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (m *Manager) RevokeToken(ctx context.Context, userID, tokenID string) error {
	res, err := m.db.ExecContext(ctx, `UPDATE api_tokens SET revoked_at=? WHERE id=? AND user_id=? AND revoked_at IS NULL`, db.Now(), tokenID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		m.recordForUser(ctx, userID, audit.Event{
			Action: "auth.token.revoke", EntityType: "token", EntityID: tokenID,
			Summary:  "tried to revoke an API token that was not found",
			Metadata: map[string]any{"token_id": tokenID}, Status: audit.StatusFailure,
		})
		return ErrNotFound
	}
	m.recordForUser(ctx, userID, audit.Event{
		Action: "auth.token.revoke", EntityType: "token", EntityID: tokenID,
		Summary:  "revoked API token " + tokenID,
		Metadata: map[string]any{"token_id": tokenID}, Status: audit.StatusSuccess,
	})
	return nil
}

// RequireScope guards API handlers.
func RequireScope(scope string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !HasScope(r.Context(), scope) {
			writeAPIError(w, http.StatusForbidden, "insufficient_scope", "This token lacks the required scope.", map[string]string{"scope": scope})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeAPIError(w http.ResponseWriter, status int, code, message string, fields map[string]string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.WriteHeader(status)
	payload := map[string]any{"error": map[string]any{"code": code, "message": message}}
	if len(fields) > 0 {
		payload["error"].(map[string]any)["fields"] = fields
	}
	_ = json.NewEncoder(w).Encode(payload)
}

// UserSettings is the per-user configuration needed by the web layer.
type UserSettings struct {
	UserID              string
	BGGUsername         string
	BGGVerifiedAt       string
	SyncEnabled         bool
	SyncIntervalSeconds int
	Theme               string
	Timezone            string
	AnalyticsOptOut     bool
}

func (m *Manager) Settings(ctx context.Context, userID string) (UserSettings, error) {
	var s UserSettings
	s.UserID = userID
	var enabled, analyticsOptOut int
	err := m.db.QueryRowContext(ctx, `SELECT bgg_username,coalesce(bgg_username_verified_at,''),bgg_sync_enabled,bgg_sync_interval_seconds,theme,timezone,analytics_opt_out FROM user_settings WHERE user_id=?`, userID).
		Scan(&s.BGGUsername, &s.BGGVerifiedAt, &enabled, &s.SyncIntervalSeconds, &s.Theme, &s.Timezone, &analyticsOptOut)
	if errors.Is(err, sql.ErrNoRows) {
		return UserSettings{UserID: userID, Theme: "system", Timezone: m.cfg.Timezone, SyncEnabled: true, SyncIntervalSeconds: 21600}, nil
	}
	s.SyncEnabled = enabled == 1
	s.AnalyticsOptOut = analyticsOptOut == 1
	return s, err
}

// SetAnalyticsOptOut records the user's analytics preference.
func (m *Manager) SetAnalyticsOptOut(ctx context.Context, userID string, optOut bool) error {
	if err := m.EnsureSettings(ctx, userID); err != nil {
		return err
	}
	_, err := m.db.ExecContext(ctx, `UPDATE user_settings SET analytics_opt_out=?, updated_at=? WHERE user_id=?`,
		boolInt(optOut), db.Now(), userID)
	return err
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (m *Manager) EnsureSettings(ctx context.Context, userID string) error {
	_, err := m.db.ExecContext(ctx, `INSERT INTO user_settings(user_id, timezone, updated_at) VALUES(?,?,?) ON CONFLICT(user_id) DO NOTHING`, userID, m.cfg.Timezone, db.Now())
	return err
}
