package keycustody

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Leonisaurov/punto-de-venta/internal/keyenvelope"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const custodySentinel = "PVD-SYNTHETIC-KEY-CUSTODY-SENTINEL-1ec7b3"

func TestMain(m *testing.M) {
	fmt.Printf("TEST_PROCESS GOOS=%s GOARCH=%s\n", runtime.GOOS, runtime.GOARCH)
	os.Exit(m.Run())
}

func TestInitializeChangePassphraseAndExplicitLifecycle(t *testing.T) {
	ctx := context.Background()
	directory := filepath.Join(t.TempDir(), "installation")
	vault, recoveryCredential, err := Initialize(ctx, directory, "synthetic original owner passphrase")
	if err != nil {
		t.Fatalf("initialize synthetic installation: %v", err)
	}
	cleanupVault(t, vault)
	if vault.State() != StateUnlocked {
		t.Fatalf("initial state = %v; want unlocked", vault.State())
	}
	installationID, err := vault.InstallationID()
	if err != nil {
		t.Fatalf("read non-secret installation identifier: %v", err)
	}
	decodedInstallationID, err := hex.DecodeString(installationID)
	if err != nil || len(decodedInstallationID) != 16 || hex.EncodeToString(decodedInstallationID) != installationID {
		t.Fatalf("installation identifier has invalid opaque encoding: %q, %v", installationID, err)
	}
	clear(decodedInstallationID)
	if err := vault.UnlockOwner(ctx, "synthetic original owner passphrase"); !errors.Is(err, ErrAlreadyUnlocked) {
		t.Fatalf("unlock while already unlocked error = %v; want ErrAlreadyUnlocked", err)
	}
	insertSentinel(t, vault)
	bundleBeforeLock := vault.bundle
	if err := vault.Lock(); err != nil {
		t.Fatalf("lock installation for persisted-artifact inspection: %v", err)
	}
	if _, err := vault.InstallationID(); !errors.Is(err, ErrLocked) {
		t.Fatalf("installation identifier while locked = %v; want ErrLocked", err)
	}
	beforeArtifacts := readInstallationFiles(t, directory)
	databaseBefore := sha256.Sum256(beforeArtifacts[databaseFilename])
	recoveryBefore := bytes.Clone(beforeArtifacts[recoveryEnvelopeFilename])
	assertPersistedSecretsAbsent(t, bundleBeforeLock, recoveryCredential, beforeArtifacts)

	if err := vault.UnlockOwner(ctx, "wrong synthetic passphrase"); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("wrong owner passphrase error = %v; want ErrOwnerUnlock", err)
	}
	if vault.State() != StateLocked {
		t.Fatalf("state after failed unlock = %v; want locked", vault.State())
	}
	if err := vault.UnlockOwner(ctx, "synthetic original owner passphrase"); err != nil {
		t.Fatalf("unlock with original owner passphrase: %v", err)
	}
	if err := vault.ChangePassphrase("synthetic original owner passphrase", "synthetic replacement owner passphrase"); err != nil {
		t.Fatalf("change owner passphrase: %v", err)
	}
	vault.Lock()
	afterArtifacts := readInstallationFiles(t, directory)
	if got := sha256.Sum256(afterArtifacts[databaseFilename]); got != databaseBefore {
		t.Fatal("passphrase change modified the encrypted database")
	}
	if !bytes.Equal(afterArtifacts[recoveryEnvelopeFilename], recoveryBefore) {
		t.Fatal("passphrase change modified the independent recovery envelope")
	}

	reopened, err := Open(directory)
	if err != nil {
		t.Fatalf("open locked installation: %v", err)
	}
	cleanupVault(t, reopened)
	if err := reopened.UnlockOwner(ctx, "synthetic original owner passphrase"); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("old owner passphrase error = %v; want ErrOwnerUnlock", err)
	}
	if err := reopened.UnlockOwner(ctx, "synthetic replacement owner passphrase"); err != nil {
		t.Fatalf("unlock with replacement owner passphrase: %v", err)
	}
	reopenedInstallationID, err := reopened.InstallationID()
	if err != nil || reopenedInstallationID != installationID {
		t.Fatalf("installation identifier changed across owner-envelope rotation: %q, %v", reopenedInstallationID, err)
	}
	if !keyenvelope.Equal(bundleBeforeLock, reopened.bundle) {
		t.Fatal("passphrase change did not preserve the installation key bundle")
	}
	assertSentinel(t, reopened)
	if err := reopened.Lock(); err != nil {
		t.Fatalf("lock installation: %v", err)
	}
	if reopened.State() != StateLocked {
		t.Fatalf("state after lock = %v; want locked", reopened.State())
	}
	if err := reopened.WithStore(func(*storage.Store) error { return nil }); !errors.Is(err, ErrLocked) {
		t.Fatalf("database access after lock error = %v; want ErrLocked", err)
	}
	if err := reopened.UnlockOwner(ctx, "synthetic replacement owner passphrase"); err != nil {
		t.Fatalf("unlock after explicit lock: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close installation: %v", err)
	}
}

