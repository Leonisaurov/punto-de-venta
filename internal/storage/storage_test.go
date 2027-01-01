package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"
)

const testSentinel = "PVD-SYNTHETIC-STORAGE-SENTINEL-9d25b8"

func TestMain(m *testing.M) {
	fmt.Printf("TEST_PROCESS GOOS=%s GOARCH=%s\n", runtime.GOOS, runtime.GOARCH)
	os.Exit(m.Run())
}

func TestCreateTransactionPersistenceAndEncryptedArtifact(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.sqlite")
	key := testKey(t)

	store, err := Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted store: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("initial schema version = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE synthetic_records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO synthetic_records (payload) VALUES (?)`, testSentinel)
		return err
	}); err != nil {
		t.Fatalf("commit synthetic fixture record: %v", err)
	}
	rollbackErr := errors.New("synthetic rollback")
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO synthetic_records (payload) VALUES (?)`, "rolled-back"); err != nil {
			return err
		}
		return rollbackErr
	}); !errors.Is(err, rollbackErr) {
		t.Fatalf("transaction error = %v; want callback rollback error", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close first store: %v", err)
	}

	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("reopen existing encrypted store: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		var payload string
		if err := tx.QueryRowContext(ctx, `SELECT payload FROM synthetic_records WHERE id=1`).Scan(&payload); err != nil {
			return err
		}
		if payload != testSentinel {
			return fmt.Errorf("reopened payload = %q, want synthetic sentinel", payload)
		}
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM synthetic_records WHERE payload='rolled-back'`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			return fmt.Errorf("rolled-back row count = %d, want 0", count)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify persisted and rolled-back records: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close reopened store: %v", err)
	}

	assertSentinelAbsent(t, path, path+"-wal", path+"-journal", path+"-shm")
}

func TestOpenAndCreateFailClosedWithoutReplacingExistingData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.sqlite")
	key := testKey(t)

	if _, err := Open(ctx, path, key); !errors.Is(err, ErrDatabaseMissing) {
		t.Fatalf("open missing database error = %v; want ErrDatabaseMissing", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("opening missing database changed its path: %v", err)
	}
	if _, err := Create(ctx, path, nil); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("create without key error = %v; want ErrInvalidKey", err)
	}
	if _, err := Open(ctx, path, nil); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("open without key error = %v; want ErrInvalidKey", err)
	}

	store, err := Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted store: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TABLE synthetic_records (payload TEXT NOT NULL)`)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO synthetic_records (payload) VALUES (?)`, testSentinel)
		return err
	}); err != nil {
		t.Fatalf("insert synthetic preservation record: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	before := snapshotArtifacts(t, path)
	if _, err := Create(ctx, path, testKey(t)); !errors.Is(err, ErrDatabaseExists) {
		t.Fatalf("create over existing database error = %v; want ErrDatabaseExists", err)
	}
	if _, err := Open(ctx, path, nil); !errors.Is(err, ErrInvalidKey) {
		t.Fatalf("open existing database without key error = %v; want ErrInvalidKey", err)
	}
	wrongKey := testKey(t)
	if _, err := Open(ctx, path, wrongKey); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("wrong-key open error = %v; want ErrInvalidDatabase", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("wrong-key open or duplicate creation modified existing database artifacts")
	}
}

func TestMigrationIsAtomicAndRepeatedOpenIsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "migration.sqlite")
	key := testKey(t)
	fixture := openFixture(t, path, key, "rwc")
	if _, err := fixture.ExecContext(ctx, `CREATE TABLE storage_metadata (id INTEGER PRIMARY KEY CHECK (id = 1), payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create schema-v1 metadata with preservation sentinel: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO storage_metadata (id, payload) VALUES (1, ?)`, testSentinel); err != nil {
		t.Fatalf("insert preexisting synthetic data: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `CREATE TABLE categories (payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create intentional schema-v1 migration conflict: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO categories (payload) VALUES (?)`, testSentinel); err != nil {
		t.Fatalf("insert migration conflict sentinel: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
		t.Fatalf("set pre-migration schema version: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close migration fixture: %v", err)
	}

	before := snapshotArtifacts(t, path)
	if _, err := Open(ctx, path, key); !errors.Is(err, ErrMigration) {
		t.Fatalf("conflicting migration error = %v; want ErrMigration", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("failed migration modified existing database artifacts")
	}
	fixture = openFixture(t, path, key, "rw")
	defer fixture.Close()
	var got string
	if err := fixture.QueryRowContext(ctx, `SELECT payload FROM storage_metadata`).Scan(&got); err != nil || got != testSentinel {
		t.Fatalf("preexisting row after failed migration = %q, %v", got, err)
	}
	var version int
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("schema version after failed migration = %d, %v; want 1", version, err)
	}
	var conflictPayload string
	if err := fixture.QueryRowContext(ctx, `SELECT payload FROM categories`).Scan(&conflictPayload); err != nil || conflictPayload != testSentinel {
		t.Fatalf("preexisting migration conflict after rollback = %q, %v", conflictPayload, err)
	}
	if _, err := fixture.ExecContext(ctx, `DROP TABLE categories`); err != nil {
		t.Fatalf("remove only the test's migration conflict: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close corrected fixture: %v", err)
	}

	store, err := Open(ctx, path, key)
	if err != nil {
		t.Fatalf("retry migration after removing test conflict: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if err := store.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}
	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("reopen migrated store: %v", err)
	}
	closeStoreOnCleanup(t, store)
	defer store.Close()
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after repeated open = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_metadata`).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("migration metadata row count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify migration ran once: %v", err)
	}
}

func TestTLSIdentityV4ToV6MigrationPreservesDataAndRollsBackAtomically(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tls-migration.sqlite")
	key := testKey(t)
	store, err := Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted schema-v5 fixture: %v", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := dropSchemaV9(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE tls_migration_sentinel (payload TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tls_migration_sentinel (payload) VALUES (?)`, testSentinel); err != nil {
			return err
		}
		if err := insertTLSMigrationPreservationRecords(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE installation_owner_bindings`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP INDEX actor_password_credentials_owner_binding_identity`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE installation_tls_authorities`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE order_draft_lines`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_options`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_groups`); err != nil {
			return err
		}
		for _, statement := range []string{`DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `DROP TABLE order_accounts`} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version = 4`)
		return err
	}); err != nil {
		t.Fatalf("prepare encrypted schema-v4 upgrade fixture: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close schema-v4 fixture: %v", err)
	}

	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("migrate encrypted schema v4 to v6: %v", err)
	}
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("migrated schema version = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		var payload string
		if err := tx.QueryRowContext(ctx, `SELECT payload FROM tls_migration_sentinel`).Scan(&payload); err != nil || payload != testSentinel {
			return fmt.Errorf("preserved v4 sentinel = %q, %v", payload, err)
		}
		for _, table := range []string{
			"tls_migration_sentinel", "categories", "products", "roles", "actors",
			"role_permission_grants", "actor_permission_overrides", "actor_password_credentials",
			"audit_records", "outbox_events", "idempotency_records",
		} {
			var rows int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&rows); err != nil {
				return err
			}
			if rows != 1 {
				return fmt.Errorf("preserved v4 table %s row count = %d, want 1", table, rows)
			}
		}
		var tlsRows int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_tls_authorities`).Scan(&tlsRows); err != nil {
			return err
		}
		if tlsRows != 0 {
			return fmt.Errorf("migration created %d TLS identities; want none", tlsRows)
		}
		var ownerRows int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_owner_bindings`).Scan(&ownerRows); err != nil {
			return err
		}
		if ownerRows != 0 {
			return fmt.Errorf("migration created %d owner bindings; want none", ownerRows)
		}
		var details, eventPayload, replay string
		if err := tx.QueryRowContext(ctx, `SELECT details_json FROM audit_records WHERE id = ?`, "00000000000000000000000000000005").Scan(&details); err != nil || details != testSentinel {
			return fmt.Errorf("preserved v4 audit details = %q, %v", details, err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM outbox_events WHERE id = ?`, "00000000000000000000000000000006").Scan(&eventPayload); err != nil || eventPayload != testSentinel {
			return fmt.Errorf("preserved v4 outbox payload = %q, %v", eventPayload, err)
		}
		if err := tx.QueryRowContext(ctx, `SELECT response_json FROM idempotency_records WHERE scope = ? AND idempotency_key = ?`, "tls-migration", "preserved").Scan(&replay); err != nil || replay != testSentinel {
			return fmt.Errorf("preserved v4 idempotency result = %q, %v", replay, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify migrated schema preservation and no implicit TLS identity: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close migrated schema-v6 fixture: %v", err)
	}
	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("repeat opening schema v6: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("reopened schema version = %d, %v; want current schema version", version, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close repeated schema-v5 fixture: %v", err)
	}

	rollbackPath := filepath.Join(t.TempDir(), "tls-migration-rollback.sqlite")
	rollbackKey := testKey(t)
	rollbackStore, err := Create(ctx, rollbackPath, rollbackKey)
	if err != nil {
		t.Fatalf("create encrypted rollback fixture: %v", err)
	}
	if err := rollbackStore.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DROP TABLE installation_owner_bindings`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP INDEX actor_password_credentials_owner_binding_identity`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE order_draft_lines`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_options`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_groups`); err != nil {
			return err
		}
		for _, statement := range []string{`DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `DROP TABLE order_accounts`} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE installation_tls_authorities`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE installation_tls_authorities (marker TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO installation_tls_authorities (marker) VALUES (?)`, testSentinel); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version = 4`)
		return err
	}); err != nil {
		t.Fatalf("prepare intentional schema-v5 migration conflict: %v", err)
	}
	if err := rollbackStore.Close(); err != nil {
		t.Fatalf("close rollback fixture: %v", err)
	}
	before := snapshotArtifacts(t, rollbackPath)
	if _, err := Open(ctx, rollbackPath, rollbackKey); !errors.Is(err, ErrMigration) {
		t.Fatalf("conflicting TLS migration error = %v; want ErrMigration", err)
	}
	if after := snapshotArtifacts(t, rollbackPath); !equalSnapshots(before, after) {
		t.Fatal("failed TLS migration modified encrypted database artifacts")
	}
	fixture := openFixture(t, rollbackPath, rollbackKey, "rw")
	defer fixture.Close()
	var version int
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 4 {
		t.Fatalf("schema version after rolled-back TLS migration = %d, %v; want 4", version, err)
	}
	var marker string
	if err := fixture.QueryRowContext(ctx, `SELECT marker FROM installation_tls_authorities`).Scan(&marker); err != nil || marker != testSentinel {
		t.Fatalf("preexisting conflict row after TLS migration rollback = %q, %v", marker, err)
	}
}

