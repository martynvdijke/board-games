// Package audit stores an append-only account and operation audit trail in
// SQLite and exposes a filtered, paginated reader for the admin viewer.
//
// The package is deliberately independent of the auth and web layers: callers
// supply an actor snapshot and the client IP they resolved, so it can be used
// from handlers, background jobs and tests without an import cycle. Metadata is
// an allow-list by construction: suspicious keys (passwords, tokens, cookies,
// API keys, hashes, secrets) are dropped before anything is written, and raw
// request bodies are never accepted by this package.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// DefaultLimit is the page size used when a query does not ask for one.
	DefaultLimit = 50
	// MaxLimit caps a single query page.
	MaxLimit = 200
	// maxUserAgent bounds the stored User-Agent.
	maxUserAgent = 300
	// maxSummary bounds the human-readable summary.
	maxSummary = 500
	// maxField bounds actor snapshot fields.
	maxField = 200
	// maxMetadataBytes bounds the serialised JSON detail.
	maxMetadataBytes = 8192
	// maxValueLen bounds a single metadata string value.
	maxValueLen = 400
)

// Outcome values accepted by the table check constraint.
const (
	StatusSuccess = "success"
	StatusFailure = "failure"
	StatusDenied  = "denied"
)

// Actor types.
const (
	ActorUser      = "user"
	ActorAdmin     = "admin"
	ActorSystem    = "system"
	ActorGuest     = "guest"
	ActorDevice    = "device"
	ActorAPIToken  = "api_token"
	ActorAnonymous = "anonymous"
)

// Actor is the snapshot of who performed an action. It is copied into the row
// so the trail survives account renames and deletions.
type Actor struct {
	Type       string
	ID         string
	Username   string
	Name       string
	Role       string
	AuthMethod string
	IP         string
	UserAgent  string
}

// Event is one audit row to append.
type Event struct {
	CreatedAt     string
	ActorType     string
	ActorID       string
	ActorUsername string
	ActorName     string
	ActorRole     string
	AuthMethod    string
	IP            string
	UserAgent     string
	Action        string
	EntityType    string
	EntityID      string
	Summary       string
	Metadata      map[string]any
	Status        string
}

// Entry is a stored audit row read back from SQLite.
type Entry struct {
	ID            int64  `json:"id"`
	CreatedAt     string `json:"created_at"`
	ActorType     string `json:"actor_type"`
	ActorID       string `json:"actor_id"`
	ActorUsername string `json:"actor_username"`
	ActorName     string `json:"actor_name"`
	ActorRole     string `json:"actor_role"`
	AuthMethod    string `json:"auth_method"`
	IP            string `json:"ip"`
	UserAgent     string `json:"user_agent"`
	Action        string `json:"action"`
	EntityType    string `json:"entity_type"`
	EntityID      string `json:"entity_id"`
	Summary       string `json:"summary"`
	Metadata      string `json:"metadata"`
	Status        string `json:"status"`
}

// Query filters a listing. Zero values mean "no filter".
type Query struct {
	Actor      string
	Action     string
	EntityType string
	EntityID   string
	IP         string
	Status     string
	From       string // YYYY-MM-DD or RFC3339
	To         string // YYYY-MM-DD or RFC3339
	Limit      int
	Offset     int
}

// Page is one filtered slice of the trail plus the total match count.
type Page struct {
	Entries []Entry `json:"entries"`
	Total   int     `json:"total"`
	Limit   int     `json:"limit"`
	Offset  int     `json:"offset"`
}

