package keycustody

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const backupCustodySentinel = "PVD-SYNTHETIC-INTEGRATED-BACKUP-7d928a"

func TestVaultBackupAndPortableRestore(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sourceDir := filepath.Join(root, "source-installation")
	ownerPassphrase := "synthetic source owner passphrase"
	vault, recoveryCredential, err := Initialize(ctx, sourceDir, ownerPassphrase)
	if err != nil {
		t.Fatalf("initialize synthetic source installation: %v", err)
	}
	cleanupVault(t, vault)
	insertBackupRecords(t, vault)

	backupDir := filepath.Join(root, "backup-0007")
	createdAt := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	manifest, err := vault.CreateBackup(ctx, BackupOptions{
		DestinationDir:     backupDir,
		Sequence:           7,
		CreatedAt:          createdAt,
		OwnerPassphrase:    ownerPassphrase,
		RecoveryCredential: recoveryCredential,
	})
	if err != nil {
		t.Fatalf("create authenticated synthetic backup: %v", err)
	}
	if manifest.Sequence != 7 || !manifest.CreatedAt.Equal(createdAt) || manifest.BackupID == "" {
		t.Fatalf("backup omitted authenticated freshness metadata: %+v", manifest)
	}
	assertInstallationArtifactsDoNotContain(t, sourceDir, []byte(backupCustodySentinel))
	for _, credential := range []string{ownerPassphrase, recoveryCredential} {
		inspected, err := InspectBackup(backupDir, credential)
		if err != nil || inspected.BackupID != manifest.BackupID || inspected.Sequence != manifest.Sequence {
			t.Fatalf("inspect backup with a supported credential: manifest=%+v err=%v", inspected, err)
		}
	}
	if _, err := InspectBackup(backupDir, "wrong synthetic backup credential"); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("inspect with incorrect credential error = %v; want ErrInvalidBackup", err)
	}
	assertBackupArtifactsDoNotContain(t, backupDir, []byte(backupCustodySentinel))
	assertNoPrivateStagingDirectories(t, root)

	if err := vault.Lock(); err != nil {
		t.Fatalf("lock source before verifying the closed-state guard: %v", err)
	}
	lockedBackupDir := filepath.Join(root, "locked-backup")
	if _, err := vault.CreateBackup(ctx, BackupOptions{
		DestinationDir: lockedBackupDir, Sequence: 8,
		OwnerPassphrase: ownerPassphrase, RecoveryCredential: recoveryCredential,
	}); !errors.Is(err, ErrLocked) {
		t.Fatalf("backup from locked vault error = %v; want ErrLocked", err)
	}
	if _, err := os.Lstat(lockedBackupDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("locked backup attempt created an artifact: %v", err)
	}
	if err := vault.UnlockOwner(ctx, ownerPassphrase); err != nil {
		t.Fatalf("reopen source installation: %v", err)
	}

	restoreDir := filepath.Join(root, "portable-restored-installation")
	confirmation := RestoreConfirmation{BackupID: manifest.BackupID, Sequence: manifest.Sequence}
	baseOptions := RestoreBackupOptions{
		BackupDirectory: backupDir, BackupCredential: recoveryCredential,
		DestinationDirectory: restoreDir, NewOwnerPassphrase: "synthetic restored owner passphrase",
		Confirmation: confirmation,
	}
	if _, _, _, err := RestoreBackup(ctx, baseOptions); !errors.Is(err, ErrRestoreConfirmationRequired) {
		t.Fatalf("restore without matching explicit confirmation error = %v; want ErrRestoreConfirmationRequired", err)
	}
	if _, err := os.Lstat(restoreDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unconfirmed restore created a destination: %v", err)
	}
	wrongCredential := baseOptions
	wrongCredential.BackupCredential = "wrong synthetic recovery credential"
	wrongCredential.Confirmation.Confirmed = true
	if _, _, _, err := RestoreBackup(ctx, wrongCredential); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("restore with incorrect credential error = %v; want ErrInvalidBackup", err)
	}
	if _, err := os.Lstat(restoreDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed credential check created a destination: %v", err)
	}
	stale := baseOptions
	stale.Confirmation.Confirmed = true
	stale.Confirmation.HighestKnownSequence = 8
	if _, _, _, err := RestoreBackup(ctx, stale); !errors.Is(err, ErrReconciliationNeeded) {
		t.Fatalf("older backup without reconciliation error = %v; want ErrReconciliationNeeded", err)
	}
	if _, err := os.Lstat(restoreDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreconciled restore created a destination: %v", err)
	}
	mismatched := baseOptions
	mismatched.Confirmation.Confirmed = true
	mismatched.Confirmation.BackupID = "different-synthetic-backup-id"
	if _, _, _, err := RestoreBackup(ctx, mismatched); !errors.Is(err, ErrRestoreConfirmationRequired) {
		t.Fatalf("restore with mismatched confirmation error = %v; want ErrRestoreConfirmationRequired", err)
	}
	if _, err := os.Lstat(restoreDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mismatched confirmation created a destination: %v", err)
	}

	restoreOptions := baseOptions
	restoreOptions.Confirmation.Confirmed = true
	restoreOptions.Confirmation.HighestKnownSequence = 8
	restoreOptions.Confirmation.ReconciledThroughSequence = 8
	restored, restoredRecoveryCredential, restoredManifest, err := RestoreBackup(ctx, restoreOptions)
	if err != nil {
		t.Fatalf("restore authenticated backup to a fresh portable installation: %v", err)
	}
	cleanupVault(t, restored)
	if restoredManifest.BackupID != manifest.BackupID || restoredManifest.Sequence != manifest.Sequence {
		t.Fatalf("restore returned different authenticated backup metadata: got=%+v want=%+v", restoredManifest, manifest)
	}
	if restoredRecoveryCredential == "" || restoredRecoveryCredential == recoveryCredential {
		t.Fatal("restore did not provide independent new recovery material")
	}
	if bytes.Equal(restored.bundle.DatabaseKey[:], vault.bundle.DatabaseKey[:]) ||
		bytes.Equal(restored.bundle.InstallationID[:], vault.bundle.InstallationID[:]) ||
		bytes.Equal(restored.bundle.BackupAuthenticationKey[:], vault.bundle.BackupAuthenticationKey[:]) {
		t.Fatal("restored installation reused source installation key material")
	}
	assertVaultRecord(t, restored, 1, backupCustodySentinel)
	assertVaultRecord(t, restored, 2, "committed-synthetic-record")
	assertVaultRecordAbsent(t, restored, 3)
	assertInstallationArtifactsDoNotContain(t, restoreDir, []byte(backupCustodySentinel))

	if err := restored.Lock(); err != nil {
		t.Fatalf("lock restored installation: %v", err)
	}
	reopened, err := Open(restoreDir)
	if err != nil {
		t.Fatalf("open restored installation in its destination directory: %v", err)
	}
	cleanupVault(t, reopened)
	if err := reopened.UnlockOwner(ctx, restoreOptions.NewOwnerPassphrase); err != nil {
		t.Fatalf("unlock restored installation with its new owner credential: %v", err)
	}
	assertVaultRecord(t, reopened, 1, backupCustodySentinel)
	if err := reopened.Lock(); err != nil {
		t.Fatalf("lock restored installation before independent recovery: %v", err)
	}
	if err := reopened.Recover(ctx, restoredRecoveryCredential, "synthetic replacement owner passphrase"); err != nil {
		t.Fatalf("recover restored installation with its new independent recovery credential: %v", err)
	}
	assertVaultRecord(t, reopened, 2, "committed-synthetic-record")

	ownerRestored, _, ownerRestoredManifest, err := RestoreBackup(ctx, RestoreBackupOptions{
		BackupDirectory: backupDir, BackupCredential: ownerPassphrase,
		DestinationDirectory: filepath.Join(root, "owner-restored-installation"),
		NewOwnerPassphrase:   "synthetic owner-restored passphrase",
		Confirmation:         RestoreConfirmation{Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence},
	})
	if err != nil {
		t.Fatalf("restore using backup owner credential: %v", err)
	}
	cleanupVault(t, ownerRestored)
	if ownerRestoredManifest.BackupID != manifest.BackupID {
		t.Fatal("owner-credential restore selected a different backup")
	}
	assertVaultRecord(t, ownerRestored, 1, backupCustodySentinel)

	var sourceValue string
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT payload FROM synthetic_backup_records WHERE id=1`).Scan(&sourceValue)
		})
	}); err != nil {
		t.Fatalf("source installation was not preserved after portable restore: %v", err)
	}
	if sourceValue != backupCustodySentinel {
		t.Fatal("source installation contents changed after portable restore")
	}
	assertBackupArtifactsDoNotContain(t, backupDir, []byte(backupCustodySentinel))
}

func TestOpenRejectsInterruptedRestoreDestination(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "partial-restore")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatalf("create isolated partial-restore fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(directory, restorePendingFilename), []byte("restore pending\n"), 0o600); err != nil {
		t.Fatalf("write isolated restore-pending marker: %v", err)
	}
	if _, err := Open(directory); !errors.Is(err, ErrInstallationIncomplete) {
		t.Fatalf("open interrupted restore error = %v; want ErrInstallationIncomplete", err)
	}
	if _, _, err := Initialize(context.Background(), directory, "synthetic interrupted-restore passphrase"); !errors.Is(err, ErrInstallationExists) {
		t.Fatalf("reinitialize interrupted restore error = %v; want ErrInstallationExists", err)
	}
	if _, err := os.Lstat(filepath.Join(directory, restorePendingFilename)); err != nil {
		t.Fatalf("failed reinitialization changed the pending marker: %v", err)
	}
}

func TestBackupRejectsCredentialCancellationAndExistingTargets(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ownerPassphrase := "synthetic backup owner passphrase"
	vault, recoveryCredential, err := Initialize(ctx, filepath.Join(root, "installation"), ownerPassphrase)
	if err != nil {
		t.Fatalf("initialize synthetic installation: %v", err)
	}
	cleanupVault(t, vault)

	badOwner := filepath.Join(root, "bad-owner-backup")
	if _, err := vault.CreateBackup(ctx, BackupOptions{
		DestinationDir: badOwner, Sequence: 1, OwnerPassphrase: "wrong synthetic owner passphrase",
		RecoveryCredential: recoveryCredential,
	}); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("wrong owner credential error = %v; want ErrOwnerUnlock", err)
	}
	badRecovery := filepath.Join(root, "bad-recovery-backup")
	if _, err := vault.CreateBackup(ctx, BackupOptions{
		DestinationDir: badRecovery, Sequence: 1, OwnerPassphrase: ownerPassphrase,
		RecoveryCredential: "wrong synthetic recovery credential",
	}); !errors.Is(err, ErrRecoveryFailed) {
		t.Fatalf("wrong recovery credential error = %v; want ErrRecoveryFailed", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	canceledBackupDir := filepath.Join(root, "canceled-backup")
	if _, err := vault.CreateBackup(canceled, BackupOptions{
		DestinationDir: canceledBackupDir, Sequence: 1, OwnerPassphrase: ownerPassphrase,
		RecoveryCredential: recoveryCredential,
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled backup error = %v; want context.Canceled", err)
	}
	if _, err := os.Lstat(canceledBackupDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled backup created a destination: %v", err)
	}

	existingBackup := filepath.Join(root, "existing-backup")
	if err := os.Mkdir(existingBackup, 0o700); err != nil {
		t.Fatalf("create existing synthetic backup directory: %v", err)
	}
	marker := filepath.Join(existingBackup, "owner-data.txt")
	if err := os.WriteFile(marker, []byte("preserve-existing-synthetic-backup"), 0o600); err != nil {
		t.Fatalf("write existing backup marker: %v", err)
	}
	if _, err := vault.CreateBackup(ctx, BackupOptions{
		DestinationDir: existingBackup, Sequence: 1, OwnerPassphrase: ownerPassphrase,
		RecoveryCredential: recoveryCredential,
	}); !errors.Is(err, ErrBackupDestinationExists) {
		t.Fatalf("existing backup destination error = %v; want ErrBackupDestinationExists", err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "preserve-existing-synthetic-backup" {
		t.Fatalf("existing backup destination changed: read error=%v", err)
	}
}

func TestRestoreRejectsTamperedAndIncompleteArtifacts(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ownerPassphrase := "synthetic tamper owner passphrase"
	vault, recoveryCredential, err := Initialize(ctx, filepath.Join(root, "source"), ownerPassphrase)
	if err != nil {
		t.Fatalf("initialize synthetic source: %v", err)
	}
	cleanupVault(t, vault)
	insertBackupRecords(t, vault)
	backupDir := filepath.Join(root, "backup")
	manifest, err := vault.CreateBackup(ctx, BackupOptions{
		DestinationDir: backupDir, Sequence: 4, OwnerPassphrase: ownerPassphrase,
		RecoveryCredential: recoveryCredential,
	})
	if err != nil {
		t.Fatalf("create authenticated synthetic backup: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(string) error
	}{
		{name: "database-modification", mutate: func(directory string) error {
			return mutateArtifact(filepath.Join(directory, "database.sqlite"), func(contents []byte) []byte {
				contents[len(contents)/2] ^= 0x80
				return contents
			})
		}},
		{name: "manifest-modification", mutate: func(directory string) error {
			return mutateArtifact(filepath.Join(directory, "manifest.json"), func(contents []byte) []byte {
				return bytes.Replace(contents, []byte(`"sequence":4`), []byte(`"sequence":5`), 1)
			})
		}},
		{name: "owner-envelope-modification", mutate: func(directory string) error {
			return mutateArtifact(filepath.Join(directory, ownerEnvelopeFilename), func(contents []byte) []byte {
				contents[len(contents)/2] ^= 1
				return contents
			})
		}},
		{name: "recovery-envelope-modification", mutate: func(directory string) error {
			return mutateArtifact(filepath.Join(directory, recoveryEnvelopeFilename), func(contents []byte) []byte {
				contents[len(contents)/2] ^= 1
				return contents
			})
		}},
		{name: "truncated-database", mutate: func(directory string) error {
			return mutateArtifact(filepath.Join(directory, "database.sqlite"), func(contents []byte) []byte {
				return contents[:len(contents)/2]
			})
		}},
		{name: "unsupported-manifest-version", mutate: func(directory string) error {
			path := filepath.Join(directory, "manifest.json")
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var value map[string]any
			if err := json.Unmarshal(contents, &value); err != nil {
				return err
			}
			value["version"] = float64(999)
			modified, err := json.Marshal(value)
			if err != nil {
				return err
			}
			return os.WriteFile(path, modified, 0o600)
		}},
		{name: "truncated-manifest", mutate: func(directory string) error {
			return os.WriteFile(filepath.Join(directory, "manifest.json"), []byte(`{"version":`), 0o600)
		}},
		{name: "missing-manifest", mutate: func(directory string) error {
			return os.Remove(filepath.Join(directory, "manifest.json"))
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			corruptDir := filepath.Join(root, "corrupt-"+test.name)
			copySyntheticDirectory(t, backupDir, corruptDir)
			if err := test.mutate(corruptDir); err != nil {
				t.Fatalf("mutate only the synthetic backup fixture: %v", err)
			}
			if _, err := InspectBackup(corruptDir, recoveryCredential); !errors.Is(err, ErrInvalidBackup) {
				t.Fatalf("inspect modified/incomplete backup error = %v; want ErrInvalidBackup", err)
			}
			destination := filepath.Join(root, "destination-"+test.name)
			if _, _, _, err := RestoreBackup(ctx, RestoreBackupOptions{
				BackupDirectory: corruptDir, BackupCredential: recoveryCredential,
				DestinationDirectory: destination, NewOwnerPassphrase: "synthetic new owner passphrase",
				Confirmation: RestoreConfirmation{Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence},
			}); !errors.Is(err, ErrInvalidBackup) {
				t.Fatalf("restore modified/incomplete backup error = %v; want ErrInvalidBackup", err)
			}
			if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid backup published a restore destination: %v", err)
			}
		})
	}
}

func TestRestoreCancellationAndExistingDestinationPreservation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	ownerPassphrase := "synthetic restore owner passphrase"
	vault, recoveryCredential, err := Initialize(ctx, filepath.Join(root, "source"), ownerPassphrase)
	if err != nil {
		t.Fatalf("initialize synthetic source: %v", err)
	}
	cleanupVault(t, vault)
	backupDir := filepath.Join(root, "backup")
	manifest, err := vault.CreateBackup(ctx, BackupOptions{
		DestinationDir: backupDir, Sequence: 1, OwnerPassphrase: ownerPassphrase,
		RecoveryCredential: recoveryCredential,
	})
	if err != nil {
		t.Fatalf("create synthetic backup: %v", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	canceledDestination := filepath.Join(root, "canceled-restore")
	if _, _, _, err := RestoreBackup(canceled, RestoreBackupOptions{
		BackupDirectory: backupDir, BackupCredential: recoveryCredential,
		DestinationDirectory: canceledDestination, NewOwnerPassphrase: "synthetic new owner passphrase",
		Confirmation: RestoreConfirmation{Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence},
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled restore error = %v; want context.Canceled", err)
	}
	if _, err := os.Lstat(canceledDestination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled restore published a destination: %v", err)
	}
	assertNoPrivateStagingDirectories(t, root)

	existingDestination := filepath.Join(root, "existing-installation")
	if err := os.Mkdir(existingDestination, 0o700); err != nil {
		t.Fatalf("create existing destination: %v", err)
	}
	marker := filepath.Join(existingDestination, "owner-data.txt")
	if err := os.WriteFile(marker, []byte("preserve-existing-installation"), 0o600); err != nil {
		t.Fatalf("write existing destination marker: %v", err)
	}
	if _, _, _, err := RestoreBackup(ctx, RestoreBackupOptions{
		BackupDirectory: backupDir, BackupCredential: recoveryCredential,
		DestinationDirectory: existingDestination, NewOwnerPassphrase: "synthetic new owner passphrase",
		Confirmation: RestoreConfirmation{Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence},
	}); !errors.Is(err, ErrRestoreDestinationExists) {
		t.Fatalf("existing restore destination error = %v; want ErrRestoreDestinationExists", err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "preserve-existing-installation" {
		t.Fatalf("existing destination was modified: read error=%v", err)
	}
}

func insertBackupRecords(t *testing.T, vault *Vault) {
	t.Helper()
	ctx := context.Background()
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `CREATE TABLE synthetic_backup_records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO synthetic_backup_records (id, payload) VALUES (1, ?), (2, ?)`, backupCustodySentinel, "committed-synthetic-record"); err != nil {
				return err
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("insert committed synthetic backup records: %v", err)
	}
	rollbackErr := errors.New("synthetic transaction rollback")
	err = vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO synthetic_backup_records (id, payload) VALUES (3, ?)`, "rolled-back-synthetic-record"); err != nil {
				return err
			}
			return rollbackErr
		})
	})
	if !errors.Is(err, rollbackErr) {
		t.Fatalf("synthetic transaction rollback error = %v; want callback error", err)
	}
}