func TestOwnerBindingV5ToV6MigrationPreservesTLSAndHistoryWithoutBinding(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "owner-binding-migration.sqlite")
	key := testKey(t)
	store, err := Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted schema-v6 fixture: %v", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := dropSchemaV9(ctx, tx); err != nil {
			return err
		}
		if err := insertTLSMigrationPreservationRecords(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO installation_tls_authorities (installation_id, format_version, ca_certificate_der, ca_private_key_der, server_certificate_der, server_private_key_der) VALUES (?, 1, ?, ?, ?, ?)`, "00000000000000000000000000000008", []byte{1}, []byte{2}, []byte{3}, []byte{4}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE installation_owner_bindings`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP INDEX actor_password_credentials_owner_binding_identity`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE order_draft_lines`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_options`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_groups`); err != nil {
			return err
		}
		for _, statement := range []string{`DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `DROP TABLE order_accounts`} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version = 5`)
		return err
	}); err != nil {
		t.Fatalf("prepare encrypted schema-v5 owner migration fixture: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close schema-v5 owner migration fixture: %v", err)
	}

	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("migrate schema v5 to v6: %v", err)
	}
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after owner migration = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"categories", "products", "roles", "actors", "role_permission_grants", "actor_permission_overrides", "actor_password_credentials", "audit_records", "outbox_events", "idempotency_records", "installation_tls_authorities"} {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil {
				return err
			}
			if count != 1 {
				return fmt.Errorf("preserved v5 table %s rows = %d, want 1", table, count)
			}
		}
		var ownerRows int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_owner_bindings`).Scan(&ownerRows); err != nil {
			return err
		}
		if ownerRows != 0 {
			return fmt.Errorf("migration created %d owner bindings; want none", ownerRows)
		}
		var historicalActor string
		if err := tx.QueryRowContext(ctx, `SELECT actor_id FROM audit_records WHERE id = ?`, "00000000000000000000000000000005").Scan(&historicalActor); err != nil {
			return err
		}
		if historicalActor != "00000000000000000000000000000004" {
			return fmt.Errorf("historical audit actor changed to %q", historicalActor)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify schema-v5 owner migration preservation: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close schema-v6 owner migration fixture: %v", err)
	}
	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("reopen schema-v6 owner migration fixture: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after repeated v6-to-v8 open = %d, %v; want current schema version", version, err)
	}

	rollbackPath := filepath.Join(t.TempDir(), "owner-binding-migration-rollback.sqlite")
	rollbackKey := testKey(t)
	rollbackStore, err := Create(ctx, rollbackPath, rollbackKey)
	if err != nil {
		t.Fatalf("create owner migration rollback fixture: %v", err)
	}
	if err := rollbackStore.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DROP TABLE installation_owner_bindings`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP INDEX actor_password_credentials_owner_binding_identity`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE installation_owner_bindings (marker TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO installation_owner_bindings (marker) VALUES (?)`, testSentinel); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version = 5`)
		return err
	}); err != nil {
		t.Fatalf("prepare owner migration rollback fixture: %v", err)
	}
	if err := rollbackStore.Close(); err != nil {
		t.Fatalf("close owner migration rollback fixture: %v", err)
	}
	if _, err := Open(ctx, rollbackPath, rollbackKey); !errors.Is(err, ErrMigration) {
		t.Fatalf("conflicting owner migration error = %v; want ErrMigration", err)
	}
	fixture := openFixture(t, rollbackPath, rollbackKey, "rw")
	defer fixture.Close()
	var version, indexCount int
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 5 {
		t.Fatalf("schema version after owner migration rollback = %d, %v; want 5", version, err)
	}
	if err := fixture.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'index' AND name = 'actor_password_credentials_owner_binding_identity'`).Scan(&indexCount); err != nil || indexCount != 0 {
		t.Fatalf("partial owner migration index count = %d, %v; want 0", indexCount, err)
	}
	var marker string
	if err := fixture.QueryRowContext(ctx, `SELECT marker FROM installation_owner_bindings`).Scan(&marker); err != nil || marker != testSentinel {
		t.Fatalf("preexisting owner migration conflict = %q, %v", marker, err)
	}
}

