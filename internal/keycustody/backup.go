package keycustody

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/backup"
	"github.com/Leonisaurov/punto-de-venta/internal/keyenvelope"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const maxRestoredDatabaseSize = 64 * 1024 * 1024

var (
	ErrInvalidBackup               = backup.ErrInvalidBackup
	ErrBackupDestinationExists     = backup.ErrDestinationExists
	ErrRestoreDestinationExists    = backup.ErrDestinationExists
	ErrRestoreConfirmationRequired = backup.ErrConfirmationRequired
	ErrReconciliationNeeded        = backup.ErrReconciliationNeeded
)

type BackupManifest = backup.Manifest
type RestoreConfirmation = backup.RestoreConfirmation

// BackupOptions contains operator-supplied freshness metadata and credentials.
// It deliberately does not expose a Vault's raw key bundle.
type BackupOptions struct {
	DestinationDir     string
	Sequence           uint64
	CreatedAt          time.Time
	OwnerPassphrase    string
	RecoveryCredential string
}

type RestoreBackupOptions struct {
	BackupDirectory      string
	BackupCredential     string
	DestinationDirectory string
	NewOwnerPassphrase   string
	Confirmation         RestoreConfirmation
}

// InspectBackup authenticates a backup and returns the metadata that an owner
// must review before confirming restoration. It exposes no key material.
func InspectBackup(directory, credential string) (BackupManifest, error) {
	return backup.Inspect(directory, credential)
}

