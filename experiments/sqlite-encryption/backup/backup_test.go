package backup_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/experiments/sqlite-encryption/backup"
	"github.com/Leonisaurov/punto-de-venta/experiments/sqlite-encryption/keyenvelope"
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"
)

const backupSentinel = "PVD-SYNTHETIC-AUTHENTICATED-BACKUP-42f71c"

func TestAuthenticatedBackupRecoveryAndFreshInstallation(t *testing.T) {
	root := t.TempDir()
	keys, backupDir := createFixture(t, root, 7)
	defer clearBundle(&keys)

	manifest, err := backup.Inspect(backupDir, "synthetic offline recovery credential")
	if err != nil {
		t.Fatalf("inspect authenticated backup using portable recovery credential: %v", err)
	}
	if manifest.Sequence != 7 || manifest.CreatedAt.IsZero() || manifest.BackupID == "" {
		t.Fatalf("inspection omitted backup freshness metadata: sequence=%d created=%v id-present=%t", manifest.Sequence, manifest.CreatedAt, manifest.BackupID != "")
	}
	ownerManifest, err := backup.Inspect(backupDir, "synthetic owner credential")
	if err != nil || ownerManifest.BackupID != manifest.BackupID {
		t.Fatalf("owner envelope did not authenticate the same backup: err=%v", err)
	}

	destination := filepath.Join(root, "fresh-install", "restored.sqlite")
	if err := os.Mkdir(filepath.Dir(destination), 0o700); err != nil {
		t.Fatalf("create fresh synthetic installation directory: %v", err)
	}
	if _, _, err := backup.Restore(context.Background(), backup.RestoreOptions{
		BackupDir: backupDir, Passphrase: "synthetic offline recovery credential", DestinationPath: destination,
		Confirmation: backup.RestoreConfirmation{BackupID: manifest.BackupID, Sequence: manifest.Sequence},
	}); !errors.Is(err, backup.ErrConfirmationRequired) {
		t.Fatalf("restore without explicit owner confirmation error = %v, want ErrConfirmationRequired", err)
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unconfirmed restore created a destination: %v", err)
	}

	if _, _, err := backup.Restore(context.Background(), backup.RestoreOptions{
		BackupDir: backupDir, Passphrase: "wrong synthetic credential", DestinationPath: destination,
		Confirmation: backup.RestoreConfirmation{Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence},
	}); err == nil {
		t.Fatal("incorrect recovery credential restored the backup")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed restore created a destination: %v", err)
	}

	if _, _, err := backup.Restore(context.Background(), backup.RestoreOptions{
		BackupDir: backupDir, Passphrase: "synthetic offline recovery credential", DestinationPath: destination,
		Confirmation: backup.RestoreConfirmation{
			Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence, HighestKnownSequence: 8,
		},
	}); err == nil {
		t.Fatal("restore older than known sequence succeeded without reconciliation")
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreconciled restore created a destination: %v", err)
	}

	confirmation := backup.RestoreConfirmation{
		Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence,
		HighestKnownSequence: 8, ReconciledThroughSequence: 8,
	}
	restoredKeys, restoredManifest, err := backup.Restore(context.Background(), backup.RestoreOptions{
		BackupDir: backupDir, Passphrase: "synthetic offline recovery credential", DestinationPath: destination,
		Confirmation: confirmation,
	})
	if err != nil {
		t.Fatalf("restore after explicit owner confirmation and reconciliation: %v", err)
	}
	defer clearBundle(&restoredKeys)
	if restoredManifest.Sequence != manifest.Sequence || restoredManifest.BackupID != manifest.BackupID {
		t.Fatal("restore returned metadata different from the inspected backup")
	}
	if bytes.Equal(restoredKeys.DatabaseKey[:], keys.DatabaseKey[:]) {
		t.Fatal("fresh installation reused the original active database key")
	}

	restored := openDatabase(t, destination, restoredKeys.DatabaseKey[:])
	defer restored.Close()
	var got string
	if err := restored.QueryRow(`SELECT payload FROM synthetic_records WHERE id=1`).Scan(&got); err != nil {
		t.Fatalf("read restored synthetic record: %v", err)
	}
	if got != backupSentinel {
		t.Fatal("restored database did not preserve the synthetic record")
	}
	assertIntegrity(t, restored)
	if err := restored.Close(); err != nil {
		t.Fatalf("close restored synthetic database: %v", err)
	}

	ownerEnvelope, err := keyenvelope.Seal(restoredKeys, "new synthetic owner credential")
	if err != nil {
		t.Fatalf("create portable owner envelope for fresh installation: %v", err)
	}
	portableRecoveryEnvelope, err := keyenvelope.Seal(restoredKeys, "new independent recovery credential")
	if err != nil {
		t.Fatalf("create independent recovery envelope for fresh installation: %v", err)
	}
	ownerOpened, err := keyenvelope.Open(ownerEnvelope, "new synthetic owner credential")
	if err != nil || !bytes.Equal(ownerOpened.DatabaseKey[:], restoredKeys.DatabaseKey[:]) {
		t.Fatal("fresh installation owner envelope did not preserve its new database key")
	}
	clearBundle(&ownerOpened)
	recoveryOpened, err := keyenvelope.Open(portableRecoveryEnvelope, "new independent recovery credential")
	if err != nil || !bytes.Equal(recoveryOpened.DatabaseKey[:], restoredKeys.DatabaseKey[:]) {
		t.Fatal("fresh installation recovery envelope did not preserve its new database key")
	}
	clearBundle(&recoveryOpened)
	assertNoSentinelInBackupFiles(t, backupDir)
}

