package push

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"boardgames/internal/db"
)

// sendTimeout bounds one fan-out, including every network call.
const sendTimeout = 30 * time.Second

// Device is one registered Android push target.
type Device struct {
	ID         int64
	UserID     string
	Token      string
	Platform   string
	DeviceName string
	AppVersion string
	CreatedAt  string
	LastSeenAt string
}

// UpsertDevice registers or refreshes a token. On conflict it re-enables the
// device, adopts the current user, and bumps last_seen_at.
func (s *Store) UpsertDevice(ctx context.Context, userID string, d Device) (Device, error) {
	token := strings.TrimSpace(d.Token)
	if token == "" {
		return Device{}, errors.New("push: device token is required")
	}
	platform := strings.TrimSpace(d.Platform)
	if platform == "" {
		platform = "android"
	}
	now := db.Now()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO push_devices(user_id,token,platform,device_name,app_version,notifications_enabled,created_at,last_seen_at)
		VALUES(?,?,?,?,?,1,?,?)
		ON CONFLICT(token) DO UPDATE SET
			user_id=excluded.user_id,
			platform=excluded.platform,
			device_name=excluded.device_name,
			app_version=excluded.app_version,
			notifications_enabled=1,
			disabled_at=NULL,
			last_seen_at=excluded.last_seen_at`,
		userID, token, platform, strings.TrimSpace(d.DeviceName), strings.TrimSpace(d.AppVersion), now, now); err != nil {
		return Device{}, fmt.Errorf("push: register device: %w", err)
	}
	var device Device
	err := s.DB.QueryRowContext(ctx, `SELECT id,user_id,token,platform,device_name,app_version,created_at,last_seen_at
		FROM push_devices WHERE token=?`, token).
		Scan(&device.ID, &device.UserID, &device.Token, &device.Platform, &device.DeviceName, &device.AppVersion, &device.CreatedAt, &device.LastSeenAt)
	if err != nil {
		return Device{}, fmt.Errorf("push: load device: %w", err)
	}
	return device, nil
}

// DeleteDevice removes a token owned by userID. Unknown tokens are ignored.
func (s *Store) DeleteDevice(ctx context.Context, userID, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	if _, err := s.DB.ExecContext(ctx, `DELETE FROM push_devices WHERE user_id=? AND token=?`, userID, token); err != nil {
		return fmt.Errorf("push: delete device: %w", err)
	}
	return nil
}

// ListActiveDevices returns every enabled, non-disabled token in id order.
// Push is instance-wide, mirroring the Telegram notifier's single audience.
func (s *Store) ListActiveDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id,user_id,token,platform,device_name,app_version,created_at,last_seen_at
		FROM push_devices WHERE notifications_enabled=1 AND disabled_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("push: list devices: %w", err)
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.UserID, &d.Token, &d.Platform, &d.DeviceName, &d.AppVersion, &d.CreatedAt, &d.LastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountActiveDevices reports how many devices would receive a notification.
func (s *Store) CountActiveDevices(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM push_devices WHERE notifications_enabled=1 AND disabled_at IS NULL`).Scan(&n)
	return n, err
}

// DisableDevices marks tokens permanently unusable after FCM rejects them.
func (s *Store) DisableDevices(ctx context.Context, tokens []string) error {
	clean := make([]any, 0, len(tokens))
	for _, token := range tokens {
		if t := strings.TrimSpace(token); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(clean)), ",")
	args := append([]any{db.Now()}, clean...)
	if _, err := s.DB.ExecContext(ctx, `UPDATE push_devices SET notifications_enabled=0, disabled_at=? WHERE token IN (`+marks+`)`, args...); err != nil {
		return fmt.Errorf("push: disable devices: %w", err)
	}
	return nil
}

// ErrDisabled means push is switched off or the configuration is incomplete.
var ErrDisabled = errors.New("push: notifications are disabled or incomplete")

// Notifier implements notify.Notifier by delivering to every registered
// device. When push is disabled or unconfigured it is a silent no-op, so it
// can sit in the notifier chain permanently.
type Notifier struct {
	Store *Store

	mu     sync.Mutex
	sender *fcmClient
	key    string
}

// NewNotifier wraps a Store.
func NewNotifier(store *Store) *Notifier { return &Notifier{Store: store} }

// Available reports whether at least one device could receive a notification
// right now. It implements notify.Availability so scheduled reminders do not
// record a send that no channel performed.
func (n *Notifier) Available(ctx context.Context) bool {
	if n == nil || n.Store == nil {
		return false
	}
	settings, err := n.Store.Load(ctx)
	if err != nil {
		return false
	}
	return n.senderFor(settings) != nil
}

// Notify implements notify.Notifier.
func (n *Notifier) Notify(ctx context.Context, title, body string) error {
	if n == nil || n.Store == nil {
		return nil
	}
	sent, failed, err := n.Send(ctx, Notification{Title: title, Body: body})
	if errors.Is(err, ErrDisabled) {
		return nil
	}
	if err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("push: %d of %d deliveries failed", failed, sent+failed)
	}
	return nil
}

// Send delivers one notification to every active device and disables tokens
// FCM reports as gone. It returns when push is switched off or incomplete.
func (n *Notifier) Send(ctx context.Context, notification Notification) (sent, failed int, err error) {
	if n == nil || n.Store == nil {
		return 0, 0, errors.New("push: not configured")
	}
	settings, err := n.Store.Load(ctx)
	if err != nil {
		return 0, 0, err
	}
	sender := n.senderFor(settings)
	if sender == nil {
		return 0, 0, ErrDisabled
	}

	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	devices, err := n.Store.ListActiveDevices(ctx)
	if err != nil {
		return 0, 0, err
	}
	tokens := make([]string, 0, len(devices))
	for _, d := range devices {
		if token := strings.TrimSpace(d.Token); token != "" {
			tokens = append(tokens, token)
		}
	}
	if len(tokens) == 0 {
		return 0, 0, nil
	}

	permanent := make([]string, 0)
	for _, result := range sender.Send(ctx, tokens, notification) {
		if result.OK() {
			sent++
			continue
		}
		failed++
		if result.Permanent {
			permanent = append(permanent, result.Token)
		} else {
			slog.Debug("push: FCM send failed", "error", result.Err)
		}
	}
	if len(permanent) > 0 {
		if err := n.Store.DisableDevices(ctx, permanent); err != nil {
			slog.Warn("push: disable rejected devices", "error", err)
		}
	}
	return sent, failed, nil
}

// senderFor returns a cached FCM sender, rebuilding it when the credentials
// change. A construction failure is logged and remembered for that
// configuration so it is not retried on every notification.
func (n *Notifier) senderFor(settings Settings) *fcmClient {
	if !settings.Enabled || settings.ServiceAccount == "" || settings.ProjectID == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(settings.ServiceAccount))
	key := settings.ProjectID + "|" + fmt.Sprintf("%x", sum)

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.key == key {
		return n.sender
	}
	n.key = key
	n.sender = nil
	account, err := ParseServiceAccount(settings.ServiceAccount)
	if err != nil {
		slog.Error("push: parse FCM service account", "error", err)
		return nil
	}
	sender, err := newFCMClient(account, settings.ProjectID, nil)
	if err != nil {
		slog.Error("push: build FCM sender", "error", err)
		return nil
	}
	n.sender = sender
	return sender
}