func insertTLSMigrationPreservationRecords(ctx context.Context, tx *sql.Tx) error {
	const (
		categoryID = "00000000000000000000000000000001"
		productID  = "00000000000000000000000000000002"
		roleID     = "00000000000000000000000000000003"
		actorID    = "00000000000000000000000000000004"
	)
	statements := []struct {
		query string
		args  []any
	}{
		{query: `INSERT INTO categories (id, name) VALUES (?, ?)`, args: []any{categoryID, "TLS migration category"}},
		{query: `INSERT INTO products (id, name, category_id, base_price_minor, currency_code, currency_scale) VALUES (?, ?, ?, ?, ?, ?)`, args: []any{productID, "TLS migration product", categoryID, int64(1234), "USD", 2}},
		{query: `INSERT INTO roles (role_id, name) VALUES (?, ?)`, args: []any{roleID, "TLS migration role"}},
		{query: `INSERT INTO actors (actor_id, role_id) VALUES (?, ?)`, args: []any{actorID, roleID}},
		{query: `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, args: []any{roleID, "catalog.read"}},
		{query: `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, ?)`, args: []any{actorID, "catalog.edit", "deny"}},
		{query: `INSERT INTO actor_password_credentials (credential_id, actor_id, method, method_version, verifier_format_version, algorithm, algorithm_version, profile_id, salt, verifier, time_cost, memory_kib, parallelism, state, generation, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args: []any{
			"00000000000000000000000000000007", actorID, "password", 1, 1, "argon2id", 19, "synthetic-test-profile",
			bytes.Repeat([]byte{0x2a}, 16), bytes.Repeat([]byte{0x3b}, 32), 2, 19456, 1, "enabled", 1, "2026-12-28T00:00:00Z",
		}},
		{query: `INSERT INTO audit_records (id, actor_id, action, entity_type, entity_id, occurred_at, details_json) VALUES (?, ?, ?, ?, ?, ?, ?)`, args: []any{
			"00000000000000000000000000000005", actorID, "synthetic.migration", "product", productID, "2026-12-28T00:00:00Z", testSentinel,
		}},
		{query: `INSERT INTO outbox_events (id, event_type, aggregate_type, aggregate_id, aggregate_version, occurred_at, payload_json) VALUES (?, ?, ?, ?, ?, ?, ?)`, args: []any{
			"00000000000000000000000000000006", "synthetic.migration", "product", productID, 1, "2026-12-28T00:00:00Z", testSentinel,
		}},
		{query: `INSERT INTO idempotency_records (scope, idempotency_key, request_hash, response_json, created_at) VALUES (?, ?, ?, ?, ?)`, args: []any{
			"tls-migration", "preserved", bytes.Repeat([]byte{0x4c}, 32), testSentinel, "2026-12-28T00:00:00Z",
		}},
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement.query, statement.args...); err != nil {
			return fmt.Errorf("seed schema-v4 TLS migration records: %w", err)
		}
	}
	return nil
}

func TestOpenRejectsUninitializedSchemaZeroWithoutInitializingIt(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "uninitialized-schema.sqlite")
	key := testKey(t)
	fixture := openFixture(t, path, key, "rwc")
	if _, err := fixture.ExecContext(ctx, `PRAGMA user_version = 0`); err != nil {
		t.Fatalf("mark encrypted empty fixture schema v0: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close uninitialized fixture: %v", err)
	}
	before := snapshotArtifacts(t, path)
	if _, err := Open(ctx, path, key); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("open uninitialized schema-v0 database error = %v; want ErrInvalidDatabase", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("opening an uninitialized schema-v0 database modified its artifacts")
	}
	fixture = openFixture(t, path, key, "rw")
	defer fixture.Close()
	var version, tables int
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 0 {
		t.Fatalf("schema version after rejected open = %d, %v; want 0", version, err)
	}
	if err := fixture.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("tables after rejected open = %d, %v; want 0", tables, err)
	}
}

func TestOpenMigratesSchemaV1ToV6PreservingExistingRecords(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v1.sqlite")
	key := testKey(t)
	fixture := openFixture(t, path, key, "rwc")
	if _, err := fixture.ExecContext(ctx, `CREATE TABLE storage_metadata (id INTEGER PRIMARY KEY CHECK (id = 1))`); err != nil {
		t.Fatalf("create schema-v1 metadata: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO storage_metadata (id) VALUES (1)`); err != nil {
		t.Fatalf("insert schema-v1 metadata row: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `CREATE TABLE legacy_records (id TEXT PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create schema-v1 synthetic records: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO legacy_records (id, payload) VALUES (?, ?)`, "legacy-1", testSentinel); err != nil {
		t.Fatalf("insert schema-v1 synthetic record: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
		t.Fatalf("mark schema-v1 fixture: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close schema-v1 fixture: %v", err)
	}

	store, err := Open(ctx, path, key)
	if err != nil {
		t.Fatalf("migrate existing schema-v1 database: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after migration = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		var payload string
		if err := tx.QueryRowContext(ctx, `SELECT payload FROM legacy_records WHERE id = ?`, "legacy-1").Scan(&payload); err != nil {
			return err
		}
		if payload != testSentinel {
			return fmt.Errorf("preserved schema-v1 record = %q, want synthetic sentinel", payload)
		}
		var metadataRows int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_metadata WHERE id = 1`).Scan(&metadataRows); err != nil {
			return err
		}
		if metadataRows != 1 {
			return fmt.Errorf("preserved metadata rows = %d, want 1", metadataRows)
		}
		var catalogTables int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('categories', 'products', 'audit_records', 'outbox_events', 'idempotency_records')`).Scan(&catalogTables); err != nil {
			return err
		}
		if catalogTables != 5 {
			return fmt.Errorf("schema-v2 foundation tables = %d, want 5", catalogTables)
		}
		var identityTables int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('roles', 'actors', 'role_permission_grants', 'actor_permission_overrides')`).Scan(&identityTables); err != nil {
			return err
		}
		if identityTables != 4 {
			return fmt.Errorf("schema-v3 identity tables = %d, want 4", identityTables)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify migrated schema and preserved records: %v", err)
	}
}

func TestOpenMigratesEncryptedSchemaV2ToV6PreservingCatalogAndHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v2.sqlite")
	key := testKey(t)
	fixture := createSchemaV2Fixture(t, path, key, false)
	if err := fixture.Close(); err != nil {
		t.Fatalf("close schema-v2 fixture: %v", err)
	}

	store, err := Open(ctx, path, key)
	if err != nil {
		t.Fatalf("migrate encrypted schema v2 to v3: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after v2-to-v8 migration = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		var categoryName, productName, historicalActor string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM categories WHERE id = ?`, "00000000000000000000000000000001").Scan(&categoryName); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT name FROM products WHERE id = ?`, "00000000000000000000000000000002").Scan(&productName); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT actor_id FROM audit_records WHERE id = ?`, "00000000000000000000000000000003").Scan(&historicalActor); err != nil {
			return err
		}
		if categoryName != "Preserved category" || productName != "Preserved product" || historicalActor != "00000000000000000000000000000099" {
			return fmt.Errorf("preserved catalog/history values = %q, %q, %q", categoryName, productName, historicalActor)
		}
		for _, table := range []string{"categories", "products", "audit_records", "outbox_events", "idempotency_records"} {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil {
				return err
			}
			if count != 1 {
				return fmt.Errorf("preserved %s rows = %d, want 1", table, count)
			}
		}
		var actors, grants int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actors`).Scan(&actors); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM role_permission_grants`).Scan(&grants); err != nil {
			return err
		}
		if actors != 0 || grants != 0 {
			return fmt.Errorf("migration fabricated identity rows: actors=%d grants=%d", actors, grants)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify v2 records survived without fabricated identities: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close migrated schema-v3 store: %v", err)
	}

	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("reopen schema-v3 store: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after repeated v8 open = %d, %v; want current schema version", version, err)
	}
}

