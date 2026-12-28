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
	if version, err := store.SchemaVersion(ctx); err != nil || version != 1 {
		t.Fatalf("initial schema version = %d, %v; want 1", version, err)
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
	if _, err := fixture.ExecContext(ctx, `CREATE TABLE storage_metadata (payload TEXT NOT NULL)`); err != nil {
		t.Fatalf("create intentional migration conflict: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `INSERT INTO storage_metadata (payload) VALUES (?)`, testSentinel); err != nil {
		t.Fatalf("insert preexisting synthetic data: %v", err)
	}
	if _, err := fixture.ExecContext(ctx, `PRAGMA user_version = 0`); err != nil {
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
	if err := fixture.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 0 {
		t.Fatalf("schema version after failed migration = %d, %v; want 0", version, err)
	}
	if _, err := fixture.ExecContext(ctx, `DROP TABLE storage_metadata`); err != nil {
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
	if version, err := store.SchemaVersion(ctx); err != nil || version != 1 {
		t.Fatalf("schema version after repeated open = %d, %v; want 1", version, err)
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

func TestOpenMigratesSchemaV1ToV2PreservingExistingRecords(t *testing.T) {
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
	if version, err := store.SchemaVersion(ctx); err != nil || version != 2 {
		t.Fatalf("schema version after migration = %d, %v; want 2", version, err)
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
		return nil
	}); err != nil {
		t.Fatalf("verify migrated schema and preserved records: %v", err)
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
