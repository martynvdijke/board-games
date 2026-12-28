package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"boardgames/internal/db"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

// TestMigrationAuditTable checks that migration 0016 created the append-only
// table and every required index.
func TestMigrationAuditTable(t *testing.T) {
	database := testDB(t)
	columns := map[string]bool{}
	rows, err := database.Query(`PRAGMA table_info(audit_log)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		columns[name] = true
	}
	rows.Close()
	for _, want := range []string{"id", "created_at", "actor_type", "actor_id", "actor_username", "actor_name", "actor_role",
		"auth_method", "ip", "user_agent", "action", "entity_type", "entity_id", "summary", "metadata", "status"} {
		if !columns[want] {
			t.Errorf("audit_log missing column %q", want)
		}
	}
	indexes := map[string]bool{}
	rows, err = database.Query(`SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='audit_log'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		indexes[name] = true
	}
	rows.Close()
	for _, want := range []string{"idx_audit_log_created_at", "idx_audit_log_actor", "idx_audit_log_action",
		"idx_audit_log_entity", "idx_audit_log_ip"} {
		if !indexes[want] {
			t.Errorf("audit_log missing index %q", want)
		}
	}
	// A second migration pass must be a no-op.
	if err := db.Migrate(context.Background(), database); err != nil {
		t.Fatalf("re-running migrations: %v", err)
	}
}

