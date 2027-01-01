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
	"strconv"
	"sync"
)

const (
	databaseKeySize      = 32
	currentSchemaVersion = 16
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
	db           *sql.DB
	mu           sync.Mutex
	closed       bool
	transactions map[*sql.Tx]struct{}
}

var migrationLock = make(chan struct{}, 1)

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

	store, err := openDatabase(ctx, absolute, key, true)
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
	return openDatabase(ctx, absolute, key, false)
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
	connection, err := store.db.Conn(ctx)
	if err != nil {
		return transactionError(ctx, err)
	}
	defer connection.Close()
	if err := configureSQLiteConnection(ctx, connection); err != nil {
		return transactionError(ctx, err)
	}
	tx, err := connection.BeginTx(ctx, nil)
	if err != nil {
		return transactionError(ctx, err)
	}
	if !store.registerTransaction(tx) {
		_ = tx.Rollback()
		return ErrStoreClosed
	}
	defer store.unregisterTransaction(tx)
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return transactionError(ctx, err)
	}
	return nil
}

// OwnsTransaction reports whether tx is the active transaction supplied by
// this Store's Transaction callback. It is intended for trusted internal
// validators that must bind a proof to its storage context.
func (store *Store) OwnsTransaction(tx *sql.Tx) bool {
	if store == nil || tx == nil {
		return false
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	_, exists := store.transactions[tx]
	return exists
}

func (store *Store) registerTransaction(tx *sql.Tx) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.closed || store.db == nil {
		return false
	}
	if store.transactions == nil {
		store.transactions = make(map[*sql.Tx]struct{})
	}
	store.transactions[tx] = struct{}{}
	return true
}

func (store *Store) unregisterTransaction(tx *sql.Tx) {
	store.mu.Lock()
	delete(store.transactions, tx)
	store.mu.Unlock()
}

func transactionError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return ErrTransaction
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

