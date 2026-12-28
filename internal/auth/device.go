package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"
	"net/url"
	"strings"
	"time"

	"boardgames/internal/audit"
	"boardgames/internal/db"
)

const (
	// DeviceCodeTTL is how long the companion has to complete the browser
	// approval before the pending request expires.
	DeviceCodeTTL = 10 * time.Minute
	// DevicePollInterval is the minimum interval, in seconds, the companion
	// should wait between token polls.
	DevicePollInterval = 2
)

const (
	// deviceUserCodeAlphabet excludes visually ambiguous characters (I, O, 0,
	// 1) and is exactly 32 symbols so random selection stays unbiased.
	deviceUserCodeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	deviceUserCodeLen      = 6
	// legacyDeviceUserCodeLen is the pre-pairing 8-character code length. Old
	// codes stay acceptable during the overlap window and are stored with a
	// dash between the two groups.
	legacyDeviceUserCodeLen = 8
)

var (
	ErrDevicePending = errors.New("device authorization pending")
	ErrDeviceDenied  = errors.New("device authorization denied")
	ErrDeviceExpired = errors.New("device authorization expired")
	ErrDeviceInvalid = errors.New("device authorization invalid")
)

// DeviceStart is the payload returned when the app begins a device login.
type DeviceStart struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               int
	Interval                int
}

// DeviceRequest describes a pending or completed request as shown on the
// browser approval page. State is "pending", "approved", "denied", "expired"
// or "invalid".
type DeviceRequest struct {
	UserCode  string
	Device    string
	IP        string
	CreatedAt string
	ExpiresAt string
	State     string
}

// DeviceToken is the bearer session issued once the browser approves a request.
type DeviceToken struct {
	Token     string
	ExpiresAt time.Time
	User      *User
}

// normalizeUserCode canonicalises user-entered codes: uppercase, spaces, dashes
// and underscores stripped. A 6-character code is returned in wire form
// (K7M4QX); a legacy 8-character code is returned grouped (ABCD-EFGH). The
// second return value reports whether the code is in the legacy format.
func normalizeUserCode(raw string) (string, bool, bool) {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		switch r {
		case ' ', '\t', '\r', '\n', '-', '_':
			continue
		}
		b.WriteRune(r)
	}
	code := b.String()
	if len(code) == deviceUserCodeLen && allInAlphabet(code, deviceUserCodeAlphabet) {
		return code, false, true
	}
	if len(code) == legacyDeviceUserCodeLen && allInAlphabet(code, deviceUserCodeAlphabet) {
		return code[:4] + "-" + code[4:], true, true
	}
	return code, false, false
}

func allInAlphabet(s, alphabet string) bool {
	for _, r := range s {
		if !strings.ContainsRune(alphabet, r) {
			return false
		}
	}
	return true
}

// userCodeKeys returns the stored forms that can identify a normalized code.
// New rows store only the SHA-256 hash; legacy rows stored the plaintext
// grouped code (and, briefly, the ungrouped form).
func userCodeKeys(normalized string, legacy bool) []string {
	keys := []string{hashToken(normalized)}
	if legacy {
		keys = append(keys, normalized, strings.ReplaceAll(normalized, "-", ""))
	}
	return keys
}