func TestPortableRecoveryOnFreshInstallationDirectory(t *testing.T) {
	ctx := context.Background()
	sourceDir := filepath.Join(t.TempDir(), "source-installation")
	source, recoveryCredential, err := Initialize(ctx, sourceDir, "synthetic source owner passphrase")
	if err != nil {
		t.Fatalf("initialize source installation: %v", err)
	}
	cleanupVault(t, source)
	insertSentinel(t, source)
	if err := source.Lock(); err != nil {
		t.Fatalf("lock source installation: %v", err)
	}

	freshDir := filepath.Join(t.TempDir(), "fresh-installation")
	if err := os.Mkdir(freshDir, 0o700); err != nil {
		t.Fatalf("create fresh synthetic installation directory: %v", err)
	}
	copyFixture(t, filepath.Join(sourceDir, databaseFilename), filepath.Join(freshDir, databaseFilename))
	copyFixture(t, filepath.Join(sourceDir, recoveryEnvelopeFilename), filepath.Join(freshDir, recoveryEnvelopeFilename))
	fresh, err := Open(freshDir)
	if err != nil {
		t.Fatalf("open fresh recovery directory: %v", err)
	}
	cleanupVault(t, fresh)
	if fresh.State() != StateLocked {
		t.Fatalf("fresh recovery state = %v; want locked", fresh.State())
	}
	if err := fresh.Recover(ctx, recoveryCredential, "synthetic recovered owner passphrase"); err != nil {
		t.Fatalf("recover in a different installation directory: %v", err)
	}
	assertSentinel(t, fresh)
	if err := fresh.Lock(); err != nil {
		t.Fatalf("lock recovered installation: %v", err)
	}
	reopened, err := Open(freshDir)
	if err != nil {
		t.Fatalf("reopen recovered installation: %v", err)
	}
	cleanupVault(t, reopened)
	if err := reopened.UnlockOwner(ctx, "synthetic recovered owner passphrase"); err != nil {
		t.Fatalf("unlock recovered installation with new owner passphrase: %v", err)
	}
	assertSentinel(t, reopened)
	if err := reopened.Close(); err != nil {
		t.Fatalf("close recovered installation: %v", err)
	}
}

func TestFailedEnvelopeUpdatePreservesOwnerAndRecoveryPaths(t *testing.T) {
	ctx := context.Background()
	directory := filepath.Join(t.TempDir(), "installation")
	vault, recoveryCredential, err := Initialize(ctx, directory, "synthetic stable owner passphrase")
	if err != nil {
		t.Fatalf("initialize synthetic installation: %v", err)
	}
	cleanupVault(t, vault)
	insertSentinel(t, vault)
	if err := vault.Lock(); err != nil {
		t.Fatalf("lock installation: %v", err)
	}
	ownerPath := filepath.Join(directory, ownerEnvelopeFilename)
	ownerBefore, err := os.ReadFile(ownerPath)
	if err != nil {
		t.Fatalf("read owner envelope fixture: %v", err)
	}
	databaseBefore, err := os.ReadFile(filepath.Join(directory, databaseFilename))
	if err != nil {
		t.Fatalf("read encrypted database fixture: %v", err)
	}

	vault, err = Open(directory)
	if err != nil {
		t.Fatalf("open locked installation: %v", err)
	}
	cleanupVault(t, vault)
	if err := vault.UnlockOwner(ctx, "synthetic stable owner passphrase"); err != nil {
		t.Fatalf("unlock installation before failed update: %v", err)
	}
	vault.replaceFile = func(string, string) error { return errors.New("synthetic replacement failure") }
	if err := vault.ChangePassphrase("synthetic stable owner passphrase", "synthetic uncommitted owner passphrase"); !errors.Is(err, ErrEnvelopeUpdate) {
		t.Fatalf("failed envelope update error = %v; want ErrEnvelopeUpdate", err)
	}
	vault.replaceFile = replaceFile
	if err := vault.Lock(); err != nil {
		t.Fatalf("lock after failed update: %v", err)
	}
	ownerAfter, err := os.ReadFile(ownerPath)
	if err != nil || !bytes.Equal(ownerBefore, ownerAfter) {
		t.Fatalf("failed update changed owner envelope: read error %v", err)
	}
	databaseAfter, err := os.ReadFile(filepath.Join(directory, databaseFilename))
	if err != nil || !bytes.Equal(databaseBefore, databaseAfter) {
		t.Fatalf("failed update changed encrypted database: read error %v", err)
	}

	reopened, err := Open(directory)
	if err != nil {
		t.Fatalf("reopen installation after failed update: %v", err)
	}
	cleanupVault(t, reopened)
	if err := reopened.UnlockOwner(ctx, "synthetic stable owner passphrase"); err != nil {
		t.Fatalf("old owner passphrase was not recoverable after failed update: %v", err)
	}
	if err := reopened.Lock(); err != nil {
		t.Fatalf("lock after checking old passphrase: %v", err)
	}
	if err := reopened.Recover(ctx, recoveryCredential, "synthetic recovered after update failure"); err != nil {
		t.Fatalf("independent recovery path failed after update failure: %v", err)
	}
	assertSentinel(t, reopened)
	if err := reopened.Close(); err != nil {
		t.Fatalf("close installation after recovery: %v", err)
	}
}

