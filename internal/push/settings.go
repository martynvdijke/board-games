// Package push stores FCM (Firebase Cloud Messaging) configuration, keeps
// device registration tokens, and delivers notifications through the FCM HTTP
// v1 API.
//
// The client Firebase options are handed to the Android app at runtime through
// GET /api/v1/push/config, so the app build needs no google-services.json.
// The service-account JSON used for sending is stored encrypted in
// instance_settings.
package push

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"boardgames/internal/db"
	"boardgames/internal/secret"
)

// instance_settings keys for the persisted push configuration.
const (
	keyEnabled        = "push.enabled"
	keyProjectID      = "push.project_id"
	keyAPIKey         = "push.api_key"
	keyAppID          = "push.app_id"
	keySenderID       = "push.messaging_sender_id"
	keyServiceAccount = "push.service_account"
)

// Settings is the full push configuration, including the server-only service
// account. ServiceAccount holds the raw JSON (decrypted); it is never exposed
// to clients.
type Settings struct {
	Enabled        bool
	ProjectID      string
	APIKey         string
	AppID          string
	SenderID       string
	ServiceAccount string
}

// ClientConfig is the non-secret subset served to the Android app. It maps to
// FirebaseOptions plus the master switch.
type ClientConfig struct {
	Enabled   bool   `json:"enabled"`
	ProjectID string `json:"project_id"`
	APIKey    string `json:"api_key"`
	AppID     string `json:"app_id"`
	SenderID  string `json:"messaging_sender_id"`
}

// Usable reports whether the client has every value FirebaseOptions needs.
func (c ClientConfig) Usable() bool {
	return c.Enabled && c.ProjectID != "" && c.APIKey != "" && c.AppID != "" && c.SenderID != ""
}

// Store reads and writes push configuration and device registrations.
type Store struct {
	DB            *sql.DB
	SessionSecret string
}

// NewStore builds a Store. The session secret keys the service-account
// encryption, matching how the BGG API token is protected.
func NewStore(database *sql.DB, sessionSecret string) *Store {
	return &Store{DB: database, SessionSecret: sessionSecret}
}

// Load returns the configured settings. A service account that cannot be
// decrypted is reported as absent rather than failing the whole read, so an
// operator can replace it from the admin page.
func (s *Store) Load(ctx context.Context) (Settings, error) {
	values, err := s.read(ctx)
	if err != nil {
		return Settings{}, err
	}
	out := Settings{
		Enabled:   values[keyEnabled] == "1",
		ProjectID: strings.TrimSpace(values[keyProjectID]),
		APIKey:    strings.TrimSpace(values[keyAPIKey]),
		AppID:     strings.TrimSpace(values[keyAppID]),
		SenderID:  strings.TrimSpace(values[keySenderID]),
	}
	stored := strings.TrimSpace(values[keyServiceAccount])
	if stored != "" {
		plain, err := secret.Open(s.SessionSecret, stored)
		if err != nil {
			slog.Warn("stored FCM service account could not be decrypted; save it again in settings", "error", err)
		} else {
			out.ServiceAccount = strings.TrimSpace(plain)
		}
	}
	return out, nil
}

// SaveSettings validates and persists the configuration. A blank
// ServiceAccount keeps the stored one unless clearServiceAccount is set.
func (s *Store) SaveSettings(ctx context.Context, in Settings, clearServiceAccount bool) error {
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	in.APIKey = strings.TrimSpace(in.APIKey)
	in.AppID = strings.TrimSpace(in.AppID)
	in.SenderID = strings.TrimSpace(in.SenderID)
	in.ServiceAccount = strings.TrimSpace(in.ServiceAccount)

	current, err := s.Load(ctx)
	if err != nil {
		return err
	}
	serviceAccount := current.ServiceAccount
	switch {
	case clearServiceAccount:
		serviceAccount = ""
	case in.ServiceAccount != "":
		if _, err := ParseServiceAccount(in.ServiceAccount); err != nil {
			return err
		}
		serviceAccount = in.ServiceAccount
	}

	if in.Enabled {
		if in.ProjectID == "" || in.APIKey == "" || in.AppID == "" || in.SenderID == "" {
			return errors.New("enable push only after the Firebase project ID, API key, app ID, and sender ID are filled in")
		}
		if serviceAccount == "" {
			return errors.New("a Firebase service-account JSON is required before push can be enabled")
		}
		if _, err := ParseServiceAccount(serviceAccount); err != nil {
			return err
		}
	}

	storedAccount := ""
	if serviceAccount != "" {
		sealed, err := secret.Seal(s.SessionSecret, serviceAccount)
		if err != nil {
			return fmt.Errorf("encrypt the FCM service account: %w", err)
		}
		storedAccount = sealed
	}

	now := db.Now()
	err = db.WithTx(ctx, s.DB, func(tx *sql.Tx) error {
		values := map[string]string{
			keyEnabled:        boolSetting(in.Enabled),
			keyProjectID:      in.ProjectID,
			keyAPIKey:         in.APIKey,
			keyAppID:          in.AppID,
			keySenderID:       in.SenderID,
			keyServiceAccount: storedAccount,
		}
		for key, value := range values {
			if value == "" {
				if _, err := tx.ExecContext(ctx, `DELETE FROM instance_settings WHERE key=?`, key); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO instance_settings(key,value,updated_at) VALUES(?,?,?)
				ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, key, value, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

// ClientConfig returns the client-safe configuration and whether it is usable.
func (s *Store) ClientConfig(ctx context.Context) (ClientConfig, error) {
	settings, err := s.Load(ctx)
	if err != nil {
		return ClientConfig{}, err
	}
	cfg := ClientConfig{
		Enabled:   settings.Enabled,
		ProjectID: settings.ProjectID,
		APIKey:    settings.APIKey,
		AppID:     settings.AppID,
		SenderID:  settings.SenderID,
	}
	return cfg, nil
}

func (s *Store) read(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value FROM instance_settings WHERE key LIKE 'push.%'`)
	if err != nil {
		return nil, fmt.Errorf("read push settings: %w", err)
	}
	defer rows.Close()
	values := make(map[string]string, 8)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		values[key] = value
	}
	return values, rows.Err()
}

func boolSetting(v bool) string {
	if v {
		return "1"
	}
	return "0"
}