func assertVaultRecord(t *testing.T, vault *Vault, id int, want string) {
	t.Helper()
	ctx := context.Background()
	var got string
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT payload FROM synthetic_backup_records WHERE id=?`, id).Scan(&got)
		})
	})
	if err != nil || got != want {
		t.Fatalf("synthetic restored record %d = %q, err=%v; want %q", id, got, err, want)
	}
}

func assertVaultRecordAbsent(t *testing.T, vault *Vault, id int) {
	t.Helper()
	ctx := context.Background()
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM synthetic_backup_records WHERE id=?`, id).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return errors.New("rolled-back synthetic record appeared in restored backup")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("check rolled-back record absence: %v", err)
	}
}

func assertBackupArtifactsDoNotContain(t *testing.T, directory string, sentinel []byte) {
	t.Helper()
	files, err := os.ReadDir(directory)
	if err != nil || len(files) < 4 {
		t.Fatalf("read completed backup artifact set: files=%d err=%v", len(files), err)
	}
	for _, entry := range files {
		if entry.IsDir() {
			t.Fatalf("unexpected directory in completed backup: %s", entry.Name())
		}
		contains, err := fileContains(filepath.Join(directory, entry.Name()), sentinel)
		if err != nil {
			t.Fatalf("read synthetic backup artifact %s: %v", entry.Name(), err)
		}
		if contains {
			t.Fatalf("plaintext sentinel found in backup artifact %s", entry.Name())
		}
	}
}