func TestInvalidCredentialsCorruptEnvelopeAndMissingDatabaseFailClosed(t *testing.T) {
	ctx := context.Background()
	directory := filepath.Join(t.TempDir(), "installation")
	vault, recoveryCredential, err := Initialize(ctx, directory, "synthetic protected owner passphrase")
	if err != nil {
		t.Fatalf("initialize synthetic installation: %v", err)
	}
	cleanupVault(t, vault)
	insertSentinel(t, vault)
	if err := vault.Lock(); err != nil {
		t.Fatalf("lock installation: %v", err)
	}
	before := readInstallationFiles(t, directory)
	locked, err := Open(directory)
	if err != nil {
		t.Fatalf("open locked installation: %v", err)
	}
	cleanupVault(t, locked)
	if err := locked.UnlockOwner(ctx, "incorrect synthetic owner passphrase"); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("incorrect owner credential error = %v; want ErrOwnerUnlock", err)
	}
	if err := locked.Recover(ctx, "incorrect synthetic recovery credential", "synthetic replacement passphrase"); !errors.Is(err, ErrRecoveryFailed) {
		t.Fatalf("incorrect recovery credential error = %v; want ErrRecoveryFailed", err)
	}
	if after := readInstallationFiles(t, directory); !sameFiles(before, after) {
		t.Fatal("incorrect credentials modified installation files")
	}

	recoveryPath := filepath.Join(directory, recoveryEnvelopeFilename)
	if err := os.Remove(recoveryPath); err != nil {
		t.Fatalf("remove recovery envelope to simulate missing material: %v", err)
	}
	if err := locked.Recover(ctx, recoveryCredential, "synthetic missing-recovery passphrase"); !errors.Is(err, ErrRecoveryFailed) {
		t.Fatalf("missing recovery envelope error = %v; want ErrRecoveryFailed", err)
	}
	if _, err := os.Lstat(recoveryPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed recovery recreated missing envelope: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(directory, databaseFilename)); err != nil || !bytes.Equal(got, before[databaseFilename]) {
		t.Fatalf("missing recovery envelope changed database: read error %v", err)
	}
	if err := os.WriteFile(recoveryPath, before[recoveryEnvelopeFilename], 0o600); err != nil {
		t.Fatalf("restore recovery envelope fixture: %v", err)
	}
	corruptRecovery := bytes.Clone(before[recoveryEnvelopeFilename])
	corruptRecovery[len(corruptRecovery)-1] ^= 0x40
	if err := os.WriteFile(recoveryPath, corruptRecovery, 0o600); err != nil {
		t.Fatalf("corrupt synthetic recovery envelope: %v", err)
	}
	corruptRecoverySnapshot := readInstallationFiles(t, directory)
	if err := locked.Recover(ctx, recoveryCredential, "synthetic corrupted-recovery passphrase"); !errors.Is(err, ErrRecoveryFailed) {
		t.Fatalf("corrupt recovery envelope error = %v; want ErrRecoveryFailed", err)
	}
	if after := readInstallationFiles(t, directory); !sameFiles(corruptRecoverySnapshot, after) {
		t.Fatal("failed recovery modified a malformed envelope or other installation file")
	}
	if err := os.WriteFile(recoveryPath, before[recoveryEnvelopeFilename], 0o600); err != nil {
		t.Fatalf("restore valid recovery envelope fixture: %v", err)
	}

	ownerPath := filepath.Join(directory, ownerEnvelopeFilename)
	corrupted := bytes.Clone(before[ownerEnvelopeFilename])
	corrupted[len(corrupted)-1] ^= 0x80
	if err := os.WriteFile(ownerPath, corrupted, 0o600); err != nil {
		t.Fatalf("corrupt synthetic owner envelope: %v", err)
	}
	if err := locked.UnlockOwner(ctx, "synthetic protected owner passphrase"); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("corrupt owner envelope error = %v; want ErrOwnerUnlock", err)
	}
	if err := locked.Recover(ctx, recoveryCredential, "synthetic repaired owner passphrase"); err != nil {
		t.Fatalf("recover from independent envelope after owner corruption: %v", err)
	}
	assertSentinel(t, locked)
	if err := locked.Lock(); err != nil {
		t.Fatalf("lock recovered installation: %v", err)
	}
	if err := os.Remove(filepath.Join(directory, databaseFilename)); err != nil {
		t.Fatalf("remove synthetic database to simulate missing storage: %v", err)
	}
	missingDatabase, err := Open(directory)
	if err != nil {
		t.Fatalf("open installation with missing database: %v", err)
	}
	cleanupVault(t, missingDatabase)
	if err := missingDatabase.UnlockOwner(ctx, "synthetic repaired owner passphrase"); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("unlock with missing database error = %v; want ErrOwnerUnlock", err)
	}
	if err := missingDatabase.Recover(ctx, recoveryCredential, "synthetic no-database passphrase"); !errors.Is(err, ErrRecoveryFailed) {
		t.Fatalf("recovery with missing database error = %v; want ErrRecoveryFailed", err)
	}
	if _, err := os.Lstat(filepath.Join(directory, databaseFilename)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed open or recovery recreated missing database: %v", err)
	}
	if err := missingDatabase.Close(); err != nil {
		t.Fatalf("close locked installation: %v", err)
	}
}