func TestSchemaV2ToV3MigrationFailureRollsBackAtomically(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v2-conflict.sqlite")
	key := testKey(t)
	fixture := createSchemaV2Fixture(t, path, key, true)
	if err := fixture.Close(); err != nil {
		t.Fatalf("close conflicting schema-v2 fixture: %v", err)
	}
	before := snapshotArtifacts(t, path)
	store, err := Open(ctx, path, key)
	if store != nil {
		closeStoreOnCleanup(t, store)
	}
	if !errors.Is(err, ErrMigration) {
		t.Fatalf("conflicting schema-v3 migration error = %v; want ErrMigration", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("failed schema-v2-to-v3 migration changed encrypted database artifacts")
	}

	fixture = openFixture(t, path, key, "rw")
	defer fixture.Close()
	var version int
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 2 {
		t.Fatalf("schema version after failed v3 migration = %d, %v; want 2", version, err)
	}
	var conflict string
	if err := fixture.QueryRowContext(ctx, `SELECT payload FROM actors`).Scan(&conflict); err != nil || conflict != "preserve-v2-conflict" {
		t.Fatalf("preexisting conflicting table after rollback = %q, %v", conflict, err)
	}
	var partialTables int
	if err := fixture.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('roles', 'role_permission_grants', 'actor_permission_overrides')`).Scan(&partialTables); err != nil || partialTables != 0 {
		t.Fatalf("partial identity tables after failed migration = %d, %v; want 0", partialTables, err)
	}
}

func TestOpenMigratesEncryptedSchemaV3ToV6PreservingIdentityAndHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v3.sqlite")
	key := testKey(t)
	fixture := createSchemaV3Fixture(t, path, key, false)
	if err := fixture.Close(); err != nil {
		t.Fatalf("close schema-v3 fixture: %v", err)
	}

	store, err := Open(ctx, path, key)
	if err != nil {
		t.Fatalf("migrate encrypted schema v3 to v4: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after v3-to-v8 migration = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		var actorID, roleID, categoryName, productName, historicalActor string
		if err := tx.QueryRowContext(ctx, `SELECT actor_id, role_id FROM actors WHERE actor_id = ?`, "00000000000000000000000000000005").Scan(&actorID, &roleID); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT name FROM categories WHERE id = ?`, "00000000000000000000000000000001").Scan(&categoryName); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT name FROM products WHERE id = ?`, "00000000000000000000000000000002").Scan(&productName); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT actor_id FROM audit_records WHERE id = ?`, "00000000000000000000000000000003").Scan(&historicalActor); err != nil {
			return err
		}
		if actorID != "00000000000000000000000000000005" || roleID != "0000000000000000000000000000000a" || categoryName != "Preserved category" || productName != "Preserved product" || historicalActor != "00000000000000000000000000000099" {
			return fmt.Errorf("preserved v3 identity/catalog/history = %q, %q, %q, %q, %q", actorID, roleID, categoryName, productName, historicalActor)
		}
		for _, table := range []string{"categories", "products", "audit_records", "outbox_events", "idempotency_records", "roles", "actors", "role_permission_grants", "actor_permission_overrides"} {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil {
				return err
			}
			if table == "role_permission_grants" || table == "actor_permission_overrides" {
				if count != 0 {
					return fmt.Errorf("migration fabricated %s rows = %d", table, count)
				}
			} else if count != 1 {
				return fmt.Errorf("preserved %s rows = %d, want 1", table, count)
			}
		}
		var credentials int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM actor_password_credentials`).Scan(&credentials); err != nil {
			return err
		}
		if credentials != 0 {
			return fmt.Errorf("migration fabricated credential rows = %d", credentials)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify v3 identity and business history survived: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close migrated schema-v6 store: %v", err)
	}
	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("reopen schema-v6 store: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after repeated v8 open = %d, %v; want current schema version", version, err)
	}
}

func TestStaleV3MigrationDoesNotReplayAfterAnotherOpenerAdvancesSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v3-stale-opener.sqlite")
	key := testKey(t)
	fixture := createSchemaV3Fixture(t, path, key, false)
	if err := fixture.Close(); err != nil {
		t.Fatalf("close schema-v3 stale-opener fixture: %v", err)
	}
	store, err := Open(ctx, path, key)
	if err != nil {
		t.Fatalf("first opener migrates schema v3: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if err := applyMigration(ctx, store.db, schemaV4Migration, 4); !errors.Is(err, ErrMigration) {
		t.Fatalf("stale v3 migration against schema v6 error = %v; want ErrMigration", err)
	}
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after stale migration attempt = %d, %v; want current schema version", version, err)
	}
}

func TestConcurrentOpenersMigrateSchemaV3Once(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "schema-v3-concurrent-open.sqlite")
	key := testKey(t)
	fixture := createSchemaV3Fixture(t, path, key, false)
	if err := fixture.Close(); err != nil {
		t.Fatalf("close schema-v3 concurrent-open fixture: %v", err)
	}
	const openerCount = 8
	start := make(chan struct{})
	errorsFound := make(chan error, openerCount)
	for index := 0; index < openerCount; index++ {
		go func() {
			<-start
			store, err := Open(ctx, path, key)
			if err != nil {
				errorsFound <- err
				return
			}
			errorsFound <- store.Close()
		}()
	}
	close(start)
	for index := 0; index < openerCount; index++ {
		if err := <-errorsFound; err != nil {
			t.Fatalf("concurrent encrypted schema opener failed: %v", err)
		}
	}
	store, err := Open(ctx, path, key)
	if err != nil {
		t.Fatalf("open schema after concurrent migrations: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version after concurrent migrations = %d, %v; want current schema version", version, err)
	}
}

func TestDraftOrderSchemaV6ToV7MigrationRollsBackAndRetries(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "orders-v7-migration.sqlite")
	key := testKey(t)
	store, err := Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted v7 fixture: %v", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := dropSchemaV9(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE order_draft_lines`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_options`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_groups`); err != nil {
			return err
		}
		for _, statement := range []string{`DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `DROP TABLE order_accounts`} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `CREATE TABLE order_accounts (sentinel TEXT NOT NULL)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO order_accounts(sentinel) VALUES('preserved-v6-row')`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version=6`)
		return err
	}); err != nil {
		t.Fatalf("prepare v6 schema collision: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close v6 collision fixture: %v", err)
	}
	before := snapshotArtifacts(t, path)
	if _, err := Open(ctx, path, key); !errors.Is(err, ErrMigration) {
		t.Fatalf("v6-to-v7 conflict error = %v; want ErrMigration", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("failed schema v7 migration modified encrypted database artifacts")
	}

	// A clean v6 database can then migrate successfully on open.
	retryPath := filepath.Join(t.TempDir(), "orders-v6-retry.sqlite")
	store, err = Create(ctx, retryPath, key)
	if err != nil {
		t.Fatalf("create retry migration fixture: %v", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := dropSchemaV9(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE order_draft_lines`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_options`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_groups`); err != nil {
			return err
		}
		for _, statement := range []string{`DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `DROP TABLE order_accounts`} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version=6`)
		return err
	}); err != nil {
		t.Fatalf("prepare clean v6 migration fixture: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close clean v6 fixture: %v", err)
	}
	store, err = Open(ctx, retryPath, key)
	if err != nil {
		t.Fatalf("migrate clean v6 database through v8: %v", err)
	}
	defer closeStoreOnCleanup(t, store)
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("version after v6 migration retry = %d,%v; want current schema version", version, err)
	}
}

func TestChoiceSchemaV7ToV8MigrationRollsBackAndRetries(t *testing.T) {
	ctx := context.Background()
	key := testKey(t)
	path := filepath.Join(t.TempDir(), "choice-schema-v8.sqlite")
	store, err := Create(ctx, path, key)
	if err != nil {
		t.Fatalf("create encrypted schema fixture: %v", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if err := dropSchemaV9(ctx, tx); err != nil {
			return err
		}
		for _, statement := range []string{`DROP TABLE product_choice_options`, `DROP TABLE product_choice_groups`, `ALTER TABLE order_draft_lines DROP COLUMN applied_options_json`, `PRAGMA user_version=7`} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("prepare clean schema-v7 fixture: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(ctx, path, key)
	if err != nil {
		t.Fatalf("migrate clean schema v7 to v8: %v", err)
	}
	if version, err := store.SchemaVersion(ctx); err != nil || version != currentSchemaVersion {
		t.Fatalf("schema version = %d, %v; want current schema version", version, err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"product_choice_groups", "product_choice_options"} {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return fmt.Errorf("new choice table %s is not empty", table)
			}
		}
		var column int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('order_draft_lines') WHERE name='applied_options_json'`).Scan(&column); err != nil {
			return err
		}
		if column != 1 {
			return fmt.Errorf("applied options snapshot column count = %d", column)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify v8 schema: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	conflictPath := filepath.Join(t.TempDir(), "choice-schema-v8-conflict.sqlite")
	store, err = Create(ctx, conflictPath, key)
	if err != nil {
		t.Fatalf("create v8 conflict fixture: %v", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DROP TABLE product_choice_options`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE order_draft_lines DROP COLUMN applied_options_json`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version=7`)
		return err
	}); err != nil {
		t.Fatalf("prepare colliding v7 fixture: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	before := snapshotArtifacts(t, conflictPath)
	if _, err := Open(ctx, conflictPath, key); !errors.Is(err, ErrMigration) {
		t.Fatalf("v7-v8 conflict error = %v; want ErrMigration", err)
	}
	if after := snapshotArtifacts(t, conflictPath); !equalSnapshots(before, after) {
		t.Fatal("failed v8 migration changed encrypted database artifacts")
	}
}

func dropSchemaV9(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		`DROP TABLE IF EXISTS preparation_station_memberships`,
		`DROP TABLE IF EXISTS order_preparation_task_events`,
		`DROP TABLE IF EXISTS order_preparation_tasks`,
		`DROP TABLE IF EXISTS order_preparation_route_snapshots`,
		`DROP TABLE IF EXISTS product_preparation_routes`,
		`DROP TABLE IF EXISTS preparation_stations`,
		`DROP TABLE IF EXISTS order_preparation_line_snapshots`,
		`DROP TABLE IF EXISTS order_preparation_rounds`,
		`DROP TABLE IF EXISTS order_account_closures`, `DROP INDEX IF EXISTS order_accounts_table_status`, `DROP TABLE IF EXISTS dining_tables`, `DROP TABLE inventory_reservations`, `DROP TABLE order_confirmation_lines`, `DROP TABLE order_confirmations`, `DROP TABLE product_inventory_state`, `ALTER TABLE order_accounts DROP COLUMN modality_code`, `ALTER TABLE order_accounts DROP COLUMN table_id`} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func TestSchemaV3ToV4MigrationFailureRollsBackAtomically(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v3-conflict.sqlite")
	key := testKey(t)
	fixture := createSchemaV3Fixture(t, path, key, true)
	if err := fixture.Close(); err != nil {
		t.Fatalf("close conflicting schema-v3 fixture: %v", err)
	}
	before := snapshotArtifacts(t, path)
	store, err := Open(ctx, path, key)
	if store != nil {
		closeStoreOnCleanup(t, store)
	}
	if !errors.Is(err, ErrMigration) {
		t.Fatalf("conflicting schema-v4 migration error = %v; want ErrMigration", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("failed schema-v3-to-v4 migration changed encrypted database artifacts")
	}
	fixture = openFixture(t, path, key, "rw")
	defer fixture.Close()
	var version, credentialTables, conflictingIndexes int
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("schema version after failed migration = %d, %v; want 3", version, err)
	}
	if err := fixture.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'actor_password_credentials'`).Scan(&credentialTables); err != nil || credentialTables != 0 {
		t.Fatalf("partial credential table after failed migration = %d, %v; want 0", credentialTables, err)
	}
	if err := fixture.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'index' AND name = 'actor_password_credentials_actor_method_unique'`).Scan(&conflictingIndexes); err != nil || conflictingIndexes != 1 {
		t.Fatalf("preexisting migration conflict index after rollback = %d, %v; want 1", conflictingIndexes, err)
	}
}

func TestSchemaV2MigrationFailureRollsBackAllChanges(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "schema-v1-conflict.sqlite")
	key := testKey(t)
	fixture := openFixture(t, path, key, "rwc")
	for _, statement := range []string{
		`CREATE TABLE storage_metadata (id INTEGER PRIMARY KEY CHECK (id = 1))`,
		`INSERT INTO storage_metadata (id) VALUES (1)`,
		`CREATE TABLE products (payload TEXT NOT NULL)`,
		`INSERT INTO products (payload) VALUES ('preserve-v1-conflict')`,
		`PRAGMA user_version = 1`,
	} {
		if _, err := fixture.ExecContext(ctx, statement); err != nil {
			t.Fatalf("prepare conflicting schema-v1 fixture with %q: %v", statement, err)
		}
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close conflicting schema-v1 fixture: %v", err)
	}

	before := snapshotArtifacts(t, path)
	if _, err := Open(ctx, path, key); !errors.Is(err, ErrMigration) {
		t.Fatalf("conflicting schema-v2 migration error = %v; want ErrMigration", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("failed schema-v2 migration changed encrypted database artifacts")
	}

	fixture = openFixture(t, path, key, "rw")
	defer fixture.Close()
	var version int
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("schema version after failed schema-v2 migration = %d, %v; want 1", version, err)
	}
	var categoryTableCount int
	if err := fixture.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'categories'`).Scan(&categoryTableCount); err != nil || categoryTableCount != 0 {
		t.Fatalf("partial categories table count after failed migration = %d, %v; want 0", categoryTableCount, err)
	}
	var conflictingRecord string
	if err := fixture.QueryRowContext(ctx, `SELECT payload FROM products`).Scan(&conflictingRecord); err != nil || conflictingRecord != "preserve-v1-conflict" {
		t.Fatalf("preserved conflicting v1 record = %q, %v", conflictingRecord, err)
	}
}

func TestCatalogSchemaConstraintsAndTransactionalPrimitives(t *testing.T) {
	ctx := context.Background()
	store, err := Create(ctx, filepath.Join(t.TempDir(), "catalog.sqlite"), testKey(t))
	if err != nil {
		t.Fatalf("create encrypted catalog fixture: %v", err)
	}
	closeStoreOnCleanup(t, store)

	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		expectRejected := func(statement string, args ...any) error {
			if _, err := tx.ExecContext(ctx, statement, args...); err == nil {
				return fmt.Errorf("constraint accepted invalid statement: %s", statement)
			}
			return nil
		}
		var foreignKeys int
		if err := tx.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
			return err
		}
		if foreignKeys != 1 {
			return fmt.Errorf("foreign-key enforcement = %d, want 1", foreignKeys)
		}
		var recursiveTriggers int
		if err := tx.QueryRowContext(ctx, `PRAGMA recursive_triggers`).Scan(&recursiveTriggers); err != nil {
			return err
		}
		if recursiveTriggers != 1 {
			return fmt.Errorf("recursive-trigger enforcement = %d, want 1", recursiveTriggers)
		}

		categoryInsert := `INSERT INTO categories (id, name, is_active, version) VALUES (?, ?, ?, ?)`
		categories := []struct {
			id, name string
			active   int
		}{
			{"00000000000000000000000000000001", "Bebidas", 1},
			{"00000000000000000000000000000002", "Comida", 1},
			{"00000000000000000000000000000003", "Bebidas", 0},
		}
		for _, category := range categories {
			if _, err := tx.ExecContext(ctx, categoryInsert, category.id, category.name, category.active, 1); err != nil {
				return fmt.Errorf("insert valid synthetic category %q: %w", category.name, err)
			}
		}
		for _, invalid := range []struct {
			id, name string
			active   int
			version  int
		}{
			{"INVALID", "Otra", 1, 1},
			{"00000000000000000000000000000004", "  ", 1, 1},
			{"00000000000000000000000000000004", "Otra", 2, 1},
			{"00000000000000000000000000000004", "Otra", 1, 0},
		} {
			if err := expectRejected(categoryInsert, invalid.id, invalid.name, invalid.active, invalid.version); err != nil {
				return err
			}
		}
		if err := expectRejected(categoryInsert, "00000000000000000000000000000004", "bebidas", 1, 1); err != nil {
			return fmt.Errorf("active category name uniqueness: %w", err)
		}

		productInsert := `INSERT INTO products (id, name, category_id, base_price_minor, currency_code, currency_scale, is_active, version) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
		products := []struct {
			id, name, category string
			minor              int64
			code               string
			scale, active      int
		}{
			{"00000000000000000000000000000011", "Agua", categories[0].id, 22500, "MXN", 2, 1},
			{"00000000000000000000000000000012", "Muestra", categories[0].id, 0, "MXN", 2, 1},
			{"00000000000000000000000000000013", "Agua", categories[1].id, 1999, "MXN", 2, 1},
			{"00000000000000000000000000000014", "Agua", categories[0].id, 1999, "MXN", 2, 0},
			{"00000000000000000000000000000015", "Límite", categories[1].id, int64(1<<63 - 1), "MXN", 2, 1},
		}
		for _, product := range products {
			if _, err := tx.ExecContext(ctx, productInsert, product.id, product.name, product.category, product.minor, product.code, product.scale, product.active, 1); err != nil {
				return fmt.Errorf("insert valid synthetic product %q: %w", product.name, err)
			}
		}
		for _, invalid := range []struct {
			id, name, category string
			minor              any
			code               string
			scale, active      int
		}{
			{"INVALID", "Otra", categories[0].id, int64(1), "MXN", 2, 1},
			{"00000000000000000000000000000016", " ", categories[0].id, int64(1), "MXN", 2, 1},
			{"00000000000000000000000000000016", "Otra", "00000000000000000000000000000099", int64(1), "MXN", 2, 1},
			{"00000000000000000000000000000016", "Otra", categories[0].id, int64(-1), "MXN", 2, 1},
			{"00000000000000000000000000000016", "Otra", categories[0].id, 1.5, "MXN", 2, 1},
			{"00000000000000000000000000000016", "Otra", categories[0].id, int64(1), "mxn", 2, 1},
			{"00000000000000000000000000000016", "Otra", categories[0].id, int64(1), "MXN", 19, 1},
			{"00000000000000000000000000000016", "Otra", categories[0].id, int64(1), "MXN", 2, 2},
		} {
			if err := expectRejected(productInsert, invalid.id, invalid.name, invalid.category, invalid.minor, invalid.code, invalid.scale, invalid.active, 1); err != nil {
				return err
			}
		}
		if err := expectRejected(productInsert, products[0].id, "agua", categories[0].id, int64(1), "MXN", 2, 1, 1); err != nil {
			return fmt.Errorf("active product name uniqueness within category: %w", err)
		}
		if err := expectRejected(`DELETE FROM categories WHERE id = ?`, categories[0].id); err != nil {
			return fmt.Errorf("referenced category deletion: %w", err)
		}
		if err := expectRejected(`DELETE FROM categories WHERE id = ?`, categories[2].id); err != nil {
			return fmt.Errorf("unreferenced archived category deletion: %w", err)
		}
		if err := expectRejected(`DELETE FROM products WHERE id = ?`, products[0].id); err != nil {
			return fmt.Errorf("product deletion: %w", err)
		}
		if err := expectRejected(`UPDATE products SET id = ? WHERE id = ?`, "00000000000000000000000000000021", products[0].id); err != nil {
			return fmt.Errorf("stable product identifier: %w", err)
		}
		var storedType string
		var storedPrice int64
		if err := tx.QueryRowContext(ctx, `SELECT typeof(base_price_minor), base_price_minor FROM products WHERE id = ?`, products[0].id).Scan(&storedType, &storedPrice); err != nil {
			return err
		}
		if storedType != "integer" || storedPrice != 22500 {
			return fmt.Errorf("stored price = %s/%d; want integer/22500", storedType, storedPrice)
		}
		result, err := tx.ExecContext(ctx, `UPDATE products SET version = version + 1 WHERE id = ? AND version = 1`, products[0].id)
		if err != nil {
			return err
		}
		if affected, err := result.RowsAffected(); err != nil || affected != 1 {
			return fmt.Errorf("optimistic version update affected %d rows, %v; want 1", affected, err)
		}
		result, err = tx.ExecContext(ctx, `UPDATE products SET version = version + 1 WHERE id = ? AND version = 1`, products[0].id)
		if err != nil {
			return err
		}
		if affected, err := result.RowsAffected(); err != nil || affected != 0 {
			return fmt.Errorf("stale optimistic version update affected %d rows, %v; want 0", affected, err)
		}

		actorID := "00000000000000000000000000000031"
		auditID := "00000000000000000000000000000032"
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_records (id, actor_id, action, entity_type, entity_id, occurred_at, details_json) VALUES (?, ?, 'catalog.created', 'category', ?, 'synthetic-time', '{}')`, auditID, actorID, categories[0].id); err != nil {
			return fmt.Errorf("insert synthetic audit record: %w", err)
		}
		if err := expectRejected(`UPDATE audit_records SET action = 'changed' WHERE id = ?`, auditID); err != nil {
			return fmt.Errorf("audit immutability: %w", err)
		}
		if err := expectRejected(`DELETE FROM audit_records WHERE id = ?`, auditID); err != nil {
			return fmt.Errorf("audit retention: %w", err)
		}
		outboxID := "00000000000000000000000000000033"
		if _, err := tx.ExecContext(ctx, `INSERT INTO outbox_events (id, event_type, aggregate_type, aggregate_id, aggregate_version, occurred_at, payload_json) VALUES (?, 'catalog.created', 'category', ?, 1, 'synthetic-time', '{}')`, outboxID, categories[0].id); err != nil {
			return fmt.Errorf("insert synthetic outbox event: %w", err)
		}
		if err := expectRejected(`UPDATE outbox_events SET event_type = 'changed' WHERE id = ?`, outboxID); err != nil {
			return fmt.Errorf("outbox event immutability: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records (scope, idempotency_key, request_hash, response_json, created_at) VALUES ('catalog.create', 'synthetic-key', ?, '{}', 'synthetic-time')`, make([]byte, 32)); err != nil {
			return fmt.Errorf("insert synthetic idempotency record: %w", err)
		}
		return expectRejected(`INSERT INTO idempotency_records (scope, idempotency_key, request_hash, response_json, created_at) VALUES ('catalog.create', 'synthetic-key', ?, '{}', 'synthetic-time')`, make([]byte, 32))
	}); err != nil {
		t.Fatalf("verify schema constraints and transactional primitives: %v", err)
	}
}