func generateUserCode() (string, error) {
	max := big.NewInt(int64(len(deviceUserCodeAlphabet)))
	var b strings.Builder
	for i := 0; i < deviceUserCodeLen; i++ {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(deviceUserCodeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// cleanupDeviceAuthorizations removes expired requests and prunes terminal
// (consumed, denied or approved) rows once their usefulness has passed.
func (m *Manager) cleanupDeviceAuthorizations(ctx context.Context) {
	_, _ = m.db.ExecContext(ctx, `DELETE FROM device_authorizations WHERE expires_at < ?`, db.Now())
	m.pruneTerminalDeviceAuthorizations(ctx)
}

func (m *Manager) pruneTerminalDeviceAuthorizations(ctx context.Context) {
	cutoff := db.Timestamp(time.Now().UTC().Add(-24 * time.Hour))
	_, _ = m.db.ExecContext(ctx, `DELETE FROM device_authorizations
		WHERE (consumed_at IS NOT NULL OR denied_at IS NOT NULL) AND created_at < ?`, cutoff)
}

// StartDeviceAuthorization creates a pending device login request. The raw
// device code and user code are returned once; only their hashes are stored.
func (m *Manager) StartDeviceAuthorization(ctx context.Context, ip, deviceName string) (*DeviceStart, error) {
	m.cleanupDeviceAuthorizations(ctx)
	deviceCode, err := randomString(32)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	var userCode string
	var inserted bool
	for attempt := 0; attempt < 3; attempt++ {
		userCode, err = generateUserCode()
		if err != nil {
			return nil, err
		}
		res, execErr := m.db.ExecContext(ctx, `INSERT INTO device_authorizations(device_code_hash,user_code,created_at,expires_at,ip,user_agent) VALUES(?,?,?,?,?,?)`,
			hashToken(deviceCode), hashToken(userCode), db.Timestamp(now), db.Timestamp(now.Add(DeviceCodeTTL)),
			truncate(ip, 100), truncate(deviceName, 300))
		if execErr == nil {
			_, _ = res.RowsAffected()
			inserted = true
			break
		}
		err = execErr
		// A collision on the unique user code hash is the only recoverable
		// failure; retry with a fresh code. Any other error is returned below.
		if !strings.Contains(strings.ToLower(execErr.Error()), "unique") {
			return nil, execErr
		}
	}
	if !inserted {
		return nil, err
	}
	deviceActor := audit.Actor{Type: audit.ActorDevice, AuthMethod: "device", IP: ip, UserAgent: deviceName}
	if a, ok := auditActorFromContext(ctx); ok {
		deviceActor.IP = a.IP
		deviceActor.UserAgent = a.UserAgent
		if deviceActor.IP == "" {
			deviceActor.IP = ip
		}
	}
	m.RecordAuditActor(ctx, nil, deviceActor, audit.Event{
		Action: "auth.device.start", EntityType: "device",
		Summary:  "device sign-in requested by " + deviceName,
		Metadata: map[string]any{"device_name": deviceName, "user_code": userCode},
		Status:   audit.StatusSuccess,
	})
	verificationURI := strings.TrimRight(m.cfg.BaseURL, "/") + "/auth/device"
	return &DeviceStart{
		DeviceCode:              deviceCode,
		UserCode:                userCode,
		VerificationURI:         verificationURI,
		VerificationURIComplete: verificationURI + "?code=" + url.QueryEscape(userCode),
		ExpiresIn:               int(DeviceCodeTTL.Seconds()),
		Interval:                DevicePollInterval,
	}, nil
}

func inPlaceholders(keys []string) (string, []any) {
	parts := make([]string, len(keys))
	args := make([]any, len(keys))
	for i, k := range keys {
		parts[i] = "?"
		args[i] = k
	}
	return strings.Join(parts, ","), args
}

// GetDeviceRequest looks up a request by its human-readable code. Unknown or
// malformed codes yield ErrNotFound; an expired row reports State "expired".
func (m *Manager) GetDeviceRequest(ctx context.Context, userCode string) (*DeviceRequest, error) {
	code, legacy, ok := normalizeUserCode(userCode)
	if !ok {
		return nil, ErrNotFound
	}
	keys := userCodeKeys(code, legacy)
	placeholders, args := inPlaceholders(keys)
	var req DeviceRequest
	var userID, approvedAt, deniedAt, consumedAt sql.NullString
	query := `SELECT user_code,user_agent,ip,created_at,expires_at,user_id,approved_at,denied_at,consumed_at
		FROM device_authorizations WHERE user_code IN (` + placeholders + `)`
	err := m.db.QueryRowContext(ctx, query, args...).
		Scan(&req.UserCode, &req.Device, &req.IP, &req.CreatedAt, &req.ExpiresAt, &userID, &approvedAt, &deniedAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	req.UserCode = code
	switch {
	case req.ExpiresAt < db.Now():
		req.State = "expired"
	case deniedAt.Valid && deniedAt.String != "":
		req.State = "denied"
	case approvedAt.Valid && approvedAt.String != "":
		// An approved request stays approved even after the app has consumed
		// it, so the browser tab can still show the success state on refresh.
		req.State = "approved"
	default:
		req.State = "pending"
	}
	return &req, nil
}

// ApproveDeviceAuthorization binds a pending request to the signed-in user.
// Approving an already-approved request for the same user is idempotent.
func (m *Manager) ApproveDeviceAuthorization(ctx context.Context, userID, userCode string) error {
	code, legacy, ok := normalizeUserCode(userCode)
	if !ok {
		m.recordForUser(ctx, userID, audit.Event{
			Action: "auth.device.approve", EntityType: "device",
			Summary:  "tried to approve a malformed device code",
			Metadata: map[string]any{"outcome": "invalid_code"}, Status: audit.StatusFailure,
		})
		return ErrNotFound
	}
	keys := userCodeKeys(code, legacy)
	placeholders, args := inPlaceholders(keys)
	now := db.Now()
	updateArgs := append([]any{userID, now}, args...)
	updateArgs = append(updateArgs, now)
	res, err := m.db.ExecContext(ctx, `UPDATE device_authorizations SET user_id=?, approved_at=?
		WHERE user_code IN (`+placeholders+`) AND user_id IS NULL AND approved_at IS NULL AND denied_at IS NULL
		AND consumed_at IS NULL AND expires_at>=?`, updateArgs...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		m.recordForUser(ctx, userID, audit.Event{
			Action: "auth.device.approve", EntityType: "device",
			Summary:  "approved a device sign-in request",
			Metadata: map[string]any{"outcome": "approved"}, Status: audit.StatusSuccess,
		})
		return nil
	}
	// No row changed: allow repeating an approval by the same user while the
	// request is still live; everything else is treated as not found.
	var existingUser sql.NullString
	var expiresAt string
	var approvedAt, deniedAt, consumedAt sql.NullString
	query := `SELECT user_id,expires_at,approved_at,denied_at,consumed_at FROM device_authorizations WHERE user_code IN (` + placeholders + `)`
	err = m.db.QueryRowContext(ctx, query, args...).
		Scan(&existingUser, &expiresAt, &approvedAt, &deniedAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if existingUser.Valid && existingUser.String == userID &&
		approvedAt.Valid && approvedAt.String != "" &&
		!(deniedAt.Valid && deniedAt.String != "") &&
		!(consumedAt.Valid && consumedAt.String != "") &&
		expiresAt >= now {
		return nil
	}
	m.recordForUser(ctx, userID, audit.Event{
		Action: "auth.device.approve", EntityType: "device",
		Summary:  "tried to approve an invalid or already handled device request",
		Metadata: map[string]any{"outcome": "not_found"}, Status: audit.StatusFailure,
	})
	return ErrNotFound
}

// DenyDeviceAuthorization marks a pending request as denied so the app's poll
// stops waiting and reports access_denied.
func (m *Manager) DenyDeviceAuthorization(ctx context.Context, userID, userCode string) error {
	code, legacy, ok := normalizeUserCode(userCode)
	if !ok {
		return ErrNotFound
	}
	// userID is accepted for symmetry with ApproveDeviceAuthorization and to
	// keep callers scoped; pending rows have no owner yet.
	_ = userID
	keys := userCodeKeys(code, legacy)
	placeholders, args := inPlaceholders(keys)
	now := db.Now()
	updateArgs := append([]any{now}, args...)
	updateArgs = append(updateArgs, now)
	res, err := m.db.ExecContext(ctx, `UPDATE device_authorizations SET denied_at=?
		WHERE user_code IN (`+placeholders+`) AND approved_at IS NULL AND denied_at IS NULL
		AND consumed_at IS NULL AND expires_at>=?`, updateArgs...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		m.recordForUser(ctx, userID, audit.Event{
			Action: "auth.device.deny", EntityType: "device",
			Summary:  "tried to deny an invalid or already handled device request",
			Metadata: map[string]any{"outcome": "not_found"}, Status: audit.StatusFailure,
		})
		return ErrNotFound
	}
	m.recordForUser(ctx, userID, audit.Event{
		Action: "auth.device.deny", EntityType: "device",
		Summary:  "denied a device sign-in request",
		Metadata: map[string]any{"outcome": "denied"}, Status: audit.StatusSuccess,
	})
	return nil
}

// PollDeviceAuthorization exchanges an approved device code for a fresh bearer
// session token. Each approved request can be consumed only once.
func (m *Manager) PollDeviceAuthorization(ctx context.Context, deviceCode string) (*DeviceToken, error) {
	m.pruneTerminalDeviceAuthorizations(ctx)
	hash := hashToken(deviceCode)
	// pollActor is the device (or anonymous caller) polling for its token; the
	// device code itself is never recorded.
	pollActor := audit.Actor{Type: audit.ActorDevice, AuthMethod: "device"}
	if a, ok := auditActorFromContext(ctx); ok {
		pollActor.IP = a.IP
		pollActor.UserAgent = a.UserAgent
	}
	failPoll := func(reason string) {
		m.RecordAuditActor(ctx, nil, pollActor, audit.Event{
			Action: "auth.device.poll", EntityType: "device", AuthMethod: "device",
			Summary:  "device token poll did not succeed: " + reason,
			Metadata: map[string]any{"reason": reason}, Status: audit.StatusFailure,
		})
	}
	var userID, approvedAt, deniedAt, consumedAt sql.NullString
	var expiresAt string
	var ip, userAgent string
	err := m.db.QueryRowContext(ctx, `SELECT user_id,approved_at,denied_at,consumed_at,expires_at,ip,user_agent
		FROM device_authorizations WHERE device_code_hash=?`, hash).
		Scan(&userID, &approvedAt, &deniedAt, &consumedAt, &expiresAt, &ip, &userAgent)
	if errors.Is(err, sql.ErrNoRows) {
		failPoll("invalid_grant")
		return nil, ErrDeviceInvalid
	}
	if err != nil {
		return nil, err
	}
	if consumedAt.Valid && consumedAt.String != "" {
		failPoll("already_used")
		return nil, ErrDeviceInvalid
	}
	nowTime := time.Now().UTC()
	now := db.Timestamp(nowTime)
	if expiresAt < now {
		_, _ = m.db.ExecContext(ctx, `DELETE FROM device_authorizations WHERE device_code_hash=?`, hash)
		failPoll("expired_token")
		return nil, ErrDeviceExpired
	}
	if deniedAt.Valid && deniedAt.String != "" {
		failPoll("access_denied")
		return nil, ErrDeviceDenied
	}
	if !approvedAt.Valid || approvedAt.String == "" || !userID.Valid || userID.String == "" {
		return nil, ErrDevicePending
	}

	var user User
	if err := m.db.QueryRowContext(ctx, `SELECT id,email,name,avatar_url,role,is_demo,coalesce(last_login_at,'') FROM users WHERE id=?`, userID.String).
		Scan(&user.ID, &user.Email, &user.Name, &user.AvatarURL, &user.Role, &user.IsDemo, &user.LastLoginAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			failPoll("invalid_grant")
			return nil, ErrDeviceInvalid
		}
		return nil, err
	}
	if user.IsDemo && !m.cfg.DemoUserEnabled {
		failPoll("demo_disabled")
		return nil, ErrDeviceInvalid
	}

	raw, err := randomString(32)
	if err != nil {
		return nil, err
	}
	csrf, err := randomString(24)
	if err != nil {
		return nil, err
	}
	expires := nowTime.Add(m.cfg.SessionTTL)
	tokenHash := hashToken(raw)
	err = db.WithTx(ctx, m.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE device_authorizations SET consumed_at=?
			WHERE device_code_hash=? AND user_id IS NOT NULL AND approved_at IS NOT NULL
			AND denied_at IS NULL AND consumed_at IS NULL AND expires_at>=?`, now, hash, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrDeviceInvalid
		}
		if err := m.insertSession(ctx, tx, userID.String, tokenHash, csrf, ip, userAgent, nowTime, expires); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE sessions SET auth_method='device' WHERE token_hash=?`, tokenHash)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrDeviceInvalid) {
			// The row changed between the read and the consume. Inspect it once
			// more so the caller gets the most accurate terminal error.
			var denied, approved, consumed, exp sql.NullString
			if qerr := m.db.QueryRowContext(ctx, `SELECT denied_at,approved_at,consumed_at,expires_at FROM device_authorizations WHERE device_code_hash=?`, hash).
				Scan(&denied, &approved, &consumed, &exp); qerr == nil {
				switch {
				case exp.Valid && exp.String < now:
					return nil, ErrDeviceExpired
				case denied.Valid && denied.String != "":
					return nil, ErrDeviceDenied
				case !approved.Valid || approved.String == "":
					return nil, ErrDevicePending
				}
			}
		}
		return nil, err
	}
	successActor := pollActor
	successActor.Type = audit.ActorUser
	successActor.ID = user.ID
	successActor.Username = user.Email
	successActor.Name = user.Name
	successActor.Role = user.Role
	m.RecordAuditActor(ctx, nil, successActor, audit.Event{
		Action: "auth.device.poll", EntityType: "user", EntityID: user.ID, AuthMethod: "device",
		Summary:  user.Email + " signed in from a paired device",
		Metadata: map[string]any{"role": user.Role}, Status: audit.StatusSuccess,
	})
	return &DeviceToken{Token: raw, ExpiresAt: expires, User: &user}, nil
}