// TestRecordAndListFilters stores several events and verifies newest-first
// ordering and every supported filter, including pagination totals.
func TestRecordAndListFilters(t *testing.T) {
	ctx := context.Background()
	database := testDB(t)
	events := []Event{
		{ActorType: ActorUser, ActorID: "u1", ActorUsername: "alice@example.com", ActorName: "Alice", ActorRole: "admin",
			AuthMethod: "session", IP: "203.0.113.10", UserAgent: "TestBrowser/1.0", Action: "play.create", EntityType: "play",
			EntityID: "p1", Summary: "alice logged a play", Metadata: map[string]any{"game_id": 7}, Status: StatusSuccess,
			CreatedAt: "2026-01-02T10:00:00Z"},
		{ActorType: ActorUser, ActorID: "u2", ActorUsername: "bob@example.com", ActorName: "Bob", ActorRole: "member",
			AuthMethod: "api_token", IP: "198.51.100.4", Action: "play.delete", EntityType: "play", EntityID: "p2",
			Summary: "bob deleted a play", Status: StatusSuccess, CreatedAt: "2026-01-03T10:00:00Z"},
		{ActorType: ActorAnonymous, ActorUsername: "eve@example.com", AuthMethod: "oidc", IP: "203.0.113.10",
			Action: "auth.oidc.callback.denied", EntityType: "user", Summary: "login denied", Status: StatusDenied,
			CreatedAt: "2026-01-04T10:00:00Z"},
	}
	for _, ev := range events {
		if err := Record(ctx, database, ev); err != nil {
			t.Fatalf("record %s: %v", ev.Action, err)
		}
	}
	all, err := List(ctx, database, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if all.Total != 3 || len(all.Entries) != 3 {
		t.Fatalf("expected 3 entries, got total=%d len=%d", all.Total, len(all.Entries))
	}
	if all.Entries[0].Action != "auth.oidc.callback.denied" {
		t.Fatalf("expected newest first, got %q", all.Entries[0].Action)
	}
	cases := []struct {
		name  string
		query Query
		want  int
	}{
		{"actor username contains", Query{Actor: "alice"}, 1},
		{"actor id exact", Query{Actor: "u2"}, 1},
		{"actor name", Query{Actor: "Bob"}, 1},
		{"action exact", Query{Action: "play.delete"}, 1},
		{"action family", Query{Action: "auth.oidc"}, 1},
		{"entity type and id", Query{EntityType: "play", EntityID: "p1"}, 1},
		{"ip", Query{IP: "203.0.113.10"}, 2},
		{"status denied", Query{Status: StatusDenied}, 1},
		{"date from", Query{From: "2026-01-03"}, 2},
		{"date to inclusive", Query{To: "2026-01-03"}, 2},
		{"date range", Query{From: "2026-01-03", To: "2026-01-03"}, 1},
		{"no match", Query{Actor: "nobody"}, 0},
	}
	for _, tc := range cases {
		page, err := List(ctx, database, tc.query)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if page.Total != tc.want || len(page.Entries) != tc.want {
			t.Errorf("%s: got total=%d len=%d, want %d", tc.name, page.Total, len(page.Entries), tc.want)
		}
	}
	page, err := List(ctx, database, Query{Limit: 1, Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Entries) != 1 || page.Entries[0].Action != "play.delete" {
		t.Fatalf("pagination mismatch: %+v", page)
	}
	// Limit is clamped so a caller cannot ask for the whole table.
	big, err := List(ctx, database, Query{Limit: 100000})
	if err != nil {
		t.Fatal(err)
	}
	if big.Limit != MaxLimit {
		t.Fatalf("expected limit clamped to %d, got %d", MaxLimit, big.Limit)
	}
}

// TestRecordRedactsSecrets checks that credential-shaped metadata keys are
// dropped recursively and no secret value reaches any stored column.
func TestRecordRedactsSecrets(t *testing.T) {
	ctx := context.Background()
	database := testDB(t)
	const (
		password   = "hunter2-very-secret"
		apiKey     = "AIzaSy-super-secret-key"
		token      = "bg_plaintext_token_value"
		cookie     = "shelf_session=rawcookievalue"
		authHeader = "Bearer raw-bearer-token"
		saJSON     = `{"private_key":"` + "-----BEGIN " + `PRIVATE KEY-----"}`
	)
	err := Record(ctx, database, Event{
		Action: "settings.push.save", EntityType: "instance_settings", Summary: "saved push settings",
		Metadata: map[string]any{
			"project_id":              "demo-project",
			"password":                password,
			"push_api_key":            apiKey,
			"token":                   token,
			"cookie":                  cookie,
			"authorization":           authHeader,
			"service_account":         saJSON,
			"api_key":                 apiKey,
			"csrf_token":              "csrf-secret",
			"nested":                  map[string]any{"secret": password, "ok": "visible", "token_hash": "abc123"},
			"list":                    []any{map[string]any{"password": password, "name": "safe"}},
			"token_id":                "tok-1",
			"token_name":              "Android",
			"token_prefix":            "bg_abc12",
			"service_account_set":     true,
			"push_api_key_set":        true,
			"something_password_id":   "still-sensitive",
			"service_account_private": saJSON,
		},
		Status: StatusSuccess,
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := List(ctx, database, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 {
		t.Fatalf("expected one row, got %d", len(page.Entries))
	}
	meta := page.Entries[0].Metadata
	for _, secret := range []string{password, apiKey, token, cookie, authHeader, "PRIVATE KEY", "csrf-secret", "abc123", "still-sensitive"} {
		if strings.Contains(meta, secret) {
			t.Errorf("stored metadata leaked %q: %s", secret, meta)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(meta), &parsed); err != nil {
		t.Fatalf("stored metadata is not valid JSON: %v (%s)", err, meta)
	}
	for _, key := range []string{"token_id", "token_name", "token_prefix", "project_id", "service_account_set", "push_api_key_set", "service_account_private"} {
		if _, found := parsed[key]; found && key == "service_account_private" {
			t.Errorf("sensitive key %q survived", key)
		}
	}
	for _, key := range []string{"token_id", "token_name", "token_prefix", "project_id", "service_account_set", "push_api_key_set"} {
		if _, ok := parsed[key]; !ok {
			t.Errorf("safe key %q was dropped", key)
		}
	}
	nested, _ := parsed["nested"].(map[string]any)
	if nested["ok"] != "visible" {
		t.Errorf("safe nested value was dropped: %v", parsed["nested"])
	}
	if _, found := nested["secret"]; found {
		t.Error("nested secret key survived")
	}
	if _, found := nested["token_hash"]; found {
		t.Error("nested token_hash key survived")
	}
	// The whole stored row must be free of the secret values too.
	var rowText string
	if err := database.QueryRow(`SELECT created_at||actor_type||actor_id||actor_username||actor_name||actor_role||auth_method||ip||user_agent||action||entity_type||entity_id||summary||metadata||status FROM audit_log`).Scan(&rowText); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{password, apiKey, token, cookie, authHeader, "PRIVATE KEY"} {
		if strings.Contains(rowText, secret) {
			t.Errorf("stored row leaked %q", secret)
		}
	}
}

// TestRecordRequiresAction guards against silent rows with no verb.
func TestRecordRequiresAction(t *testing.T) {
	database := testDB(t)
	if err := Record(context.Background(), database, Event{Summary: "no action"}); err == nil {
		t.Fatal("expected an error for an empty action")
	}
	// A nil database is treated as audit disabled.
	if err := Record(context.Background(), nil, Event{Action: "noop"}); err != nil {
		t.Fatalf("nil database should be a no-op: %v", err)
	}
}