func TestPersistentIdentitySchemaEnforcesStableIDsUniquenessAndForeignKeys(t *testing.T) {
	ctx := context.Background()
	store, err := Create(ctx, filepath.Join(t.TempDir(), "identity-schema.sqlite"), testKey(t))
	if err != nil {
		t.Fatalf("create encrypted identity schema fixture: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		expectRejected := func(statement string, args ...any) error {
			if _, err := tx.ExecContext(ctx, statement, args...); err == nil {
				return fmt.Errorf("identity constraint accepted invalid statement: %s", statement)
			}
			return nil
		}
		roleID := "0000000000000000000000000000000a"
		actorID := "00000000000000000000000000000001"
		permission := "catalog.read"
		if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name) VALUES (?, ?)`, roleID, "cashier"); err != nil {
			return err
		}
		if err := expectRejected(`INSERT INTO roles (role_id, name) VALUES (?, ?)`, "0000000000000000000000000000000b", "Cashier"); err != nil {
			return fmt.Errorf("case-insensitive role name uniqueness: %w", err)
		}
		if err := expectRejected(`UPDATE roles SET role_id = ? WHERE role_id = ?`, "0000000000000000000000000000000b", roleID); err != nil {
			return fmt.Errorf("stable role identifier: %w", err)
		}
		if err := expectRejected(`DELETE FROM roles WHERE role_id = ?`, roleID); err != nil {
			return fmt.Errorf("roles are disabled instead of deleted: %w", err)
		}
		if err := expectRejected(`INSERT INTO actors (actor_id, role_id) VALUES (?, ?)`, actorID, "0000000000000000000000000000000f"); err != nil {
			return fmt.Errorf("actor role foreign key: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id) VALUES (?, ?)`, actorID, roleID); err != nil {
			return err
		}
		if err := expectRejected(`UPDATE actors SET actor_id = ? WHERE actor_id = ?`, "00000000000000000000000000000002", actorID); err != nil {
			return fmt.Errorf("stable actor identifier: %w", err)
		}
		if err := expectRejected(`DELETE FROM actors WHERE actor_id = ?`, actorID); err != nil {
			return fmt.Errorf("actors are disabled instead of deleted: %w", err)
		}
		if err := expectRejected(`INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, "0000000000000000000000000000000f", permission); err != nil {
			return fmt.Errorf("role grant foreign key: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, permission); err != nil {
			return err
		}
		if err := expectRejected(`INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, permission); err != nil {
			return fmt.Errorf("role grant uniqueness: %w", err)
		}
		if err := expectRejected(`INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'allow')`, "00000000000000000000000000000002", permission); err != nil {
			return fmt.Errorf("actor override foreign key: %w", err)
		}
		if err := expectRejected(`INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'inherit')`, actorID, permission); err != nil {
			return fmt.Errorf("override effect constraint: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'allow')`, actorID, permission); err != nil {
			return err
		}
		if err := expectRejected(`INSERT INTO actor_permission_overrides (actor_id, permission_id, effect) VALUES (?, ?, 'deny')`, actorID, permission); err != nil {
			return fmt.Errorf("override uniqueness: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify persistent identity schema constraints: %v", err)
	}
}