func assertInstallationArtifactsDoNotContain(t *testing.T, directory string, sentinel []byte) {
	t.Helper()
	for _, name := range []string{databaseFilename, ownerEnvelopeFilename, recoveryEnvelopeFilename} {
		if _, err := os.Lstat(filepath.Join(directory, name)); err != nil {
			t.Fatalf("expected synthetic installation artifact %s: %v", name, err)
		}
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read synthetic installation artifacts: %v", err)
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("unexpected non-regular synthetic installation artifact %s: %v", entry.Name(), err)
		}
		contains, err := fileContains(filepath.Join(directory, entry.Name()), sentinel)
		if err != nil {
			t.Fatalf("scan synthetic installation artifact %s: %v", entry.Name(), err)
		}
		if contains {
			t.Fatalf("plaintext sentinel found in installation artifact %s", entry.Name())
		}
	}
}

func assertNoPrivateStagingDirectories(t *testing.T, parent string) {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatalf("inspect synthetic staging parent: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".pvd-backup-stage-") || strings.HasPrefix(name, ".pvd-restore-stage-") || strings.HasPrefix(name, ".pvd-restore-install-") {
			t.Fatalf("private staging artifact remained after an ordinary return: %s", name)
		}
	}
}

func fileContains(path string, needle []byte) (bool, error) {
	if len(needle) == 0 {
		return false, errors.New("synthetic sentinel must not be empty")
	}
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	const chunkSize = 32 * 1024
	buffer := make([]byte, chunkSize)
	carry := make([]byte, 0, len(needle)-1)
	for {
		count, readErr := file.Read(buffer)
		combined := append(carry, buffer[:count]...)
		if bytes.Contains(combined, needle) {
			return true, nil
		}
		if len(needle) > 1 {
			keep := len(needle) - 1
			if len(combined) < keep {
				keep = len(combined)
			}
			carry = append(carry[:0], combined[len(combined)-keep:]...)
		}
		if errors.Is(readErr, io.EOF) {
			return false, nil
		}
		if readErr != nil {
			return false, readErr
		}
	}
}