// Record appends one event. A nil database is treated as "audit disabled" and
// silently ignored so callers and tests without a store never fail a request.
func Record(ctx context.Context, database *sql.DB, ev Event) error {
	if database == nil {
		return nil
	}
	action := strings.TrimSpace(ev.Action)
	if action == "" {
		return errors.New("audit: action is required")
	}
	if ev.CreatedAt == "" {
		ev.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	status := strings.TrimSpace(ev.Status)
	switch status {
	case StatusSuccess, StatusFailure, StatusDenied:
	case "":
		status = StatusSuccess
	default:
		status = StatusFailure
	}
	actorType := strings.TrimSpace(ev.ActorType)
	if actorType == "" {
		actorType = ActorUser
	}
	metadata, err := encodeMetadata(ev.Metadata)
	if err != nil {
		return fmt.Errorf("audit: encode metadata: %w", err)
	}
	_, err = database.ExecContext(ctx, `INSERT INTO audit_log
		(created_at, actor_type, actor_id, actor_username, actor_name, actor_role, auth_method,
		 ip, user_agent, action, entity_type, entity_id, summary, metadata, status)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		ev.CreatedAt, clip(actorType, 32), clip(ev.ActorID, maxField), clip(ev.ActorUsername, maxField),
		clip(ev.ActorName, maxField), clip(ev.ActorRole, 32), clip(ev.AuthMethod, 32), clip(ev.IP, 100),
		clip(ev.UserAgent, maxUserAgent), clip(action, 120), clip(ev.EntityType, 60), clip(ev.EntityID, 120),
		clip(ev.Summary, maxSummary), metadata, status)
	if err != nil {
		return fmt.Errorf("audit: insert: %w", err)
	}
	return nil
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	// Trim without splitting a multi-byte rune.
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}

// encodeMetadata produces the safe JSON blob: sensitive keys are dropped and
// oversized values are truncated before serialisation.
func encodeMetadata(meta map[string]any) (string, error) {
	if len(meta) == 0 {
		return "{}", nil
	}
	clean := sanitizeMap(meta)
	if len(clean) == 0 {
		return "{}", nil
	}
	data, err := json.Marshal(clean)
	if err != nil {
		return "{}", err
	}
	if len(data) > maxMetadataBytes {
		return `{"truncated":true}`, nil
	}
	return string(data), nil
}

// sensitiveKey reports whether a metadata key may carry a credential. Keys that
// name a token/secret resource by its public identifier (for example
// token_id, token_name, token_prefix) remain allowed because they never hold
// the secret itself.
func sensitiveKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return true
	}
	// Public identifiers/snapshots of a secret-bearing object are safe.
	switch {
	case strings.HasSuffix(k, "_id"), strings.HasSuffix(k, "_name"), strings.HasSuffix(k, "_prefix"),
		strings.HasSuffix(k, "_count"), strings.HasSuffix(k, "_set"), strings.HasSuffix(k, "_enabled"):
		for _, marker := range []string{"password", "secret", "cookie", "authorization", "credential", "private"} {
			if strings.Contains(k, marker) {
				return true
			}
		}
		return false
	}
	for _, marker := range []string{
		"password", "passwd", "secret", "token", "cookie", "authorization", "apikey", "api_key",
		"api-key", "credential", "private", "csrf", "bearer", "hash", "session", "otp", "signature",
		"service_account", "serviceaccount",
	} {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

func sanitizeMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if sensitiveKey(k) {
			continue
		}
		out[k] = sanitizeValue(v)
	}
	return out
}

func sanitizeValue(v any) any {
	switch val := v.(type) {
	case nil, bool, int, int64, int32, float64, float32, json.Number:
		return val
	case string:
		return clip(val, maxValueLen)
	case []string:
		out := make([]string, 0, len(val))
		for _, s := range val {
			out = append(out, clip(s, maxValueLen))
		}
		return out
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			out = append(out, sanitizeValue(item))
		}
		return out
	case map[string]any:
		return sanitizeMap(val)
	default:
		// Unknown structs/pointers are round-tripped so only JSON-safe scalar
		// content survives; a failing conversion is omitted rather than stored.
		data, err := json.Marshal(val)
		if err != nil {
			return nil
		}
		var generic any
		if err := json.Unmarshal(data, &generic); err != nil {
			return nil
		}
		return sanitizeValue(generic)
	}
}

// List returns matching entries newest first, with the total match count.
func List(ctx context.Context, database *sql.DB, q Query) (Page, error) {
	page := Page{Limit: q.Limit, Offset: q.Offset}
	if database == nil {
		return page, errors.New("audit: database is nil")
	}
	if q.Limit <= 0 {
		page.Limit = DefaultLimit
	}
	if page.Limit > MaxLimit {
		page.Limit = MaxLimit
	}
	if q.Offset < 0 {
		page.Offset = 0
	}

	var where []string
	var args []any
	if v := strings.TrimSpace(q.Actor); v != "" {
		like := "%" + escapeLike(v) + "%"
		where = append(where, `(actor_username LIKE ? ESCAPE '\' OR actor_name LIKE ? ESCAPE '\' OR actor_id = ?)`)
		args = append(args, like, like, v)
	}
	if v := strings.TrimSpace(q.Action); v != "" {
		// An action filter matches the exact action and its dotted family, so
		// "auth.login" covers auth.login.success and auth.login.failure.
		where = append(where, `(action = ? OR action LIKE ? ESCAPE '\')`)
		args = append(args, v, escapeLike(v)+".%")
	}
	if v := strings.TrimSpace(q.EntityType); v != "" {
		where = append(where, `entity_type = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.EntityID); v != "" {
		where = append(where, `entity_id = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.IP); v != "" {
		where = append(where, `ip = ?`)
		args = append(args, v)
	}
	if v := strings.TrimSpace(q.Status); v != "" {
		where = append(where, `status = ?`)
		args = append(args, v)
	}
	if from, ok := boundTime(q.From, false); ok {
		where = append(where, `created_at >= ?`)
		args = append(args, from)
	}
	if to, ok := boundTime(q.To, true); ok {
		where = append(where, `created_at <= ?`)
		args = append(args, to)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`+clause, args...).Scan(&page.Total); err != nil {
		return page, fmt.Errorf("audit: count: %w", err)
	}
	rows, err := database.QueryContext(ctx, `SELECT id,created_at,actor_type,actor_id,actor_username,actor_name,actor_role,
		auth_method,ip,user_agent,action,entity_type,entity_id,summary,metadata,status FROM audit_log`+clause+
		` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, append(args, page.Limit, page.Offset)...)
	if err != nil {
		return page, fmt.Errorf("audit: list: %w", err)
	}
	defer rows.Close()
	page.Entries = []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.ActorType, &e.ActorID, &e.ActorUsername, &e.ActorName, &e.ActorRole,
			&e.AuthMethod, &e.IP, &e.UserAgent, &e.Action, &e.EntityType, &e.EntityID, &e.Summary, &e.Metadata, &e.Status); err != nil {
			return page, fmt.Errorf("audit: scan: %w", err)
		}
		page.Entries = append(page.Entries, e)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	return page, nil
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// boundTime normalises a date or RFC3339 bound into the stored UTC timestamp
// form. A bare YYYY-MM-DD end bound is inclusive of that whole day.
func boundTime(raw string, end bool) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC().Format(time.RFC3339), true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		if end {
			return t.UTC().Add(24*time.Hour - time.Second).Format(time.RFC3339), true
		}
		return t.UTC().Format(time.RFC3339), true
	}
	return "", false
}

// recorder tracks whether a request already wrote a rich audit row, so the
// fallback middleware does not double-log it.
type recorderKey struct{}

type recorder struct {
	recorded bool
}

// WithRecorder attaches a request-scoped recorder to ctx and returns it. The
// fallback middleware uses it to tell an explicit audit call from an
// unrecorded mutation.
func WithRecorder(ctx context.Context) (context.Context, bool) {
	if r, _ := ctx.Value(recorderKey{}).(*recorder); r != nil {
		return ctx, r.recorded
	}
	r := &recorder{}
	return context.WithValue(ctx, recorderKey{}, r), false
}

// MarkRecorded flags the request's recorder as having an explicit audit row.
// It is a no-op outside the fallback middleware.
func MarkRecorded(ctx context.Context) {
	if r, _ := ctx.Value(recorderKey{}).(*recorder); r != nil {
		r.recorded = true
	}
}

// Recorded reports whether an explicit audit row was written for this request.
func Recorded(ctx context.Context) bool {
	if r, _ := ctx.Value(recorderKey{}).(*recorder); r != nil {
		return r.recorded
	}
	return false
}