func TestDomainFoundationRowsShareRollbackBoundary(t *testing.T) {
	ctx := context.Background()
	store, err := Create(ctx, filepath.Join(t.TempDir(), "domain-rollback.sqlite"), testKey(t))
	if err != nil {
		t.Fatalf("create encrypted transaction fixture: %v", err)
	}
	closeStoreOnCleanup(t, store)
	rollback := errors.New("synthetic transaction abort")
	err = store.Transaction(ctx, func(tx *sql.Tx) error {
		categoryID := "00000000000000000000000000000041"
		if _, err := tx.ExecContext(ctx, `INSERT INTO categories (id, name) VALUES (?, 'Atomic category')`, categoryID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO products (id, name, category_id, base_price_minor, currency_code, currency_scale) VALUES (?, 'Atomic product', ?, 0, 'MXN', 2)`, "00000000000000000000000000000042", categoryID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO audit_records (id, actor_id, action, entity_type, entity_id, occurred_at, details_json) VALUES (?, ?, 'synthetic', 'category', ?, 'synthetic-time', '{}')`, "00000000000000000000000000000043", "00000000000000000000000000000044", categoryID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO outbox_events (id, event_type, aggregate_type, aggregate_id, aggregate_version, occurred_at, payload_json) VALUES (?, 'synthetic', 'category', ?, 1, 'synthetic-time', '{}')`, "00000000000000000000000000000045", categoryID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO idempotency_records (scope, idempotency_key, request_hash, response_json, created_at) VALUES ('synthetic', 'atomic', ?, '{}', 'synthetic-time')`, make([]byte, 32)); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("atomic fixture transaction error = %v; want abort error", err)
	}
	if err := store.Transaction(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"categories", "products", "audit_records", "outbox_events", "idempotency_records"} {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return fmt.Errorf("rows in %s after rollback = %d, want 0", table, count)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rollback across domain foundation tables: %v", err)
	}
}

func TestUnsupportedSchemaAndUnopenableDatabaseArePreserved(t *testing.T) {
	ctx := context.Background()
	key := testKey(t)
	path := filepath.Join(t.TempDir(), "future.sqlite")
	fixture := openFixture(t, path, key, "rwc")
	if _, err := fixture.ExecContext(ctx, `CREATE TABLE synthetic_records (payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create future-version fixture: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO synthetic_records (payload) VALUES (?)`, testSentinel); err != nil {
		t.Fatalf("insert future-version synthetic data: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `PRAGMA user_version = 99`); err != nil {
		t.Fatalf("set unsupported schema version: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close future-version fixture: %v", err)
	}
	before := snapshotArtifacts(t, path)
	if _, err := Open(ctx, path, key); !errors.Is(err, ErrUnsupportedSchema) {
		t.Fatalf("future schema error = %v; want ErrUnsupportedSchema", err)
	}
	if after := snapshotArtifacts(t, path); !equalSnapshots(before, after) {
		t.Fatal("unsupported-schema open modified existing database artifacts")
	}

	corruptPath := filepath.Join(t.TempDir(), "unopenable.sqlite")
	corruptContents := []byte{0x00, 0x7f, 0x13, 0x42, 0x55}
	if err := os.WriteFile(corruptPath, corruptContents, 0o600); err != nil {
		t.Fatalf("write synthetic invalid database fixture: %v", err)
	}
	if _, err := Open(ctx, corruptPath, key); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("invalid database error = %v; want ErrInvalidDatabase", err)
	}
	if after, err := os.ReadFile(corruptPath); err != nil || !bytes.Equal(after, corruptContents) {
		t.Fatalf("failed open changed invalid database: %x, %v", after, err)
	}

	plainPath := filepath.Join(t.TempDir(), "plaintext.sqlite")
	plainDB, err := sql.Open("sqlite3", plainDataSourceName(plainPath))
	if err != nil {
		t.Fatalf("prepare plaintext-only synthetic fixture: %v", err)
	}
	t.Cleanup(func() { _ = plainDB.Close() })
	plainDB.SetMaxOpenConns(1)
	if err := plainDB.PingContext(ctx); err != nil {
		t.Fatalf("open plaintext-only synthetic fixture: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx, `CREATE TABLE synthetic_records (payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create plaintext-only synthetic fixture table: %v", err)
	}
	if _, err := plainDB.ExecContext(ctx, `INSERT INTO synthetic_records (payload) VALUES (?)`, testSentinel); err != nil {
		t.Fatalf("insert plaintext-only synthetic fixture data: %v", err)
	}
	if err := plainDB.Close(); err != nil {
		t.Fatalf("close plaintext-only synthetic fixture: %v", err)
	}
	plainBefore := snapshotArtifacts(t, plainPath)
	if _, err := Open(ctx, plainPath, key); !errors.Is(err, ErrInvalidDatabase) {
		t.Fatalf("plaintext-only file open error = %v; want ErrInvalidDatabase", err)
	}
	if plainAfter := snapshotArtifacts(t, plainPath); !equalSnapshots(plainBefore, plainAfter) {
		t.Fatal("encrypted open modified the plaintext-only fixture")
	}
}

func TestTransactionOwnershipIsScopedToActiveStoreCallback(t *testing.T) {
	ctx := context.Background()
	first, err := Create(ctx, filepath.Join(t.TempDir(), "transaction-owner-one.sqlite"), testKey(t))
	if err != nil {
		t.Fatalf("create first transaction ownership store: %v", err)
	}
	closeStoreOnCleanup(t, first)
	second, err := Create(ctx, filepath.Join(t.TempDir(), "transaction-owner-two.sqlite"), testKey(t))
	if err != nil {
		t.Fatalf("create second transaction ownership store: %v", err)
	}
	closeStoreOnCleanup(t, second)
	var completed *sql.Tx
	if err := first.Transaction(ctx, func(tx *sql.Tx) error {
		completed = tx
		if !first.OwnsTransaction(tx) || second.OwnsTransaction(tx) {
			return errors.New("active transaction ownership was not scoped to its Store")
		}
		return nil
	}); err != nil {
		t.Fatalf("run transaction ownership probe: %v", err)
	}
	if first.OwnsTransaction(completed) || second.OwnsTransaction(completed) {
		t.Fatal("completed transaction remained registered with a Store")
	}
}

func TestClosedStoreRejectsTransactions(t *testing.T) {
	ctx := context.Background()
	store, err := Create(ctx, filepath.Join(t.TempDir(), "closed.sqlite"), testKey(t))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	closeStoreOnCleanup(t, store)
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if err := store.Transaction(ctx, func(*sql.Tx) error { return nil }); !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("transaction on closed store error = %v; want ErrStoreClosed", err)
	}
}