func openDatabase(ctx context.Context, path string, key []byte, allowUninitialized bool) (*Store, error) {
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
	connection, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, ErrInvalidDatabase
	}
	connectionConfigurationErr := configureSQLiteConnection(ctx, connection)
	connectionErr := connection.Close()
	if connectionConfigurationErr != nil || connectionErr != nil {
		_ = db.Close()
		return nil, ErrInvalidDatabase
	}
	if err := migrate(ctx, db, allowUninitialized); err != nil {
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

func migrate(ctx context.Context, db *sql.DB, allowUninitialized bool) error {
	select {
	case migrationLock <- struct{}{}:
		defer func() { <-migrationLock }()
	case <-ctx.Done():
		return ctx.Err()
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return ErrInvalidDatabase
	}
	if version < 0 || version > currentSchemaVersion {
		return ErrUnsupportedSchema
	}
	if version == 0 && !allowUninitialized {
		return ErrInvalidDatabase
	}
	for version < currentSchemaVersion {
		var statements []string
		var nextVersion int
		switch version {
		case 0:
			statements = schemaV1Migration
			nextVersion = 1
		case 1:
			statements = schemaV2Migration
			nextVersion = 2
		case 2:
			statements = schemaV3Migration
			nextVersion = 3
		case 3:
			statements = schemaV4Migration
			nextVersion = 4
		case 4:
			statements = schemaV5Migration
			nextVersion = 5
		case 5:
			statements = schemaV6Migration
			nextVersion = 6
		case 6:
			statements = schemaV7Migration
			nextVersion = 7
		case 7:
			statements = schemaV8Migration
			nextVersion = 8
		case 8:
			statements = schemaV9Migration
			nextVersion = 9
		case 9:
			statements = schemaV10Migration
			nextVersion = 10
		case 10:
			statements = schemaV11Migration
			nextVersion = 11
		case 11:
			statements = schemaV12Migration
			nextVersion = 12
		case 12:
			statements = schemaV13Migration
			nextVersion = 13
		case 13:
			statements = schemaV14Migration
			nextVersion = 14
		case 14:
			statements = schemaV15Migration
			nextVersion = 15
		case 15:
			statements = schemaV16Migration
			nextVersion = 16
		default:
			return ErrUnsupportedSchema
		}
		if err := applyMigration(ctx, db, statements, nextVersion); err != nil {
			return err
		}
		version = nextVersion
	}
	return nil
}

var schemaV1Migration = []string{
	`CREATE TABLE storage_metadata (id INTEGER PRIMARY KEY CHECK (id = 1))`,
	`INSERT INTO storage_metadata (id) VALUES (1)`,
}

var schemaV2Migration = []string{
	`CREATE TABLE categories (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		name TEXT NOT NULL CHECK (typeof(name) = 'text' AND length(trim(name)) > 0 AND name = trim(name)),
		is_active INTEGER NOT NULL DEFAULT 1 CHECK (typeof(is_active) = 'integer' AND is_active IN (0, 1)),
		version INTEGER NOT NULL DEFAULT 1 CHECK (typeof(version) = 'integer' AND version > 0)
	)`,
	`CREATE UNIQUE INDEX categories_active_name_unique ON categories(name COLLATE NOCASE) WHERE is_active = 1`,
	`CREATE TRIGGER categories_id_immutable BEFORE UPDATE OF id ON categories
		WHEN NEW.id <> OLD.id BEGIN SELECT RAISE(ABORT, 'category id is immutable'); END`,
	`CREATE TRIGGER categories_no_delete BEFORE DELETE ON categories
		BEGIN SELECT RAISE(ABORT, 'categories are archived, not deleted'); END`,
	`CREATE TABLE products (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		name TEXT NOT NULL CHECK (typeof(name) = 'text' AND length(trim(name)) > 0 AND name = trim(name)),
		category_id TEXT NOT NULL REFERENCES categories(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		base_price_minor INTEGER NOT NULL CHECK (typeof(base_price_minor) = 'integer' AND base_price_minor >= 0),
		currency_code TEXT NOT NULL CHECK (typeof(currency_code) = 'text' AND length(currency_code) = 3 AND currency_code GLOB '[A-Z][A-Z][A-Z]'),
		currency_scale INTEGER NOT NULL CHECK (typeof(currency_scale) = 'integer' AND currency_scale BETWEEN 0 AND 18),
		is_active INTEGER NOT NULL DEFAULT 1 CHECK (typeof(is_active) = 'integer' AND is_active IN (0, 1)),
		version INTEGER NOT NULL DEFAULT 1 CHECK (typeof(version) = 'integer' AND version > 0)
	)`,
	`CREATE INDEX products_category_id ON products(category_id)`,
	`CREATE UNIQUE INDEX products_active_category_name_unique ON products(category_id, name COLLATE NOCASE) WHERE is_active = 1`,
	`CREATE TRIGGER products_id_immutable BEFORE UPDATE OF id ON products
		WHEN NEW.id <> OLD.id BEGIN SELECT RAISE(ABORT, 'product id is immutable'); END`,
	`CREATE TRIGGER products_no_delete BEFORE DELETE ON products
		BEGIN SELECT RAISE(ABORT, 'products are archived, not deleted'); END`,
	`CREATE TABLE audit_records (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		actor_id TEXT NOT NULL CHECK (typeof(actor_id) = 'text' AND length(actor_id) = 32 AND actor_id NOT GLOB '*[^0-9a-f]*'),
		action TEXT NOT NULL CHECK (length(trim(action)) > 0),
		entity_type TEXT NOT NULL CHECK (length(trim(entity_type)) > 0),
		entity_id TEXT NOT NULL CHECK (typeof(entity_id) = 'text' AND length(entity_id) = 32 AND entity_id NOT GLOB '*[^0-9a-f]*'),
		occurred_at TEXT NOT NULL CHECK (length(trim(occurred_at)) > 0),
		details_json TEXT NOT NULL CHECK (length(details_json) > 0)
	)`,
	`CREATE TRIGGER audit_records_no_update BEFORE UPDATE ON audit_records
		BEGIN SELECT RAISE(ABORT, 'audit records are immutable'); END`,
	`CREATE TRIGGER audit_records_no_delete BEFORE DELETE ON audit_records
		BEGIN SELECT RAISE(ABORT, 'audit records are immutable'); END`,
	`CREATE TABLE outbox_events (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		event_type TEXT NOT NULL CHECK (length(trim(event_type)) > 0),
		aggregate_type TEXT NOT NULL CHECK (length(trim(aggregate_type)) > 0),
		aggregate_id TEXT NOT NULL CHECK (typeof(aggregate_id) = 'text' AND length(aggregate_id) = 32 AND aggregate_id NOT GLOB '*[^0-9a-f]*'),
		aggregate_version INTEGER NOT NULL CHECK (typeof(aggregate_version) = 'integer' AND aggregate_version > 0),
		occurred_at TEXT NOT NULL CHECK (length(trim(occurred_at)) > 0),
		payload_json TEXT NOT NULL CHECK (length(payload_json) > 0),
		published_at TEXT CHECK (published_at IS NULL OR length(trim(published_at)) > 0)
	)`,
	`CREATE INDEX outbox_events_unpublished ON outbox_events(occurred_at, id) WHERE published_at IS NULL`,
	`CREATE TRIGGER outbox_event_payload_immutable BEFORE UPDATE OF id, event_type, aggregate_type, aggregate_id, aggregate_version, occurred_at, payload_json ON outbox_events
		BEGIN SELECT RAISE(ABORT, 'outbox event payload is immutable'); END`,
	`CREATE TRIGGER outbox_events_no_delete BEFORE DELETE ON outbox_events
		BEGIN SELECT RAISE(ABORT, 'outbox events are durable'); END`,
	`CREATE TABLE idempotency_records (
		scope TEXT NOT NULL CHECK (length(trim(scope)) > 0),
		idempotency_key TEXT NOT NULL CHECK (length(trim(idempotency_key)) > 0),
		request_hash BLOB NOT NULL CHECK (typeof(request_hash) = 'blob' AND length(request_hash) = 32),
		response_json TEXT NOT NULL CHECK (length(response_json) > 0),
		created_at TEXT NOT NULL CHECK (length(trim(created_at)) > 0),
		PRIMARY KEY (scope, idempotency_key)
	)`,
}

var schemaV3Migration = []string{
	`CREATE TABLE roles (
		role_id TEXT NOT NULL PRIMARY KEY CHECK (typeof(role_id) = 'text' AND length(role_id) = 32 AND role_id NOT GLOB '*[^0-9a-f]*'),
		name TEXT NOT NULL CHECK (typeof(name) = 'text' AND length(trim(name)) > 0 AND name = trim(name)),
		is_enabled INTEGER NOT NULL DEFAULT 1 CHECK (typeof(is_enabled) = 'integer' AND is_enabled IN (0, 1))
	)`,
	`CREATE UNIQUE INDEX roles_name_unique ON roles(name COLLATE NOCASE)`,
	`CREATE TRIGGER roles_id_immutable BEFORE UPDATE OF role_id ON roles
		WHEN NEW.role_id <> OLD.role_id BEGIN SELECT RAISE(ABORT, 'role id is immutable'); END`,
	`CREATE TRIGGER roles_no_delete BEFORE DELETE ON roles
		BEGIN SELECT RAISE(ABORT, 'roles are disabled, not deleted'); END`,
	`CREATE TABLE actors (
		actor_id TEXT NOT NULL PRIMARY KEY CHECK (typeof(actor_id) = 'text' AND length(actor_id) = 32 AND actor_id NOT GLOB '*[^0-9a-f]*'),
		role_id TEXT NOT NULL REFERENCES roles(role_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		is_enabled INTEGER NOT NULL DEFAULT 1 CHECK (typeof(is_enabled) = 'integer' AND is_enabled IN (0, 1))
	)`,
	`CREATE INDEX actors_role_id ON actors(role_id)`,
	`CREATE TRIGGER actors_id_immutable BEFORE UPDATE OF actor_id ON actors
		WHEN NEW.actor_id <> OLD.actor_id BEGIN SELECT RAISE(ABORT, 'actor id is immutable'); END`,
	`CREATE TRIGGER actors_no_delete BEFORE DELETE ON actors
		BEGIN SELECT RAISE(ABORT, 'actors are disabled, not deleted'); END`,
	`CREATE TABLE role_permission_grants (
		role_id TEXT NOT NULL REFERENCES roles(role_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		permission_id TEXT NOT NULL CHECK (typeof(permission_id) = 'text' AND length(trim(permission_id)) > 0),
		PRIMARY KEY (role_id, permission_id)
	)`,
	`CREATE INDEX role_permission_grants_permission ON role_permission_grants(permission_id)`,
	`CREATE TABLE actor_permission_overrides (
		actor_id TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		permission_id TEXT NOT NULL CHECK (typeof(permission_id) = 'text' AND length(trim(permission_id)) > 0),
		effect TEXT NOT NULL CHECK (typeof(effect) = 'text' AND effect IN ('allow', 'deny')),
		PRIMARY KEY (actor_id, permission_id)
	)`,
}

var schemaV4Migration = []string{
	`CREATE TABLE actor_password_credentials (
		credential_id TEXT NOT NULL PRIMARY KEY CHECK (typeof(credential_id) = 'text' AND length(credential_id) = 32 AND credential_id NOT GLOB '*[^0-9a-f]*'),
		actor_id TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		method TEXT NOT NULL CHECK (typeof(method) = 'text' AND length(trim(method)) > 0 AND method = trim(method)),
		method_version INTEGER NOT NULL CHECK (typeof(method_version) = 'integer' AND method_version BETWEEN 1 AND 65535),
		verifier_format_version INTEGER NOT NULL CHECK (typeof(verifier_format_version) = 'integer' AND verifier_format_version BETWEEN 1 AND 65535),
		algorithm TEXT NOT NULL CHECK (typeof(algorithm) = 'text' AND length(trim(algorithm)) > 0 AND algorithm = trim(algorithm)),
		algorithm_version INTEGER NOT NULL CHECK (typeof(algorithm_version) = 'integer' AND algorithm_version BETWEEN 1 AND 255),
		profile_id TEXT NOT NULL CHECK (typeof(profile_id) = 'text' AND length(trim(profile_id)) BETWEEN 1 AND 64 AND profile_id = trim(profile_id)),
		salt BLOB NOT NULL CHECK (typeof(salt) = 'blob' AND length(salt) BETWEEN 8 AND 64),
		verifier BLOB NOT NULL CHECK (typeof(verifier) = 'blob' AND length(verifier) BETWEEN 16 AND 64),
		time_cost INTEGER NOT NULL CHECK (typeof(time_cost) = 'integer' AND time_cost BETWEEN 1 AND 16),
		memory_kib INTEGER NOT NULL CHECK (typeof(memory_kib) = 'integer' AND memory_kib BETWEEN 8192 AND 262144),
		parallelism INTEGER NOT NULL CHECK (typeof(parallelism) = 'integer' AND parallelism BETWEEN 1 AND 8),
		state TEXT NOT NULL CHECK (typeof(state) = 'text' AND state IN ('enabled', 'disabled', 'revoked')),
		generation INTEGER NOT NULL CHECK (typeof(generation) = 'integer' AND generation > 0),
		created_at TEXT NOT NULL CHECK (typeof(created_at) = 'text' AND length(trim(created_at)) > 0),
		disabled_at TEXT CHECK (disabled_at IS NULL OR (typeof(disabled_at) = 'text' AND length(trim(disabled_at)) > 0)),
		revoked_at TEXT CHECK (revoked_at IS NULL OR (typeof(revoked_at) = 'text' AND length(trim(revoked_at)) > 0)),
		CHECK ((state = 'enabled' AND disabled_at IS NULL AND revoked_at IS NULL) OR (state = 'disabled' AND disabled_at IS NOT NULL AND revoked_at IS NULL) OR (state = 'revoked' AND disabled_at IS NULL AND revoked_at IS NOT NULL))
	)`,
	`CREATE UNIQUE INDEX actor_password_credentials_actor_method_unique ON actor_password_credentials(actor_id, method) WHERE state = 'enabled'`,
	`CREATE UNIQUE INDEX actor_password_credentials_salt_unique ON actor_password_credentials(salt)`,
	`CREATE INDEX actor_password_credentials_actor_lookup ON actor_password_credentials(actor_id, state)`,
	`CREATE TRIGGER actor_password_credentials_identity_immutable BEFORE UPDATE OF credential_id, actor_id, method ON actor_password_credentials
		WHEN NEW.credential_id <> OLD.credential_id OR NEW.actor_id <> OLD.actor_id OR NEW.method <> OLD.method BEGIN SELECT RAISE(ABORT, 'credential identity is immutable'); END`,
	`CREATE TRIGGER actor_password_credentials_no_delete BEFORE DELETE ON actor_password_credentials
		BEGIN SELECT RAISE(ABORT, 'credentials are disabled or revoked, not deleted'); END`,
	`CREATE TRIGGER actor_password_credentials_revocation_terminal BEFORE UPDATE OF state ON actor_password_credentials
		WHEN OLD.state = 'revoked' AND NEW.state <> 'revoked' BEGIN SELECT RAISE(ABORT, 'revoked credentials cannot be re-enabled'); END`,
	`CREATE TRIGGER actor_password_credentials_generation_monotonic BEFORE UPDATE ON actor_password_credentials
		WHEN NEW.generation <= OLD.generation BEGIN SELECT RAISE(ABORT, 'credential generation must increase'); END`,
}

var schemaV5Migration = []string{
	`CREATE TABLE installation_tls_authorities (
		installation_id TEXT NOT NULL PRIMARY KEY CHECK (typeof(installation_id) = 'text' AND length(installation_id) = 32 AND installation_id NOT GLOB '*[^0-9a-f]*'),
		format_version INTEGER NOT NULL CHECK (typeof(format_version) = 'integer' AND format_version = 1),
		ca_certificate_der BLOB NOT NULL CHECK (typeof(ca_certificate_der) = 'blob' AND length(ca_certificate_der) BETWEEN 1 AND 8192),
		ca_private_key_der BLOB NOT NULL CHECK (typeof(ca_private_key_der) = 'blob' AND length(ca_private_key_der) BETWEEN 1 AND 4096),
		server_certificate_der BLOB NOT NULL CHECK (typeof(server_certificate_der) = 'blob' AND length(server_certificate_der) BETWEEN 1 AND 8192),
		server_private_key_der BLOB NOT NULL CHECK (typeof(server_private_key_der) = 'blob' AND length(server_private_key_der) BETWEEN 1 AND 4096)
	)`,
	`CREATE TRIGGER installation_tls_authorities_identity_immutable BEFORE UPDATE OF installation_id, format_version ON installation_tls_authorities
		WHEN NEW.installation_id <> OLD.installation_id OR NEW.format_version <> OLD.format_version BEGIN SELECT RAISE(ABORT, 'TLS identity binding is immutable'); END`,
	`CREATE TRIGGER installation_tls_authorities_ca_immutable BEFORE UPDATE OF ca_certificate_der, ca_private_key_der ON installation_tls_authorities
		WHEN NEW.ca_certificate_der <> OLD.ca_certificate_der OR NEW.ca_private_key_der <> OLD.ca_private_key_der BEGIN SELECT RAISE(ABORT, 'TLS authority material is immutable'); END`,
	`CREATE TRIGGER installation_tls_authorities_no_delete BEFORE DELETE ON installation_tls_authorities
		BEGIN SELECT RAISE(ABORT, 'TLS authority history is retained'); END`,
}

var schemaV6Migration = []string{
	`CREATE UNIQUE INDEX actor_password_credentials_owner_binding_identity ON actor_password_credentials(credential_id, actor_id)`,
	`CREATE TABLE installation_owner_bindings (
		binding_id INTEGER NOT NULL PRIMARY KEY CHECK (typeof(binding_id) = 'integer' AND binding_id = 1),
		installation_id TEXT NOT NULL CHECK (typeof(installation_id) = 'text' AND length(installation_id) = 32 AND installation_id NOT GLOB '*[^0-9a-f]*'),
		actor_id TEXT NOT NULL UNIQUE REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		enrollment_method TEXT NOT NULL CHECK (typeof(enrollment_method) = 'text' AND enrollment_method = 'password'),
		enrollment_origin TEXT NOT NULL CHECK (typeof(enrollment_origin) = 'text' AND enrollment_origin = 'attended_local_setup'),
		enrollment_credential_id TEXT NOT NULL CHECK (typeof(enrollment_credential_id) = 'text' AND length(enrollment_credential_id) = 32 AND enrollment_credential_id NOT GLOB '*[^0-9a-f]*'),
		enrollment_credential_generation INTEGER NOT NULL CHECK (typeof(enrollment_credential_generation) = 'integer' AND enrollment_credential_generation > 0),
		enrolled_at TEXT NOT NULL CHECK (typeof(enrolled_at) = 'text' AND length(trim(enrolled_at)) > 0),
		FOREIGN KEY (enrollment_credential_id, actor_id) REFERENCES actor_password_credentials(credential_id, actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT
	)`,
	`CREATE TRIGGER installation_owner_bindings_no_update BEFORE UPDATE ON installation_owner_bindings
		BEGIN SELECT RAISE(ABORT, 'installation owner binding is immutable'); END`,
	`CREATE TRIGGER installation_owner_bindings_no_delete BEFORE DELETE ON installation_owner_bindings
		BEGIN SELECT RAISE(ABORT, 'installation owner binding is retained'); END`,
}

// schemaV7Migration adds an intentionally draft-only ordering foundation.
// Confirmation, table/modality assignment, variants, modifiers, and inventory
// reservation stay out until their dependent Phase 2 contracts are present.
var schemaV7Migration = []string{
	`CREATE TABLE order_accounts (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		status TEXT NOT NULL CHECK (typeof(status) = 'text' AND status = 'open'),
		version INTEGER NOT NULL CHECK (typeof(version) = 'integer' AND version > 0),
		currency_code TEXT NOT NULL CHECK (typeof(currency_code) = 'text' AND length(currency_code) = 3 AND currency_code GLOB '[A-Z][A-Z][A-Z]'),
		currency_scale INTEGER NOT NULL CHECK (typeof(currency_scale) = 'integer' AND currency_scale BETWEEN 0 AND 18),
		opened_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT CHECK (typeof(opened_by) = 'text' AND length(opened_by) = 32 AND opened_by NOT GLOB '*[^0-9a-f]*'),
		opened_at TEXT NOT NULL CHECK (length(trim(opened_at)) > 0)
	)`,
	`CREATE INDEX order_accounts_status_opened ON order_accounts(status, opened_at, id)`,
	`CREATE TRIGGER order_accounts_id_immutable BEFORE UPDATE OF id ON order_accounts
		WHEN NEW.id <> OLD.id BEGIN SELECT RAISE(ABORT, 'account id is immutable'); END`,
	`CREATE TRIGGER order_accounts_no_delete BEFORE DELETE ON order_accounts
		BEGIN SELECT RAISE(ABORT, 'account history is retained'); END`,
	`CREATE TABLE order_draft_lines (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		account_id TEXT NOT NULL REFERENCES order_accounts(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		product_id TEXT NOT NULL REFERENCES products(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		product_version INTEGER NOT NULL CHECK (typeof(product_version) = 'integer' AND product_version > 0),
		product_name_snapshot TEXT NOT NULL CHECK (typeof(product_name_snapshot) = 'text' AND length(trim(product_name_snapshot)) > 0),
		quantity INTEGER NOT NULL CHECK (typeof(quantity) = 'integer' AND quantity > 0),
		unit_price_minor INTEGER NOT NULL CHECK (typeof(unit_price_minor) = 'integer' AND unit_price_minor >= 0),
		currency_code TEXT NOT NULL CHECK (typeof(currency_code) = 'text' AND length(currency_code) = 3 AND currency_code GLOB '[A-Z][A-Z][A-Z]'),
		currency_scale INTEGER NOT NULL CHECK (typeof(currency_scale) = 'integer' AND currency_scale BETWEEN 0 AND 18),
		line_total_minor INTEGER NOT NULL CHECK (typeof(line_total_minor) = 'integer' AND line_total_minor >= 0),
		version INTEGER NOT NULL CHECK (typeof(version) = 'integer' AND version > 0),
		created_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT CHECK (typeof(created_by) = 'text' AND length(created_by) = 32 AND created_by NOT GLOB '*[^0-9a-f]*'),
		updated_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT CHECK (typeof(updated_by) = 'text' AND length(updated_by) = 32 AND updated_by NOT GLOB '*[^0-9a-f]*'),
		created_at TEXT NOT NULL CHECK (length(trim(created_at)) > 0),
		updated_at TEXT NOT NULL CHECK (length(trim(updated_at)) > 0)
	)`,
	`CREATE INDEX order_draft_lines_account ON order_draft_lines(account_id, created_at, id)`,
	`CREATE TRIGGER order_draft_lines_id_immutable BEFORE UPDATE OF id ON order_draft_lines
		WHEN NEW.id <> OLD.id BEGIN SELECT RAISE(ABORT, 'draft line id is immutable'); END`,
	`CREATE TRIGGER order_draft_lines_no_delete BEFORE DELETE ON order_draft_lines
		BEGIN SELECT RAISE(ABORT, 'draft line history is retained'); END`,
}

// schemaV8Migration adds a bounded CAT-03 choice model and snapshots selected
// option labels/price adjustments on draft lines. Confirmation remains closed.
var schemaV8Migration = []string{
	`CREATE TABLE product_choice_groups (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		product_id TEXT NOT NULL REFERENCES products(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		name TEXT NOT NULL CHECK (typeof(name) = 'text' AND length(trim(name)) > 0 AND name = trim(name)),
		min_selections INTEGER NOT NULL CHECK (typeof(min_selections) = 'integer' AND min_selections BETWEEN 0 AND 32),
		max_selections INTEGER NOT NULL CHECK (typeof(max_selections) = 'integer' AND max_selections BETWEEN 1 AND 32 AND max_selections >= min_selections),
		is_active INTEGER NOT NULL CHECK (typeof(is_active) = 'integer' AND is_active IN (0,1)),
		version INTEGER NOT NULL CHECK (typeof(version) = 'integer' AND version > 0)
	)`,
	`CREATE UNIQUE INDEX product_choice_groups_active_name ON product_choice_groups(product_id, name COLLATE NOCASE) WHERE is_active = 1`,
	`CREATE INDEX product_choice_groups_product ON product_choice_groups(product_id, is_active, id)`,
	`CREATE TRIGGER product_choice_groups_id_immutable BEFORE UPDATE OF id,product_id ON product_choice_groups
		WHEN NEW.id <> OLD.id OR NEW.product_id <> OLD.product_id BEGIN SELECT RAISE(ABORT, 'choice group identity is immutable'); END`,
	`CREATE TRIGGER product_choice_groups_no_delete BEFORE DELETE ON product_choice_groups
		BEGIN SELECT RAISE(ABORT, 'choice group history is retained'); END`,
	`CREATE TABLE product_choice_options (
		id TEXT NOT NULL PRIMARY KEY CHECK (typeof(id) = 'text' AND length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
		group_id TEXT NOT NULL REFERENCES product_choice_groups(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		name TEXT NOT NULL CHECK (typeof(name) = 'text' AND length(trim(name)) > 0 AND name = trim(name)),
		price_delta_minor INTEGER NOT NULL CHECK (typeof(price_delta_minor) = 'integer'),
		is_active INTEGER NOT NULL CHECK (typeof(is_active) = 'integer' AND is_active IN (0,1)),
		is_default INTEGER NOT NULL CHECK (typeof(is_default) = 'integer' AND is_default IN (0,1)),
		version INTEGER NOT NULL CHECK (typeof(version) = 'integer' AND version > 0)
	)`,
	`CREATE UNIQUE INDEX product_choice_options_active_name ON product_choice_options(group_id, name COLLATE NOCASE) WHERE is_active = 1`,
	`CREATE INDEX product_choice_options_group ON product_choice_options(group_id, is_active, id)`,
	`CREATE TRIGGER product_choice_options_id_immutable BEFORE UPDATE OF id,group_id ON product_choice_options
		WHEN NEW.id <> OLD.id OR NEW.group_id <> OLD.group_id BEGIN SELECT RAISE(ABORT, 'choice option identity is immutable'); END`,
	`CREATE TRIGGER product_choice_options_no_delete BEFORE DELETE ON product_choice_options
		BEGIN SELECT RAISE(ABORT, 'choice option history is retained'); END`,
	`ALTER TABLE order_draft_lines ADD COLUMN applied_options_json TEXT NOT NULL DEFAULT '[]' CHECK (typeof(applied_options_json) = 'text')`,
}

// schemaV9Migration adds explicit optional inventory tracking and a retained
// confirmation snapshot. Reservations reduce availability but do not decrement
// physical stock; delivery and payment remain outside this slice.
var schemaV9Migration = []string{
	`CREATE TABLE product_inventory_state (
		product_id TEXT NOT NULL PRIMARY KEY REFERENCES products(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		is_tracked INTEGER NOT NULL CHECK (typeof(is_tracked) = 'integer' AND is_tracked IN (0,1)),
		on_hand_units INTEGER NOT NULL CHECK (typeof(on_hand_units) = 'integer' AND on_hand_units >= 0),
		reserved_units INTEGER NOT NULL CHECK (typeof(reserved_units) = 'integer' AND reserved_units >= 0 AND reserved_units <= on_hand_units),
		version INTEGER NOT NULL CHECK (typeof(version) = 'integer' AND version > 0),
		updated_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		updated_at TEXT NOT NULL CHECK (length(trim(updated_at)) > 0)
	)`,
	`CREATE TABLE order_confirmations (
		account_id TEXT NOT NULL PRIMARY KEY REFERENCES order_accounts(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		confirmed_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		confirmed_at TEXT NOT NULL CHECK (length(trim(confirmed_at)) > 0),
		account_version INTEGER NOT NULL CHECK (typeof(account_version) = 'integer' AND account_version > 0),
		total_minor INTEGER NOT NULL CHECK (typeof(total_minor) = 'integer' AND total_minor >= 0),
		currency_code TEXT NOT NULL CHECK (length(currency_code) = 3),
		currency_scale INTEGER NOT NULL CHECK (typeof(currency_scale) = 'integer' AND currency_scale BETWEEN 0 AND 18)
	)`,
	`CREATE TRIGGER order_confirmations_no_update BEFORE UPDATE ON order_confirmations
		BEGIN SELECT RAISE(ABORT, 'order confirmation is retained'); END`,
	`CREATE TRIGGER order_confirmations_no_delete BEFORE DELETE ON order_confirmations
		BEGIN SELECT RAISE(ABORT, 'order confirmation is retained'); END`,
	`CREATE TABLE order_confirmation_lines (
		confirmation_account_id TEXT NOT NULL REFERENCES order_confirmations(account_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		line_id TEXT NOT NULL REFERENCES order_draft_lines(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		product_id TEXT NOT NULL REFERENCES products(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		product_name_snapshot TEXT NOT NULL,
		quantity INTEGER NOT NULL CHECK (typeof(quantity) = 'integer' AND quantity > 0),
		unit_price_minor INTEGER NOT NULL CHECK (typeof(unit_price_minor) = 'integer' AND unit_price_minor >= 0),
		line_total_minor INTEGER NOT NULL CHECK (typeof(line_total_minor) = 'integer' AND line_total_minor >= 0),
		currency_code TEXT NOT NULL CHECK (length(currency_code) = 3),
		currency_scale INTEGER NOT NULL CHECK (typeof(currency_scale) = 'integer' AND currency_scale BETWEEN 0 AND 18),
		applied_options_json TEXT NOT NULL CHECK (typeof(applied_options_json) = 'text'),
		PRIMARY KEY (confirmation_account_id,line_id)
	)`,
	`CREATE TRIGGER order_confirmation_lines_no_update BEFORE UPDATE ON order_confirmation_lines
		BEGIN SELECT RAISE(ABORT, 'confirmed order line is retained'); END`,
	`CREATE TRIGGER order_confirmation_lines_no_delete BEFORE DELETE ON order_confirmation_lines
		BEGIN SELECT RAISE(ABORT, 'confirmed order line is retained'); END`,
	`CREATE TABLE inventory_reservations (
		confirmation_account_id TEXT NOT NULL REFERENCES order_confirmations(account_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		line_id TEXT NOT NULL,
		product_id TEXT NOT NULL REFERENCES product_inventory_state(product_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		quantity INTEGER NOT NULL CHECK (typeof(quantity) = 'integer' AND quantity > 0),
		created_at TEXT NOT NULL CHECK (length(trim(created_at)) > 0),
		PRIMARY KEY (confirmation_account_id,line_id),
		FOREIGN KEY (confirmation_account_id,line_id) REFERENCES order_confirmation_lines(confirmation_account_id,line_id) ON UPDATE RESTRICT ON DELETE RESTRICT
	)`,
	`CREATE TRIGGER inventory_reservations_no_update BEFORE UPDATE ON inventory_reservations
		BEGIN SELECT RAISE(ABORT, 'inventory reservation is retained'); END`,
	`CREATE TRIGGER inventory_reservations_no_delete BEFORE DELETE ON inventory_reservations
		BEGIN SELECT RAISE(ABORT, 'inventory reservation is retained'); END`,
	`CREATE INDEX inventory_reservations_product ON inventory_reservations(product_id,confirmation_account_id)`,
}

// schemaV10Migration adds an explicit account modality and preserves the
// modality selected at confirmation. Legacy rows remain unassigned until an
// open account receives an explicit server-side transition.
var schemaV10Migration = []string{
	`ALTER TABLE order_accounts ADD COLUMN modality_code TEXT NOT NULL DEFAULT 'unassigned' CHECK (modality_code IN ('unassigned','dine_in','takeaway','counter','delivery','preorder'))`,
	`ALTER TABLE order_confirmations ADD COLUMN modality_code TEXT NOT NULL DEFAULT 'unassigned' CHECK (modality_code IN ('unassigned','dine_in','takeaway','counter','delivery','preorder'))`,
}

// schemaV11Migration adds an independent, versioned table aggregate and the
// current assignment pointer. Historical account/event rows are left intact.
var schemaV11Migration = []string{
	`CREATE TABLE dining_tables (
		id TEXT NOT NULL PRIMARY KEY CHECK(length(id)=32),
		display_name TEXT NOT NULL CHECK(length(trim(display_name)) BETWEEN 1 AND 80),
		status TEXT NOT NULL CHECK(status IN ('active','archived')),
		version INTEGER NOT NULL CHECK(version > 0),
		created_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE UNIQUE INDEX dining_tables_active_name ON dining_tables(display_name COLLATE NOCASE) WHERE status='active'`,
	`CREATE TRIGGER dining_tables_id_immutable BEFORE UPDATE OF id ON dining_tables BEGIN SELECT RAISE(ABORT,'table id is immutable'); END`,
	`CREATE TRIGGER dining_tables_no_delete BEFORE DELETE ON dining_tables BEGIN SELECT RAISE(ABORT,'table history is retained'); END`,
	`ALTER TABLE order_accounts ADD COLUMN table_id TEXT REFERENCES dining_tables(id) ON UPDATE RESTRICT ON DELETE RESTRICT`,
	`CREATE INDEX order_accounts_table_status ON order_accounts(table_id,status,id)`,
}

// schemaV12Migration retains account joins without rewriting immutable v11
// account rows. A joined source remains readable as history but is excluded
// from active account listings and can no longer accept draft mutations.
var schemaV12Migration = []string{
	`CREATE TABLE order_account_closures (
		source_account_id TEXT NOT NULL PRIMARY KEY REFERENCES order_accounts(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		destination_account_id TEXT NOT NULL REFERENCES order_accounts(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		closed_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		closed_at TEXT NOT NULL CHECK(typeof(closed_at)='text' AND length(closed_at)>0),
		CHECK(source_account_id <> destination_account_id)
	)`,
	`CREATE INDEX order_account_closures_destination ON order_account_closures(destination_account_id)`,
}

// schemaV13Migration records the immutable preparation intent created by the
// first account confirmation. Station assignment and preparation state changes
// remain separate, versioned slices; these rows are only the exact line
// snapshots that a future station workflow may consume.
var schemaV13Migration = []string{
	`CREATE TABLE order_preparation_rounds (
		id TEXT NOT NULL PRIMARY KEY CHECK(typeof(id)='text' AND length(id)=32 AND id NOT GLOB '*[^0-9a-f]*'),
		account_id TEXT NOT NULL REFERENCES order_accounts(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		confirmation_account_id TEXT NOT NULL UNIQUE REFERENCES order_confirmations(account_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		round_number INTEGER NOT NULL CHECK(typeof(round_number)='integer' AND round_number > 0),
		confirmation_version INTEGER NOT NULL CHECK(typeof(confirmation_version)='integer' AND confirmation_version > 0),
		modality_code TEXT NOT NULL CHECK(modality_code IN ('dine_in','takeaway','counter','delivery','preorder')),
		table_id TEXT REFERENCES dining_tables(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		created_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		created_at TEXT NOT NULL CHECK(typeof(created_at)='text' AND length(created_at)>0),
		UNIQUE(account_id,round_number)
	)`,
	`CREATE INDEX order_preparation_rounds_account ON order_preparation_rounds(account_id,round_number)`,
	`CREATE TRIGGER order_preparation_rounds_no_update BEFORE UPDATE ON order_preparation_rounds BEGIN SELECT RAISE(ABORT,'preparation round history is immutable'); END`,
	`CREATE TRIGGER order_preparation_rounds_no_delete BEFORE DELETE ON order_preparation_rounds BEGIN SELECT RAISE(ABORT,'preparation round history is retained'); END`,
	`CREATE TABLE order_preparation_line_snapshots (
		line_id TEXT NOT NULL PRIMARY KEY REFERENCES order_draft_lines(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		round_id TEXT NOT NULL REFERENCES order_preparation_rounds(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		product_id TEXT NOT NULL REFERENCES products(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		product_version INTEGER NOT NULL CHECK(typeof(product_version)='integer' AND product_version > 0),
		product_name_snapshot TEXT NOT NULL CHECK(typeof(product_name_snapshot)='text' AND length(trim(product_name_snapshot))>0),
		quantity INTEGER NOT NULL CHECK(typeof(quantity)='integer' AND quantity > 0),
		unit_price_minor INTEGER NOT NULL CHECK(typeof(unit_price_minor)='integer' AND unit_price_minor >= 0),
		line_total_minor INTEGER NOT NULL CHECK(typeof(line_total_minor)='integer' AND line_total_minor >= 0),
		currency_code TEXT NOT NULL CHECK(typeof(currency_code)='text' AND length(currency_code)=3 AND currency_code GLOB '[A-Z][A-Z][A-Z]'),
		currency_scale INTEGER NOT NULL CHECK(typeof(currency_scale)='integer' AND currency_scale BETWEEN 0 AND 18),
		applied_options_json TEXT NOT NULL CHECK(typeof(applied_options_json)='text'),
		created_at TEXT NOT NULL CHECK(typeof(created_at)='text' AND length(created_at)>0)
	)`,
	`CREATE INDEX order_preparation_line_snapshots_round ON order_preparation_line_snapshots(round_id,line_id)`,
	`CREATE TRIGGER order_preparation_line_snapshots_no_update BEFORE UPDATE ON order_preparation_line_snapshots BEGIN SELECT RAISE(ABORT,'preparation line snapshots are immutable'); END`,
	`CREATE TRIGGER order_preparation_line_snapshots_no_delete BEFORE DELETE ON order_preparation_line_snapshots BEGIN SELECT RAISE(ABORT,'preparation line snapshots are retained'); END`,
}

func applyMigration(ctx context.Context, db *sql.DB, statements []string, nextVersion int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return ErrMigration
	}
	defer tx.Rollback()
	if nextVersion > 1 {
		if _, err := tx.ExecContext(ctx, `UPDATE storage_metadata SET id = 1 WHERE id = 1`); err != nil {
			return ErrMigration
		}
	}
	var currentVersion int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&currentVersion); err != nil {
		return ErrMigration
	}
	if currentVersion == nextVersion {
		if err := tx.Commit(); err != nil {
			return ErrMigration
		}
		return nil
	}
	if currentVersion != nextVersion-1 {
		return ErrMigration
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return ErrMigration
		}
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA user_version = `+strconv.Itoa(nextVersion)); err != nil {
		return ErrMigration
	}
	if err := tx.Commit(); err != nil {
		return ErrMigration
	}
	return nil
}

func configureSQLiteConnection(ctx context.Context, connection *sql.Conn) error {
	if _, err := connection.ExecContext(ctx, `PRAGMA foreign_keys = ON`); err != nil {
		return err
	}
	var enabled int
	if err := connection.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&enabled); err != nil || enabled != 1 {
		return errors.New("SQLite foreign-key enforcement is unavailable")
	}
	if _, err := connection.ExecContext(ctx, `PRAGMA recursive_triggers = ON`); err != nil {
		return err
	}
	if err := connection.QueryRowContext(ctx, `PRAGMA recursive_triggers`).Scan(&enabled); err != nil || enabled != 1 {
		return errors.New("SQLite recursive-trigger enforcement is unavailable")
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

// schemaV14Migration adds explicit, versioned preparation routing fixtures and
// mutable task state. No station or route is seeded by migration; therefore
// orders without configured routing create no preparation task.
var schemaV14Migration = []string{
	`CREATE TABLE preparation_stations (
		id TEXT NOT NULL PRIMARY KEY CHECK(typeof(id)='text' AND length(id)=32 AND id NOT GLOB '*[^0-9a-f]*'),
		station_code TEXT NOT NULL UNIQUE CHECK(typeof(station_code)='text' AND length(trim(station_code)) BETWEEN 1 AND 40),
		name TEXT NOT NULL CHECK(typeof(name)='text' AND length(trim(name)) BETWEEN 1 AND 80),
		status TEXT NOT NULL CHECK(status IN ('active','inactive')),
		version INTEGER NOT NULL CHECK(typeof(version)='integer' AND version > 0),
		created_at TEXT NOT NULL CHECK(typeof(created_at)='text' AND length(created_at)>0)
	)`,
	`CREATE TABLE product_preparation_routes (
		product_id TEXT NOT NULL REFERENCES products(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		station_id TEXT NOT NULL REFERENCES preparation_stations(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		step_code TEXT NOT NULL CHECK(typeof(step_code)='text' AND length(trim(step_code)) BETWEEN 1 AND 40),
		work_mode TEXT NOT NULL CHECK(work_mode IN ('shared','independent')),
		version INTEGER NOT NULL CHECK(typeof(version)='integer' AND version > 0),
		PRIMARY KEY(product_id,station_id,step_code)
	)`,
	`CREATE TABLE order_preparation_route_snapshots (
		line_id TEXT NOT NULL REFERENCES order_preparation_line_snapshots(line_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		round_id TEXT NOT NULL REFERENCES order_preparation_rounds(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		station_id TEXT NOT NULL REFERENCES preparation_stations(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		station_code TEXT NOT NULL CHECK(typeof(station_code)='text' AND length(trim(station_code)) BETWEEN 1 AND 40),
		step_code TEXT NOT NULL CHECK(typeof(step_code)='text' AND length(trim(step_code)) BETWEEN 1 AND 40),
		work_mode TEXT NOT NULL CHECK(work_mode IN ('shared','independent')),
		route_version INTEGER NOT NULL CHECK(typeof(route_version)='integer' AND route_version > 0),
		created_at TEXT NOT NULL CHECK(typeof(created_at)='text' AND length(created_at)>0),
		PRIMARY KEY(line_id,station_id,step_code)
	)`,
	`CREATE TABLE order_preparation_tasks (
		id TEXT NOT NULL PRIMARY KEY CHECK(typeof(id)='text' AND length(id)=32 AND id NOT GLOB '*[^0-9a-f]*'),
		line_id TEXT NOT NULL,
		station_id TEXT NOT NULL REFERENCES preparation_stations(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		station_code TEXT NOT NULL CHECK(typeof(station_code)='text' AND length(trim(station_code)) BETWEEN 1 AND 40),
		step_code TEXT NOT NULL CHECK(typeof(step_code)='text' AND length(trim(step_code)) BETWEEN 1 AND 40),
		work_mode TEXT NOT NULL CHECK(work_mode IN ('shared','independent')),
		state TEXT NOT NULL CHECK(state IN ('pending','in_progress','prepared')) DEFAULT 'pending',
		version INTEGER NOT NULL CHECK(typeof(version)='integer' AND version > 0),
		created_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		updated_by TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		created_at TEXT NOT NULL CHECK(typeof(created_at)='text' AND length(created_at)>0),
		updated_at TEXT NOT NULL CHECK(typeof(updated_at)='text' AND length(updated_at)>0),
		FOREIGN KEY(line_id,station_id,step_code) REFERENCES order_preparation_route_snapshots(line_id,station_id,step_code) ON UPDATE RESTRICT ON DELETE RESTRICT,
		UNIQUE(line_id,station_id,step_code)
	)`,
	`CREATE TABLE order_preparation_task_events (
		id TEXT NOT NULL PRIMARY KEY CHECK(typeof(id)='text' AND length(id)=32 AND id NOT GLOB '*[^0-9a-f]*'),
		task_id TEXT NOT NULL REFERENCES order_preparation_tasks(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		task_version INTEGER NOT NULL CHECK(typeof(task_version)='integer' AND task_version > 0),
		event_type TEXT NOT NULL CHECK(event_type IN ('orders.preparation.task_assigned','orders.preparation.task_started','orders.preparation.task_prepared')),
		station_id TEXT NOT NULL REFERENCES preparation_stations(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		actor_id TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		occurred_at TEXT NOT NULL CHECK(typeof(occurred_at)='text' AND length(occurred_at)>0),
		payload_json TEXT NOT NULL CHECK(typeof(payload_json)='text'),
		UNIQUE(task_id,task_version)
	)`,
	`CREATE TRIGGER order_preparation_route_snapshots_no_update BEFORE UPDATE ON order_preparation_route_snapshots BEGIN SELECT RAISE(ABORT,'preparation routing snapshots are immutable'); END`,
	`CREATE TRIGGER order_preparation_route_snapshots_no_delete BEFORE DELETE ON order_preparation_route_snapshots BEGIN SELECT RAISE(ABORT,'preparation routing snapshots are retained'); END`,
	`CREATE TRIGGER order_preparation_tasks_identity_immutable BEFORE UPDATE OF id,line_id,station_id,station_code,step_code,work_mode,created_by,created_at ON order_preparation_tasks BEGIN SELECT RAISE(ABORT,'preparation task identity is immutable'); END`,
	`CREATE TRIGGER order_preparation_tasks_no_delete BEFORE DELETE ON order_preparation_tasks BEGIN SELECT RAISE(ABORT,'preparation task history is retained'); END`,
	`CREATE TRIGGER order_preparation_task_events_no_update BEFORE UPDATE ON order_preparation_task_events BEGIN SELECT RAISE(ABORT,'preparation task history is immutable'); END`,
	`CREATE TRIGGER order_preparation_task_events_no_delete BEFORE DELETE ON order_preparation_task_events BEGIN SELECT RAISE(ABORT,'preparation task history is retained'); END`,
}

// schemaV15Migration protects strict preparation task transitions at the
// storage boundary. It is additive and does not rewrite existing task rows or
// event history.
var schemaV15Migration = []string{
	`CREATE TRIGGER order_preparation_tasks_transition_guard BEFORE UPDATE OF state ON order_preparation_tasks
	WHEN NOT (
		(OLD.state='pending' AND NEW.state='in_progress' AND NEW.version=OLD.version+1) OR
		(OLD.state='in_progress' AND NEW.state='prepared' AND NEW.version=OLD.version+1)
	)
	BEGIN SELECT RAISE(ABORT,'invalid preparation task transition'); END`,
}

// schemaV16Migration adds an explicit, default-deny station membership. It
// contains no seeded members and does not infer access from a role or route.
var schemaV16Migration = []string{
	`CREATE TABLE preparation_station_memberships (
		station_id TEXT NOT NULL REFERENCES preparation_stations(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		actor_id TEXT NOT NULL REFERENCES actors(actor_id) ON UPDATE RESTRICT ON DELETE RESTRICT,
		active INTEGER NOT NULL CHECK(active IN (0,1)),
		version INTEGER NOT NULL CHECK(typeof(version)='integer' AND version > 0),
		created_at TEXT NOT NULL CHECK(typeof(created_at)='text' AND length(created_at)>0),
		updated_at TEXT NOT NULL CHECK(typeof(updated_at)='text' AND length(updated_at)>0),
		PRIMARY KEY(station_id,actor_id)
	)`,
	`CREATE TRIGGER preparation_station_membership_identity_immutable BEFORE UPDATE OF station_id,actor_id,created_at ON preparation_station_memberships BEGIN SELECT RAISE(ABORT,'preparation station membership identity is immutable'); END`,
	`CREATE TRIGGER preparation_station_membership_version_guard BEFORE UPDATE ON preparation_station_memberships WHEN NEW.version != OLD.version+1 BEGIN SELECT RAISE(ABORT,'preparation station membership version must advance once'); END`,
	`CREATE TRIGGER preparation_station_membership_no_delete BEFORE DELETE ON preparation_station_memberships BEGIN SELECT RAISE(ABORT,'preparation station membership history is retained'); END`,
}