func TestMismatchedEnvelopeAndRepeatedInitializationPreserveExistingFiles(t *testing.T) {
	ctx := context.Background()
	firstDir := filepath.Join(t.TempDir(), "first")
	first, _, err := Initialize(ctx, firstDir, "synthetic first owner passphrase")
	if err != nil {
		t.Fatalf("initialize first synthetic installation: %v", err)
	}
	cleanupVault(t, first)
	insertSentinel(t, first)
	if err := first.Lock(); err != nil {
		t.Fatalf("lock first installation: %v", err)
	}
	secondDir := filepath.Join(t.TempDir(), "second")
	second, _, err := Initialize(ctx, secondDir, "synthetic second owner passphrase")
	if err != nil {
		t.Fatalf("initialize second synthetic installation: %v", err)
	}
	cleanupVault(t, second)
	insertSentinel(t, second)
	if err := second.Lock(); err != nil {
		t.Fatalf("lock second installation: %v", err)
	}
	secondBefore := readInstallationFiles(t, secondDir)
	firstOwner, err := os.ReadFile(filepath.Join(firstDir, ownerEnvelopeFilename))
	if err != nil {
		t.Fatalf("read first owner envelope fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(secondDir, ownerEnvelopeFilename), firstOwner, 0o600); err != nil {
		t.Fatalf("substitute mismatched owner envelope fixture: %v", err)
	}
	mismatchedBefore := readInstallationFiles(t, secondDir)
	secondVault, err := Open(secondDir)
	if err != nil {
		t.Fatalf("open installation with mismatched owner envelope: %v", err)
	}
	cleanupVault(t, secondVault)
	if err := secondVault.UnlockOwner(ctx, "synthetic first owner passphrase"); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("mismatched envelope error = %v; want ErrOwnerUnlock", err)
	}
	if after := readInstallationFiles(t, secondDir); !sameFiles(mismatchedBefore, after) {
		t.Fatal("mismatched envelope open modified existing installation files")
	}

	if err := os.WriteFile(filepath.Join(secondDir, ownerEnvelopeFilename), secondBefore[ownerEnvelopeFilename], 0o600); err != nil {
		t.Fatalf("restore second synthetic owner envelope fixture: %v", err)
	}
	if err := secondVault.UnlockOwner(ctx, "synthetic second owner passphrase"); err != nil {
		t.Fatalf("unlock restored second installation: %v", err)
	}
	if err := secondVault.Lock(); err != nil {
		t.Fatalf("lock restored second installation: %v", err)
	}
	if _, _, err := Initialize(ctx, secondDir, "synthetic new owner passphrase"); !errors.Is(err, ErrInstallationExists) {
		t.Fatalf("repeated initialization error = %v; want ErrInstallationExists", err)
	}
	if after := readInstallationFiles(t, secondDir); !sameFiles(secondBefore, after) {
		t.Fatal("repeated initialization modified existing database or envelopes")
	}
	if err := secondVault.Close(); err != nil {
		t.Fatalf("close second installation: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first installation: %v", err)
	}
}