func closeStoreOnCleanup(t *testing.T, store *Store) {
	t.Helper()
	t.Cleanup(func() { _ = store.Close() })
}

func createSchemaV2Fixture(t *testing.T, path string, key []byte, conflictingActorTable bool) *sql.DB {
	t.Helper()
	ctx := context.Background()
	fixture := openFixture(t, path, key, "rwc")
	for _, statement := range append([]string{
		`CREATE TABLE storage_metadata (id INTEGER PRIMARY KEY CHECK (id = 1))`,
		`INSERT INTO storage_metadata (id) VALUES (1)`,
	}, schemaV2Migration...) {
		if _, err := fixture.ExecContext(ctx, statement); err != nil {
			t.Fatalf("create encrypted schema-v2 fixture with %q: %v", statement, err)
		}
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{query: `INSERT INTO categories (id, name) VALUES (?, ?)`, args: []any{"00000000000000000000000000000001", "Preserved category"}},
		{query: `INSERT INTO products (id, name, category_id, base_price_minor, currency_code, currency_scale) VALUES (?, ?, ?, ?, ?, ?)`, args: []any{"00000000000000000000000000000002", "Preserved product", "00000000000000000000000000000001", int64(1234), "USD", 2}},
		{query: `INSERT INTO audit_records (id, actor_id, action, entity_type, entity_id, occurred_at, details_json) VALUES (?, ?, ?, ?, ?, ?, ?)`, args: []any{"00000000000000000000000000000003", "00000000000000000000000000000099", "historical.synthetic", "category", "00000000000000000000000000000001", "2026-12-28T00:00:00Z", testSentinel}},
		{query: `INSERT INTO outbox_events (id, event_type, aggregate_type, aggregate_id, aggregate_version, occurred_at, payload_json) VALUES (?, ?, ?, ?, ?, ?, ?)`, args: []any{"00000000000000000000000000000004", "historical.synthetic", "category", "00000000000000000000000000000001", 1, "2026-12-28T00:00:00Z", testSentinel}},
		{query: `INSERT INTO idempotency_records (scope, idempotency_key, request_hash, response_json, created_at) VALUES (?, ?, ?, ?, ?)`, args: []any{"legacy-scope", "legacy-key", make([]byte, 32), "{}", "2026-12-28T00:00:00Z"}},
	} {
		if _, err := fixture.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatalf("seed encrypted schema-v2 fixture: %v", err)
		}
	}
	if conflictingActorTable {
		if _, err := fixture.ExecContext(ctx, `CREATE TABLE actors (payload TEXT NOT NULL)`); err != nil {
			t.Fatalf("create intentional schema-v3 migration conflict: %v", err)
		}
		if _, err := fixture.ExecContext(ctx, `INSERT INTO actors (payload) VALUES ('preserve-v2-conflict')`); err != nil {
			t.Fatalf("seed intentional migration conflict: %v", err)
		}
	}
	if _, err := fixture.ExecContext(ctx, `PRAGMA user_version = 2`); err != nil {
		t.Fatalf("mark encrypted schema-v2 fixture: %v", err)
	}
	return fixture
}