// CreateBackup serializes the online snapshot with Vault access, verifies both
// installation credentials, and writes a new authenticated encrypted backup.
func (vault *Vault) CreateBackup(ctx context.Context, options BackupOptions) (BackupManifest, error) {
	if err := validateContext(ctx); err != nil {
		return BackupManifest{}, err
	}
	if vault == nil {
		return BackupManifest{}, ErrLocked
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.state != StateUnlocked || vault.store == nil {
		return BackupManifest{}, ErrLocked
	}

	ownerBundle, err := keyenvelope.Load(filepath.Join(vault.directory, ownerEnvelopeFilename), options.OwnerPassphrase)
	if err != nil || !keyenvelope.Equal(ownerBundle, vault.bundle) {
		ownerBundle.Clear()
		return BackupManifest{}, ErrOwnerUnlock
	}
	ownerBundle.Clear()
	if err := ctx.Err(); err != nil {
		return BackupManifest{}, err
	}
	recoveryBundle, err := keyenvelope.Load(filepath.Join(vault.directory, recoveryEnvelopeFilename), options.RecoveryCredential)
	if err != nil || !keyenvelope.Equal(recoveryBundle, vault.bundle) {
		recoveryBundle.Clear()
		return BackupManifest{}, ErrRecoveryFailed
	}
	recoveryBundle.Clear()
	if err := ctx.Err(); err != nil {
		return BackupManifest{}, err
	}
	keys := vault.bundle
	defer keys.Clear()
	return backup.Create(ctx, backup.CreateOptions{
		SourcePath: filepath.Join(vault.directory, databaseFilename), DestinationDir: options.DestinationDir,
		InstallationKeys: keys, OwnerPassphrase: options.OwnerPassphrase,
		RecoveryPassphrase: options.RecoveryCredential, Sequence: options.Sequence, CreatedAt: options.CreatedAt,
	})
}

// RestoreBackup authenticates and reconciles a selected backup, restores it
// into a fresh encrypted database, creates new portable key custody, and only
// returns an unlocked Vault after both envelopes and the database are verified.
func RestoreBackup(ctx context.Context, options RestoreBackupOptions) (*Vault, string, BackupManifest, error) {
	if err := validateContext(ctx); err != nil {
		return nil, "", BackupManifest{}, err
	}
	destination, err := installationPath(options.DestinationDirectory)
	if err != nil {
		return nil, "", BackupManifest{}, err
	}
	if _, err := os.Lstat(destination); err == nil {
		return nil, "", BackupManifest{}, ErrRestoreDestinationExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", BackupManifest{}, ErrInvalidInstallation
	}
	parent := filepath.Dir(destination)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return nil, "", BackupManifest{}, ErrInvalidInstallation
	}

	stage, err := os.MkdirTemp(parent, ".pvd-restore-install-")
	if err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0o700); err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}

	databasePath := filepath.Join(stage, databaseFilename)
	keys, manifest, err := backup.Restore(ctx, backup.RestoreOptions{
		BackupDir: options.BackupDirectory, Passphrase: options.BackupCredential,
		DestinationPath: databasePath, Confirmation: options.Confirmation,
	})
	if err != nil {
		return nil, "", BackupManifest{}, err
	}
	defer keys.Clear()

	recoveryCredential, err := keyenvelope.GenerateRecoveryCredential()
	if err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	ownerEnvelope, err := keyenvelope.Seal(keys, options.NewOwnerPassphrase)
	if err != nil {
		if errors.Is(err, keyenvelope.ErrInvalidPassword) {
			return nil, "", BackupManifest{}, ErrInvalidPassphrase
		}
		return nil, "", BackupManifest{}, ErrInitialization
	}
	defer clear(ownerEnvelope)
	recoveryEnvelope, err := keyenvelope.Seal(keys, recoveryCredential)
	if err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	defer clear(recoveryEnvelope)
	if err := ctx.Err(); err != nil {
		return nil, "", BackupManifest{}, err
	}
	if err := storeNewEnvelopeBytes(filepath.Join(stage, ownerEnvelopeFilename), ownerEnvelope); err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	if err := storeNewEnvelopeBytes(filepath.Join(stage, recoveryEnvelopeFilename), recoveryEnvelope); err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	if err := verifyEnvelopeBundle(filepath.Join(stage, ownerEnvelopeFilename), options.NewOwnerPassphrase, keys); err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	if err := verifyEnvelopeBundle(filepath.Join(stage, recoveryEnvelopeFilename), recoveryCredential, keys); err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	if err := validateRestoredInstallation(ctx, databasePath, keys.DatabaseKey[:]); err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	if err := ctx.Err(); err != nil {
		return nil, "", BackupManifest{}, err
	}

	if err := os.Mkdir(destination, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, "", BackupManifest{}, ErrRestoreDestinationExists
		}
		return nil, "", BackupManifest{}, ErrInitialization
	}
	destinationInfo, err := os.Lstat(destination)
	if err != nil || !destinationInfo.IsDir() || destinationInfo.Mode()&os.ModeSymlink != 0 {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	createdFiles := make([]ownedFile, 0, 4)
	var restoredStore *storage.Store
	var finalOwnerBundle keyenvelope.Bundle
	committed := false
	defer func() {
		if committed {
			return
		}
		if restoredStore != nil {
			_ = restoredStore.Close()
		}
		finalOwnerBundle.Clear()
		cleanupComplete := true
		for index := len(createdFiles) - 1; index > 0; index-- {
			if err := removeOwnedFileIfPresent(createdFiles[index].path, createdFiles[index].info); err != nil {
				cleanupComplete = false
			}
		}
		if cleanupComplete && len(createdFiles) > 0 {
			if err := removeOwnedFileIfPresent(createdFiles[0].path, createdFiles[0].info); err != nil {
				cleanupComplete = false
			}
		}
		if cleanupComplete {
			removeCreatedDirectory(destination, destinationInfo)
		}
	}()

	pendingPath := filepath.Join(destination, restorePendingFilename)
	pendingInfo, err := writeRestorePending(pendingPath)
	if err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	createdFiles = append(createdFiles, ownedFile{path: pendingPath, info: pendingInfo})
	for _, name := range []string{databaseFilename, ownerEnvelopeFilename, recoveryEnvelopeFilename} {
		info, err := copyInstallationFile(filepath.Join(stage, name), filepath.Join(destination, name), maxRestoredDatabaseSize)
		if err != nil {
			return nil, "", BackupManifest{}, ErrInitialization
		}
		createdFiles = append(createdFiles, ownedFile{path: filepath.Join(destination, name), info: info})
	}
	if err := ctx.Err(); err != nil {
		return nil, "", BackupManifest{}, err
	}
	finalOwnerBundle, err = keyenvelope.Load(filepath.Join(destination, ownerEnvelopeFilename), options.NewOwnerPassphrase)
	if err != nil || !keyenvelope.Equal(finalOwnerBundle, keys) {
		finalOwnerBundle.Clear()
		return nil, "", BackupManifest{}, ErrInitialization
	}
	finalRecoveryBundle, err := keyenvelope.Load(filepath.Join(destination, recoveryEnvelopeFilename), recoveryCredential)
	if err != nil || !keyenvelope.Equal(finalRecoveryBundle, keys) {
		finalRecoveryBundle.Clear()
		return nil, "", BackupManifest{}, ErrInitialization
	}
	finalRecoveryBundle.Clear()
	restoredStore, err = storage.Open(ctx, filepath.Join(destination, databaseFilename), finalOwnerBundle.DatabaseKey[:])
	if err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	if _, err := restoredStore.SchemaVersion(ctx); err != nil {
		return nil, "", BackupManifest{}, ErrInitialization
	}
	if err := ctx.Err(); err != nil {
		return nil, "", BackupManifest{}, err
	}
	if err := removeOwnedFile(pendingPath, pendingInfo); err != nil {
		return nil, "", BackupManifest{}, ErrInstallationIncomplete
	}
	createdFiles = createdFiles[1:]

	vault := &Vault{
		directory: destination, state: StateUnlocked, store: restoredStore,
		bundle: finalOwnerBundle, replaceFile: replaceFile,
	}
	restoredStore = nil
	finalOwnerBundle = keyenvelope.Bundle{}
	committed = true
	return vault, recoveryCredential, manifest, nil
}