func copySyntheticDirectory(t *testing.T, source, destination string) {
	t.Helper()
	if err := os.Mkdir(destination, 0o700); err != nil {
		t.Fatalf("create synthetic backup copy: %v", err)
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatalf("read source backup fixture: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected directory in synthetic backup copy: %s", entry.Name())
		}
		sourceFile, err := os.Open(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatalf("read source artifact %s: %v", entry.Name(), err)
		}
		destinationFile, err := os.OpenFile(filepath.Join(destination, entry.Name()), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			_ = sourceFile.Close()
			t.Fatalf("create copied artifact %s: %v", entry.Name(), err)
		}
		_, copyErr := io.Copy(destinationFile, sourceFile)
		closeSourceErr := sourceFile.Close()
		syncErr := destinationFile.Sync()
		closeDestinationErr := destinationFile.Close()
		if copyErr != nil || closeSourceErr != nil || syncErr != nil || closeDestinationErr != nil {
			_ = os.Remove(filepath.Join(destination, entry.Name()))
			t.Fatalf("copy source artifact %s: copy=%v source-close=%v sync=%v destination-close=%v", entry.Name(), copyErr, closeSourceErr, syncErr, closeDestinationErr)
		}
	}
}

func mutateArtifact(path string, mutate func([]byte) []byte) error {
	contents, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(contents) == 0 {
		return errors.New("synthetic artifact is empty")
	}
	original := bytes.Clone(contents)
	modified := mutate(contents)
	if bytes.Equal(modified, original) {
		return errors.New("synthetic artifact mutation changed no bytes")
	}
	return os.WriteFile(path, modified, 0o600)
}