func TestAuthenticatedBackupRejectsCorruptionAndPreservesCurrentDestination(t *testing.T) {
	root := t.TempDir()
	keys, backupDir := createFixture(t, root, 1)
	defer clearBundle(&keys)

	wrongPassDestination := filepath.Join(root, "wrong-pass.sqlite")
	if _, _, err := backup.Restore(context.Background(), backup.RestoreOptions{
		BackupDir: backupDir, Passphrase: "wrong synthetic credential", DestinationPath: wrongPassDestination,
	}); err == nil {
		t.Fatal("incorrect passphrase was accepted")
	}
	if _, err := os.Stat(wrongPassDestination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong-passphrase restore created a destination: %v", err)
	}

	currentPath := filepath.Join(root, "current.sqlite")
	currentBytes := []byte("synthetic-current-installation-must-not-be-overwritten")
	if err := os.WriteFile(currentPath, currentBytes, 0o600); err != nil {
		t.Fatalf("write synthetic current data marker: %v", err)
	}
	if _, _, err := backup.Restore(context.Background(), backup.RestoreOptions{
		BackupDir: backupDir, Passphrase: "wrong synthetic credential", DestinationPath: currentPath,
	}); err == nil {
		t.Fatal("restore overwrote an existing current data path")
	}
	if got, err := os.ReadFile(currentPath); err != nil || !bytes.Equal(got, currentBytes) {
		t.Fatalf("failed restore changed existing current data: err=%v", err)
	}

	corruptDir := filepath.Join(root, "corrupt-backup")
	copyDirectory(t, backupDir, corruptDir)
	databasePath := filepath.Join(corruptDir, "database.sqlite")
	database, err := os.ReadFile(databasePath)
	if err != nil || len(database) < 16 {
		t.Fatalf("read synthetic encrypted database artifact: err=%v size=%d", err, len(database))
	}
	database[len(database)/2] ^= 0x80
	if err := os.WriteFile(databasePath, database, 0o600); err != nil {
		t.Fatalf("corrupt only the isolated backup fixture: %v", err)
	}
	if _, err := backup.Inspect(corruptDir, "synthetic offline recovery credential"); err == nil {
		t.Fatal("modified encrypted database artifact passed backup authentication")
	}

	modifiedManifestDir := filepath.Join(root, "modified-manifest")
	copyDirectory(t, backupDir, modifiedManifestDir)
	manifestPath := filepath.Join(modifiedManifestDir, "manifest.json")
	manifestBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read isolated synthetic manifest: %v", err)
	}
	modifiedManifest := bytes.Replace(manifestBytes, []byte(`"sequence":1`), []byte(`"sequence":2`), 1)
	if bytes.Equal(modifiedManifest, manifestBytes) {
		t.Fatal("test fixture manifest did not contain the expected sequence field")
	}
	if err := os.WriteFile(manifestPath, modifiedManifest, 0o600); err != nil {
		t.Fatalf("modify only the isolated manifest fixture: %v", err)
	}
	if _, err := backup.Inspect(modifiedManifestDir, "synthetic offline recovery credential"); err == nil {
		t.Fatal("modified manifest passed HMAC verification")
	}
}