func verifyEnvelopeBundle(path, credential string, expected keyenvelope.Bundle) error {
	bundle, err := keyenvelope.Load(path, credential)
	if err != nil {
		return ErrInitialization
	}
	defer bundle.Clear()
	if !keyenvelope.Equal(bundle, expected) {
		return ErrInitialization
	}
	return nil
}

func validateRestoredInstallation(ctx context.Context, path string, key []byte) error {
	store, err := storage.Open(ctx, path, key)
	if err != nil {
		return err
	}
	_, schemaErr := store.SchemaVersion(ctx)
	closeErr := store.Close()
	if schemaErr != nil {
		return schemaErr
	}
	return closeErr
}

type ownedFile struct {
	path string
	info os.FileInfo
}

func writeRestorePending(path string) (os.FileInfo, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := writeAll(file, []byte("restore pending\n")); err != nil {
		_ = file.Close()
		removeCreatedFile(path, info)
		return nil, err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		removeCreatedFile(path, info)
		return nil, err
	}
	if err := file.Close(); err != nil {
		removeCreatedFile(path, info)
		return nil, err
	}
	return info, nil
}

func copyInstallationFile(sourcePath, destinationPath string, limit int64) (os.FileInfo, error) {
	pathInfo, err := os.Lstat(sourcePath)
	if err != nil || !pathInfo.Mode().IsRegular() || pathInfo.Mode()&os.ModeSymlink != 0 || pathInfo.Size() <= 0 || pathInfo.Size() > limit {
		return nil, ErrInvalidInstallation
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	openedInfo, err := source.Stat()
	if err != nil || !os.SameFile(pathInfo, openedInfo) {
		return nil, ErrInvalidInstallation
	}
	destination, err := os.OpenFile(destinationPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	createdInfo, err := destination.Stat()
	if err != nil {
		_ = destination.Close()
		return nil, err
	}
	cleanup := func() { removeCreatedFile(destinationPath, createdInfo) }
	written, err := io.Copy(destination, io.LimitReader(source, limit+1))
	if err != nil || written != openedInfo.Size() || written > limit {
		_ = destination.Close()
		cleanup()
		return nil, ErrInvalidInstallation
	}
	if err := destination.Sync(); err != nil {
		_ = destination.Close()
		cleanup()
		return nil, err
	}
	if err := destination.Close(); err != nil {
		cleanup()
		return nil, err
	}
	return createdInfo, nil
}

func removeOwnedFile(path string, createdInfo os.FileInfo) error {
	currentInfo, err := os.Lstat(path)
	if err != nil || !currentInfo.Mode().IsRegular() || currentInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(createdInfo, currentInfo) {
		return ErrInstallationIncomplete
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return nil
}

func removeOwnedFileIfPresent(path string, createdInfo os.FileInfo) error {
	currentInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !currentInfo.Mode().IsRegular() || currentInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(createdInfo, currentInfo) {
		return ErrInstallationIncomplete
	}
	return os.Remove(path)
}

func removeCreatedDirectory(path string, createdInfo os.FileInfo) {
	currentInfo, err := os.Lstat(path)
	if err == nil && currentInfo.IsDir() && currentInfo.Mode()&os.ModeSymlink == 0 && os.SameFile(createdInfo, currentInfo) {
		_ = os.Remove(path)
	}
}