func createSchemaV3Fixture(t *testing.T, path string, key []byte, conflictingCredentialIndex bool) *sql.DB {
	t.Helper()
	ctx := context.Background()
	fixture := createSchemaV2Fixture(t, path, key, false)
	for _, statement := range schemaV3Migration {
		if _, err := fixture.ExecContext(ctx, statement); err != nil {
			t.Fatalf("create encrypted schema-v3 fixture with %q: %v", statement, err)
		}
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO roles (role_id, name, is_enabled) VALUES (?, ?, 1)`, "0000000000000000000000000000000a", "synthetic-v3-role"); err != nil {
		t.Fatalf("seed schema-v3 role: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id, is_enabled) VALUES (?, ?, 1)`, "00000000000000000000000000000005", "0000000000000000000000000000000a"); err != nil {
		t.Fatalf("seed schema-v3 actor: %v", err)
	}
	if conflictingCredentialIndex {
		if _, err := fixture.ExecContext(ctx, `CREATE INDEX actor_password_credentials_actor_method_unique ON actors(actor_id)`); err != nil {
			t.Fatalf("create intentional schema-v4 migration conflict: %v", err)
		}
	}
	if _, err := fixture.ExecContext(ctx, `PRAGMA user_version = 3`); err != nil {
		t.Fatalf("mark encrypted schema-v3 fixture: %v", err)
	}
	return fixture
}

func openFixture(t *testing.T, path string, key []byte, mode string) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite3", testDataSourceName(path, key, mode))
	if err != nil {
		t.Fatalf("prepare encrypted SQLite fixture connection: %v", err)
	}
	database.SetMaxOpenConns(1)
	if err := database.Ping(); err != nil {
		database.Close()
		t.Fatalf("connect encrypted SQLite fixture: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func testDataSourceName(path string, key []byte, mode string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		panic("test fixture path must be absolute")
	}
	query := url.Values{}
	query.Set("hexkey", fmt.Sprintf("%x", key))
	query.Set("mode", mode)
	query.Set("vfs", "adiantum")
	fileURL := url.URL{Scheme: "file", RawQuery: query.Encode()}
	if runtime.GOOS == "windows" {
		fileURL.Opaque = filepath.ToSlash(absolute)
	} else {
		fileURL.Path = filepath.ToSlash(absolute)
	}
	return fileURL.String()
}

func plainDataSourceName(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		panic("test fixture path must be absolute")
	}
	query := url.Values{}
	query.Set("mode", "rwc")
	fileURL := url.URL{Scheme: "file", RawQuery: query.Encode()}
	if runtime.GOOS == "windows" {
		fileURL.Opaque = filepath.ToSlash(absolute)
	} else {
		fileURL.Path = filepath.ToSlash(absolute)
	}
	return fileURL.String()
}

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal("generate synthetic test key")
	}
	t.Cleanup(func() {
		for i := range key {
			key[i] = 0
		}
	})
	return key
}

func snapshotArtifacts(t *testing.T, path string) map[string][sha256.Size]byte {
	t.Helper()
	snapshot := make(map[string][sha256.Size]byte)
	for _, artifact := range []string{path, path + "-wal", path + "-journal", path + "-shm"} {
		contents, err := os.ReadFile(artifact)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read synthetic database artifact %s: %v", filepath.Base(artifact), err)
		}
		snapshot[filepath.Base(artifact)] = sha256.Sum256(contents)
	}
	return snapshot
}

func equalSnapshots(left, right map[string][sha256.Size]byte) bool {
	if len(left) != len(right) {
		return false
	}
	for name, digest := range left {
		if right[name] != digest {
			return false
		}
	}
	return true
}

func assertSentinelAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		contents, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("read synthetic database artifact %s: %v", filepath.Base(path), err)
		}
		if bytes.Contains(contents, []byte(testSentinel)) {
			t.Fatalf("synthetic plaintext sentinel appeared in %s", filepath.Base(path))
		}
	}
}
