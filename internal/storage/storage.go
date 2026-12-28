package storage

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

const (
	databaseKeySize      = 32
	currentSchemaVersion = 1
)

var (
	ErrInvalidContext    = errors.New("storage context is required")
	ErrInvalidKey        = errors.New("storage key must be a nonzero 32-byte key")
	ErrInvalidPath       = errors.New("storage path is invalid")
	ErrDatabaseExists    = errors.New("storage database already exists")
	ErrDatabaseMissing   = errors.New("storage database does not exist")
	ErrDatabaseCreate    = errors.New("encrypted storage database could not be created")
	ErrInvalidDatabase   = errors.New("encrypted storage database could not be opened")
	ErrUnsupportedSchema = errors.New("storage database schema version is unsupported")
	ErrMigration         = errors.New("storage schema migration failed")
	ErrTransaction       = errors.New("storage transaction failed")
	ErrInvalidCallback   = errors.New("storage transaction callback is required")
	ErrStoreClosed       = errors.New("storage is closed")
	ErrStoreClose        = errors.New("storage could not be closed cleanly")
)

// Store owns one SQLite connection pool and its lifecycle. The key is injected
// by the caller; this package does not provide production key custody.
type Store struct {
	db     *sql.DB
	mu     sync.Mutex
	closed bool
}

// Create exclusively creates and initializes a new encrypted database. It
// never replaces an existing path and accepts only a caller-injected key.
func Create(ctx context.Context, path string, key []byte) (*Store, error) {
	if err := validateInputs(ctx, path, key); err != nil {
		return nil, err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, ErrInvalidPath
	}
	parentInfo, err := os.Stat(filepath.Dir(absolute))
	if err != nil || !parentInfo.IsDir() {
		return nil, ErrInvalidPath
	}
	if _, err := os.Lstat(absolute); err == nil {
		return nil, ErrDatabaseExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, ErrInvalidPath
	}
	for _, suffix := range []string{"-wal", "-journal", "-shm"} {
		if _, err := os.Lstat(absolute + suffix); err == nil {
			return nil, ErrDatabaseExists
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, ErrInvalidPath
		}
	}

	file, err := os.OpenFile(absolute, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, ErrDatabaseExists
		}
		return nil, ErrDatabaseCreate
	}
	createdInfo, statErr := file.Stat()
	closeErr := file.Close()
	if statErr != nil || closeErr != nil {
		if statErr == nil {
			removeCreatedFile(absolute, createdInfo)
		}
		return nil, ErrDatabaseCreate
	}

	store, err := openDatabase(ctx, absolute, key)
	if err != nil {
		removeCreatedFile(absolute, createdInfo)
		return nil, err
	}
	return store, nil
}

// Open opens and migrates an existing encrypted database without creating a
// replacement when the path, key, database contents, or schema are invalid.
func Open(ctx context.Context, path string, key []byte) (*Store, error) {
	if err := validateInputs(ctx, path, key); err != nil {
		return nil, err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, ErrInvalidPath
	}
	info, err := os.Lstat(absolute)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrDatabaseMissing
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() == 0 {
		return nil, ErrInvalidDatabase
	}
	return openDatabase(ctx, absolute, key)
}

// SchemaVersion returns the committed SQLite user_version for this store.
func (store *Store) SchemaVersion(ctx context.Context) (int, error) {
	if ctx == nil {
		return 0, ErrInvalidContext
	}
	if err := store.checkOpen(); err != nil {
		return 0, err
	}
	var version int
	if err := store.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return 0, ErrInvalidDatabase
	}
	return version, nil
}

// Transaction executes fn atomically and rolls back when fn returns an error.
// The callback receives only a transaction; callers cannot retain the pool.
func (store *Store) Transaction(ctx context.Context, fn func(*sql.Tx) error) error {
	if ctx == nil {
		return ErrInvalidContext
	}
	if fn == nil {
		return ErrInvalidCallback
	}
	if err := store.checkOpen(); err != nil {
		return err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrTransaction
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return ErrTransaction
	}
	return nil
}

// Close closes the owned connection pool. Repeated calls are safe.
func (store *Store) Close() error {
	if store == nil {
		return ErrStoreClosed
	}
	store.mu.Lock()
	if store.closed {
		store.mu.Unlock()
		return nil
	}
	store.closed = true
	db := store.db
	store.mu.Unlock()
	if db == nil {
		return ErrStoreClosed
	}
	if db.Close() != nil {
		return ErrStoreClose
	}
	return nil
}

func (store *Store) checkOpen() error {
	if store == nil {
		return ErrStoreClosed
	}
	store.mu.Lock()
	closed := store.closed || store.db == nil
	store.mu.Unlock()
	if closed {
		return ErrStoreClosed
	}
	return nil
}

func validateInputs(ctx context.Context, path string, key []byte) error {
	if ctx == nil {
		return ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if path == "" {
		return ErrInvalidPath
	}
	if len(key) != databaseKeySize || allZero(key) {
		return ErrInvalidKey
	}
	return nil
}

func openDatabase(ctx context.Context, path string, key []byte) (*Store, error) {
	db, err := sql.Open("sqlite3", dataSourceName(path, key))
	if err != nil {
		return nil, ErrInvalidDatabase
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	store := &Store{db: db}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, ErrInvalidDatabase
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_schema`).Scan(new(int)); err != nil {
		_ = db.Close()
		return nil, ErrInvalidDatabase
	}
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	var metadataRows int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM storage_metadata WHERE id = 1`).Scan(&metadataRows); err != nil || metadataRows != 1 {
		_ = db.Close()
		return nil, ErrInvalidDatabase
	}
	return store, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return ErrInvalidDatabase
	}
	if version < 0 || version > currentSchemaVersion {
		return ErrUnsupportedSchema
	}
	if version == currentSchemaVersion {
		return nil
	}
	if version != 0 {
		return ErrUnsupportedSchema
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrMigration
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE storage_metadata (id INTEGER PRIMARY KEY CHECK (id = 1))`); err != nil {
		_ = tx.Rollback()
		return ErrMigration
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO storage_metadata (id) VALUES (1)`); err != nil {
		_ = tx.Rollback()
		return ErrMigration
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = 1`); err != nil {
		_ = tx.Rollback()
		return ErrMigration
	}
	if err := tx.Commit(); err != nil {
		return ErrMigration
	}
	return nil
}

func dataSourceName(path string, key []byte) string {
	uriPath := filepath.ToSlash(path)
	query := url.Values{}
	query.Set("hexkey", hex.EncodeToString(key))
	query.Set("mode", "rw")
	query.Set("vfs", "adiantum")
	fileURL := url.URL{Scheme: "file", RawQuery: query.Encode()}
	if runtime.GOOS == "windows" {
		fileURL.Opaque = uriPath
	} else {
		fileURL.Path = uriPath
	}
	return fileURL.String()
}

func removeCreatedFile(path string, createdInfo os.FileInfo) {
	currentInfo, err := os.Lstat(path)
	if err == nil && currentInfo.Mode().IsRegular() && os.SameFile(createdInfo, currentInfo) {
		_ = os.Remove(path)
	}
}

func allZero(value []byte) bool {
	var combined byte
	for _, item := range value {
		combined |= item
	}
	return combined == 0
}