func TestInterruptedInitializationCannotRegenerateKeys(t *testing.T) {
	ctx := context.Background()
	directory := filepath.Join(t.TempDir(), "partial-installation")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatalf("create interrupted initialization fixture: %v", err)
	}
	partialDatabase := []byte("synthetic interrupted initialization fixture; not a database")
	databasePath := filepath.Join(directory, databaseFilename)
	if err := os.WriteFile(databasePath, partialDatabase, 0o600); err != nil {
		t.Fatalf("write partial initialization fixture: %v", err)
	}
	if _, _, err := Initialize(ctx, directory, "synthetic attempted reinitialization"); !errors.Is(err, ErrInstallationExists) {
		t.Fatalf("initialize over interrupted directory error = %v; want ErrInstallationExists", err)
	}
	got, err := os.ReadFile(databasePath)
	if err != nil || !bytes.Equal(got, partialDatabase) {
		t.Fatalf("interrupted database fixture changed: read error %v", err)
	}
	vault, err := Open(directory)
	if err != nil {
		t.Fatalf("open interrupted installation as locked: %v", err)
	}
	cleanupVault(t, vault)
	if err := vault.UnlockOwner(ctx, "synthetic attempted reinitialization"); !errors.Is(err, ErrOwnerUnlock) {
		t.Fatalf("unlock interrupted installation error = %v; want ErrOwnerUnlock", err)
	}
	if err := vault.Close(); err != nil {
		t.Fatalf("close interrupted installation: %v", err)
	}
}

func insertSentinel(t *testing.T, vault *Vault) {
	t.Helper()
	ctx := context.Background()
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `CREATE TABLE custody_records (id INTEGER PRIMARY KEY, payload TEXT NOT NULL)`); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO custody_records (payload) VALUES (?)`, custodySentinel)
			return err
		})
	})
	if err != nil {
		t.Fatalf("insert synthetic key-custody record: %v", err)
	}
}

func assertSentinel(t *testing.T, vault *Vault) {
	t.Helper()
	ctx := context.Background()
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			var payload string
			if err := tx.QueryRowContext(ctx, `SELECT payload FROM custody_records WHERE id=1`).Scan(&payload); err != nil {
				return err
			}
			if payload != custodySentinel {
				return fmt.Errorf("recovered record = %q; want synthetic sentinel", payload)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("verify persisted synthetic record: %v", err)
	}
}

func assertPersistedSecretsAbsent(t *testing.T, bundle keyenvelope.Bundle, recoveryCredential string, files map[string][]byte) {
	t.Helper()
	installationID := bundle.InstallationID[:]
	databaseKey := bundle.DatabaseKey[:]
	backupAuthKey := bundle.BackupAuthenticationKey[:]
	for name, data := range files {
		if bytes.Contains(data, []byte(custodySentinel)) {
			t.Errorf("plaintext sentinel appears in persisted artifact %s", name)
		}
		if bytes.Contains(data, installationID) || bytes.Contains(data, databaseKey) || bytes.Contains(data, backupAuthKey) {
			t.Errorf("raw synthetic key material appears in persisted artifact %s", name)
		}
		if bytes.Contains(data, []byte(recoveryCredential)) {
			t.Errorf("plaintext recovery credential appears in persisted artifact %s", name)
		}
	}
}

func readInstallationFiles(t *testing.T, directory string) map[string][]byte {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read synthetic installation directory: %v", err)
	}
	files := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected nested fixture directory %q", entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatalf("read synthetic installation file %q: %v", entry.Name(), err)
		}
		files[entry.Name()] = data
	}
	return files
}

func sameFiles(left, right map[string][]byte) bool {
	if len(left) != len(right) {
		return false
	}
	for name, data := range left {
		if !bytes.Equal(data, right[name]) {
			return false
		}
	}
	return true
}

func copyFixture(t *testing.T, source, destination string) {
	t.Helper()
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read synthetic source artifact: %v", err)
	}
	if err := os.WriteFile(destination, data, 0o600); err != nil {
		t.Fatalf("write synthetic destination artifact: %v", err)
	}
}

func cleanupVault(t *testing.T, vault *Vault) {
	t.Helper()
	t.Cleanup(func() { _ = vault.Close() })
}
