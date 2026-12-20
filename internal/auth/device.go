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
	deviceUserCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	deviceUserCodeLen      = 8
)

var (
	ErrDevicePending = errors.New("device authorization pending")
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
// browser approval page. State is "pending", "approved", or "expired".
type DeviceRequest struct {
	UserCode  string
	Device    string
	State     string
	ExpiresAt string
}

// DeviceToken is the bearer session issued once the browser approves a request.
type DeviceToken struct {
	Token     string
	ExpiresAt time.Time
	User      *User
}

// normalizeUserCode canonicalises user-entered codes: uppercase, alphanumeric
// only, and a dash in the middle of the 8-character code.
func normalizeUserCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(raw) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	code := b.String()
	if len(code) == deviceUserCodeLen {
		return code[:4] + "-" + code[4:]
	}
	return code
}

func validUserCode(normalized string) bool {
	if len(normalized) != deviceUserCodeLen+1 || normalized[4] != '-' {
		return false
	}
	for i, r := range normalized {
		if i == 4 {
			continue
		}
		if !strings.ContainsRune(deviceUserCodeAlphabet, r) {
			return false
		}
	}
	return true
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
	code := b.String()
	return code[:4] + "-" + code[4:], nil
}

// StartDeviceAuthorization creates a pending device login request. The raw
// device code is returned once and only its hash is stored.
func (m *Manager) StartDeviceAuthorization(ctx context.Context, ip, deviceName string) (*DeviceStart, error) {
	deviceCode, err := randomString(32)
	if err != nil {
		return nil, err
	}
	userCode, err := generateUserCode()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	verificationURI := strings.TrimRight(m.cfg.BaseURL, "/") + "/auth/device"
	start := &DeviceStart{
		DeviceCode:              deviceCode,
		UserCode:                userCode,
		VerificationURI:         verificationURI,
		VerificationURIComplete: verificationURI + "?code=" + url.QueryEscape(userCode),
		ExpiresIn:               int(DeviceCodeTTL.Seconds()),
		Interval:                DevicePollInterval,
	}
	_, err = m.db.ExecContext(ctx, `INSERT INTO device_authorizations(device_code_hash,user_code,created_at,expires_at,ip,user_agent) VALUES(?,?,?,?,?,?)`,
		hashToken(deviceCode), userCode, db.Timestamp(now), db.Timestamp(now.Add(DeviceCodeTTL)),
		truncate(ip, 100), truncate(deviceName, 300))
	if err != nil {
		return nil, err
	}
	return start, nil
}

// GetDeviceRequest looks up a request by its human-readable code. Unknown or
// malformed codes yield ErrNotFound; an expired row reports State "expired".
func (m *Manager) GetDeviceRequest(ctx context.Context, userCode string) (*DeviceRequest, error) {
	code := normalizeUserCode(userCode)
	if !validUserCode(code) {
		return nil, ErrNotFound
	}
	var req DeviceRequest
	var userID, approvedAt, consumedAt sql.NullString
	err := m.db.QueryRowContext(ctx, `SELECT user_code,user_agent,expires_at,user_id,approved_at,consumed_at
		FROM device_authorizations WHERE user_code=?`, code).
		Scan(&req.UserCode, &req.Device, &req.ExpiresAt, &userID, &approvedAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	switch {
	case req.ExpiresAt < db.Now():
		req.State = "expired"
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
	code := normalizeUserCode(userCode)
	if !validUserCode(code) {
		return ErrNotFound
	}
	now := db.Now()
	res, err := m.db.ExecContext(ctx, `UPDATE device_authorizations SET user_id=?, approved_at=?
		WHERE user_code=? AND expires_at>=? AND consumed_at IS NULL AND approved_at IS NULL`,
		userID, now, code, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	// No row changed: allow repeating an approval by the same user while the
	// request is still live; everything else is treated as not found.
	var existingUser sql.NullString
	var expiresAt string
	var approvedAt sql.NullString
	var consumedAt sql.NullString
	err = m.db.QueryRowContext(ctx, `SELECT user_id,expires_at,approved_at,consumed_at FROM device_authorizations WHERE user_code=?`, code).
		Scan(&existingUser, &expiresAt, &approvedAt, &consumedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if existingUser.Valid && existingUser.String == userID && approvedAt.Valid && approvedAt.String != "" && !consumedAt.Valid && expiresAt >= now {
		return nil
	}
	return ErrNotFound
}

// DenyDeviceAuthorization removes a pending request so the browser can cancel
// a sign-in it did not approve.
func (m *Manager) DenyDeviceAuthorization(ctx context.Context, userID, userCode string) error {
	code := normalizeUserCode(userCode)
	if !validUserCode(code) {
		return ErrNotFound
	}
	// userID is accepted for symmetry with ApproveDeviceAuthorization and to
	// keep callers scoped; pending rows have no owner yet.
	_ = userID
	res, err := m.db.ExecContext(ctx, `DELETE FROM device_authorizations WHERE user_code=? AND approved_at IS NULL AND consumed_at IS NULL`, code)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PollDeviceAuthorization exchanges an approved device code for a fresh bearer
// session token. Each approved request can be consumed only once.
func (m *Manager) PollDeviceAuthorization(ctx context.Context, deviceCode string) (*DeviceToken, error) {
	hash := hashToken(deviceCode)
	var userID sql.NullString
	var approvedAt sql.NullString
	var consumedAt sql.NullString
	var expiresAt string
	var ip, userAgent string
	err := m.db.QueryRowContext(ctx, `SELECT user_id,approved_at,consumed_at,expires_at,ip,user_agent
		FROM device_authorizations WHERE device_code_hash=?`, hash).
		Scan(&userID, &approvedAt, &consumedAt, &expiresAt, &ip, &userAgent)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrDeviceInvalid
	}
	if err != nil {
		return nil, err
	}
	if consumedAt.Valid && consumedAt.String != "" {
		return nil, ErrDeviceInvalid
	}
	nowTime := time.Now().UTC()
	now := db.Timestamp(nowTime)
	if expiresAt < now {
		_, _ = m.db.ExecContext(ctx, `DELETE FROM device_authorizations WHERE device_code_hash=?`, hash)
		return nil, ErrDeviceExpired
	}
	if !approvedAt.Valid || approvedAt.String == "" || !userID.Valid || userID.String == "" {
		return nil, ErrDevicePending
	}

	var user User
	if err := m.db.QueryRowContext(ctx, `SELECT id,email,name,avatar_url,role,is_demo,coalesce(last_login_at,'') FROM users WHERE id=?`, userID.String).
		Scan(&user.ID, &user.Email, &user.Name, &user.AvatarURL, &user.Role, &user.IsDemo, &user.LastLoginAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDeviceInvalid
		}
		return nil, err
	}
	if user.IsDemo && !m.cfg.DemoUserEnabled {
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
	err = db.WithTx(ctx, m.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE device_authorizations SET consumed_at=?
			WHERE device_code_hash=? AND consumed_at IS NULL AND approved_at IS NOT NULL`, now, hash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrDeviceInvalid
		}
		return m.insertSession(ctx, tx, userID.String, hashToken(raw), csrf, ip, userAgent, nowTime, expires)
	})
	if err != nil {
		return nil, err
	}
	return &DeviceToken{Token: raw, ExpiresAt: expires, User: &user}, nil
}