func createFixture(t *testing.T, root string, sequence uint64) (keyenvelope.Bundle, string) {
	t.Helper()
	keys, err := keyenvelope.Generate()
	if err != nil {
		t.Fatal("generate synthetic installation keys")
	}
	sourcePath := filepath.Join(root, fmt.Sprintf("source-%d.sqlite", sequence))
	db := openDatabase(t, sourcePath, keys.DatabaseKey[:])
	if _, err := db.Exec(`CREATE TABLE synthetic_records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
		db.Close()
		clearBundle(&keys)
		t.Fatalf("create synthetic source schema: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO synthetic_records (payload) VALUES (?)`, backupSentinel); err != nil {
		db.Close()
		clearBundle(&keys)
		t.Fatalf("insert synthetic source record: %v", err)
	}
	if err := db.Close(); err != nil {
		clearBundle(&keys)
		t.Fatalf("close synthetic source database: %v", err)
	}

	backupDir := filepath.Join(root, fmt.Sprintf("backup-%d", sequence))
	_, err = backup.Create(context.Background(), backup.CreateOptions{
		SourcePath: sourcePath, DestinationDir: backupDir, InstallationKeys: keys,
		OwnerPassphrase: "synthetic owner credential", RecoveryPassphrase: "synthetic offline recovery credential",
		Sequence: sequence, CreatedAt: time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		clearBundle(&keys)
		t.Fatalf("create authenticated encrypted backup: %v", err)
	}
	return keys, backupDir
}

func openDatabase(t *testing.T, path string, key []byte) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", dataSourceName(path, key, "rwc"))
	if err != nil {
		t.Fatalf("prepare synthetic encrypted SQLite database: %v", err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		t.Fatalf("open synthetic encrypted SQLite database: %v", err)
	}
	db.SetMaxOpenConns(1)
	return db
}

func dataSourceName(path string, key []byte, mode string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		panic("synthetic fixture path must be absolute")
	}
	query := url.Values{}
	query.Set("hexkey", fmt.Sprintf("%x", key))
	query.Set("mode", mode)
	query.Set("vfs", "adiantum")
	uri := url.URL{Scheme: "file", RawQuery: query.Encode()}
	uriPath := filepath.ToSlash(absolute)
	if runtime.GOOS == "windows" {
		uri.Opaque = uriPath
	} else {
		uri.Path = uriPath
	}
	return uri.String()
}

func assertIntegrity(t *testing.T, db *sql.DB) {
	t.Helper()
	var result string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil {
		t.Fatalf("check restored SQLite structure: %v", err)
	}
	if result != "ok" {
		t.Fatalf("SQLite integrity_check returned %q", result)
	}
}

func assertNoSentinelInBackupFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read isolated backup fixture directory: %v", err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		contents, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatalf("read isolated backup artifact %s: %v", entry.Name(), err)
		}
		if bytes.Contains(contents, []byte(backupSentinel)) {
			t.Fatalf("synthetic plaintext sentinel appeared in backup artifact %s", entry.Name())
		}
	}
}

func copyDirectory(t *testing.T, source, destination string) {
	t.Helper()
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatalf("create isolated backup copy: %v", err)
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatalf("read original isolated backup fixture: %v", err)
	}
	for _, entry := range entries {
		contents, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatalf("read fixture file for isolated copy: %v", err)
		}
		if err := os.WriteFile(filepath.Join(destination, entry.Name()), contents, 0o600); err != nil {
			t.Fatalf("write isolated fixture copy: %v", err)
		}
	}
}

func clearBundle(bundle *keyenvelope.Bundle) {
	for i := range bundle.InstallationID {
		bundle.InstallationID[i] = 0
	}
	for i := range bundle.DatabaseKey {
		bundle.DatabaseKey[i] = 0
	}
	for i := range bundle.BackupAuthenticationKey {
		bundle.BackupAuthenticationKey[i] = 0
	}
}
