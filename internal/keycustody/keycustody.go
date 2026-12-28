// Package keycustody binds the qualified portable key envelopes to the
// synthetic-only encrypted storage boundary. It is not connected to the app.
package keycustody

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/Leonisaurov/punto-de-venta/internal/keyenvelope"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

const (
	databaseFilename         = "database.sqlite"
	ownerEnvelopeFilename    = "owner.age"
	recoveryEnvelopeFilename = "recovery.age"
	restorePendingFilename   = ".pvd-restore-pending"
)

var (
	ErrInvalidInstallation    = errors.New("key-custody installation is invalid")
	ErrInstallationMissing    = errors.New("key-custody installation does not exist")
	ErrInstallationExists     = errors.New("key-custody installation already exists")
	ErrInstallationIncomplete = errors.New("key-custody installation restore is incomplete")
	ErrInitialization         = errors.New("key-custody initialization failed; partial files may remain")
	ErrLocked                 = errors.New("key-custody installation is locked")
	ErrAlreadyUnlocked        = errors.New("key-custody installation is already unlocked")
	ErrOwnerUnlock            = errors.New("owner unlock failed")
	ErrRecoveryFailed         = errors.New("offline recovery failed")
	ErrInvalidPassphrase      = errors.New("owner passphrase is invalid")
	ErrEnvelopeUpdate         = errors.New("owner envelope update failed; use the existing recovery path")
	ErrInvalidCallback        = errors.New("storage callback is required")
	ErrClose                  = errors.New("key-custody storage close failed")
)

// State identifies whether the database key is currently available to this
// process. It does not imply operating-system memory erasure when locked.
type State uint8

const (
	StateLocked State = iota
	StateUnlocked
)

func (state State) String() string {
	if state == StateUnlocked {
		return "unlocked"
	}
	return "locked"
}

// Vault owns the storage handle and key bundle for one installation. It is an
// isolated integration fixture, not production key UX or live application state.
type Vault struct {
	mu          sync.Mutex
	directory   string
	state       State
	store       *storage.Store
	bundle      keyenvelope.Bundle
	replaceFile func(string, string) error
}

// Initialize exclusively creates a synthetic encrypted installation and
// returns its independent recovery credential once. Existing directories are
// never reused or regenerated; interrupted initialization requires explicit
// recovery or manual handling and is never silently replaced.
func Initialize(ctx context.Context, directory, ownerPassphrase string) (*Vault, string, error) {
	if err := validateContext(ctx); err != nil {
		return nil, "", err
	}
	absolute, err := installationPath(directory)
	if err != nil {
		return nil, "", err
	}
	parentInfo, err := os.Stat(filepath.Dir(absolute))
	if err != nil || !parentInfo.IsDir() {
		return nil, "", ErrInvalidInstallation
	}
	if _, err := os.Lstat(absolute); err == nil {
		return nil, "", ErrInstallationExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", ErrInvalidInstallation
	}

	bundle, err := keyenvelope.Generate()
	if err != nil {
		return nil, "", ErrInitialization
	}
	defer bundle.Clear()
	recoveryCredential, err := keyenvelope.GenerateRecoveryCredential()
	if err != nil {
		return nil, "", ErrInitialization
	}
	ownerEnvelope, err := keyenvelope.Seal(bundle, ownerPassphrase)
	if err != nil {
		if errors.Is(err, keyenvelope.ErrInvalidPassword) {
			return nil, "", ErrInvalidPassphrase
		}
		return nil, "", ErrInitialization
	}
	defer clear(ownerEnvelope)
	recoveryEnvelope, err := keyenvelope.Seal(bundle, recoveryCredential)
	if err != nil {
		return nil, "", ErrInitialization
	}
	defer clear(recoveryEnvelope)
	if err := validateContext(ctx); err != nil {
		return nil, "", err
	}

	if err := os.Mkdir(absolute, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, "", ErrInstallationExists
		}
		return nil, "", ErrInitialization
	}

	store, err := storage.Create(ctx, filepath.Join(absolute, databaseFilename), bundle.DatabaseKey[:])
	if err != nil {
		return nil, "", ErrInitialization
	}
	ownerPath := filepath.Join(absolute, ownerEnvelopeFilename)
	if err := storeNewEnvelopeBytes(ownerPath, ownerEnvelope); err != nil {
		_ = store.Close()
		return nil, "", ErrInitialization
	}
	recoveryPath := filepath.Join(absolute, recoveryEnvelopeFilename)
	if err := storeNewEnvelopeBytes(recoveryPath, recoveryEnvelope); err != nil {
		_ = store.Close()
		return nil, "", ErrInitialization
	}
	return &Vault{
		directory:   absolute,
		state:       StateUnlocked,
		store:       store,
		bundle:      bundle,
		replaceFile: replaceFile,
	}, recoveryCredential, nil
}

// Open returns an existing installation in the explicit locked state. It
// neither creates a database nor repairs, replaces, or unwraps any envelope.
func Open(directory string) (*Vault, error) {
	absolute, err := installationPath(directory)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(absolute)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrInstallationMissing
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrInvalidInstallation
	}
	if _, err := os.Lstat(filepath.Join(absolute, restorePendingFilename)); err == nil {
		return nil, ErrInstallationIncomplete
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, ErrInvalidInstallation
	}
	return &Vault{directory: absolute, state: StateLocked, replaceFile: replaceFile}, nil
}

// State reports whether this Vault currently owns an open encrypted store.
func (vault *Vault) State() State {
	if vault == nil {
		return StateLocked
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	return vault.state
}

// UnlockOwner authenticates the existing owner envelope and then opens the
// existing encrypted database. Any failure leaves the Vault locked and does
// not create or replace files.
func (vault *Vault) UnlockOwner(ctx context.Context, passphrase string) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if vault == nil {
		return ErrLocked
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.state == StateUnlocked {
		return ErrAlreadyUnlocked
	}
	bundle, err := keyenvelope.Load(filepath.Join(vault.directory, ownerEnvelopeFilename), passphrase)
	if err != nil {
		return ErrOwnerUnlock
	}
	defer bundle.Clear()
	store, err := storage.Open(ctx, filepath.Join(vault.directory, databaseFilename), bundle.DatabaseKey[:])
	if err != nil {
		return ErrOwnerUnlock
	}
	vault.bundle = bundle
	vault.store = store
	vault.state = StateUnlocked
	return nil
}

// Recover unlocks an existing database with the independent offline recovery
// credential, establishes a new owner envelope, and enters the unlocked state.
// It never creates or replaces the database. An invalid/mismatched recovery
// bundle leaves all existing files untouched.
func (vault *Vault) Recover(ctx context.Context, recoveryCredential, newOwnerPassphrase string) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if vault == nil {
		return ErrLocked
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.state == StateUnlocked {
		return ErrAlreadyUnlocked
	}
	bundle, err := keyenvelope.Load(filepath.Join(vault.directory, recoveryEnvelopeFilename), recoveryCredential)
	if err != nil {
		return ErrRecoveryFailed
	}
	defer bundle.Clear()
	ownerEnvelope, err := keyenvelope.Seal(bundle, newOwnerPassphrase)
	if err != nil {
		if errors.Is(err, keyenvelope.ErrInvalidPassword) {
			return ErrInvalidPassphrase
		}
		return ErrRecoveryFailed
	}
	defer clear(ownerEnvelope)
	store, err := storage.Open(ctx, filepath.Join(vault.directory, databaseFilename), bundle.DatabaseKey[:])
	if err != nil {
		return ErrRecoveryFailed
	}
	if err := vault.persistOwnerEnvelope(ownerEnvelope); err != nil {
		_ = store.Close()
		return ErrEnvelopeUpdate
	}
	vault.bundle = bundle
	vault.store = store
	vault.state = StateUnlocked
	return nil
}

// ChangePassphrase verifies the existing owner envelope, then rewraps the same
// key bundle. The encrypted database and recovery envelope are not rewritten.
func (vault *Vault) ChangePassphrase(currentPassphrase, newPassphrase string) error {
	if vault == nil {
		return ErrLocked
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.state != StateUnlocked || vault.store == nil {
		return ErrLocked
	}
	currentBundle, err := keyenvelope.Load(filepath.Join(vault.directory, ownerEnvelopeFilename), currentPassphrase)
	if err != nil {
		return ErrOwnerUnlock
	}
	defer currentBundle.Clear()
	if !keyenvelope.Equal(currentBundle, vault.bundle) {
		return ErrOwnerUnlock
	}
	newEnvelope, err := keyenvelope.Seal(vault.bundle, newPassphrase)
	if err != nil {
		if errors.Is(err, keyenvelope.ErrInvalidPassword) {
			return ErrInvalidPassphrase
		}
		return ErrEnvelopeUpdate
	}
	defer clear(newEnvelope)
	if err := vault.persistOwnerEnvelope(newEnvelope); err != nil {
		return ErrEnvelopeUpdate
	}
	return nil
}

// WithStore provides a temporary, serialized view of the owned encrypted
// storage handle. Callers must not retain the pointer after the callback.
func (vault *Vault) WithStore(callback func(*storage.Store) error) error {
	if callback == nil {
		return ErrInvalidCallback
	}
	if vault == nil {
		return ErrLocked
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.state != StateUnlocked || vault.store == nil {
		return ErrLocked
	}
	return callback(vault.store)
}

// InstallationID returns the stable, non-secret installation binding while
// unlocked. It is an identifier only, not a credential or key accessor.
func (vault *Vault) InstallationID() (string, error) {
	if vault == nil {
		return "", ErrLocked
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.state != StateUnlocked || vault.store == nil {
		return "", ErrLocked
	}
	return hex.EncodeToString(vault.bundle.InstallationID[:]), nil
}

// Lock closes the owned store and clears the bundle arrays held by Vault.
// This does not guarantee erasure of compiler, runtime, or OS memory copies.
func (vault *Vault) Lock() error {
	if vault == nil {
		return nil
	}
	vault.mu.Lock()
	defer vault.mu.Unlock()
	if vault.state == StateLocked {
		return nil
	}
	store := vault.store
	vault.store = nil
	vault.bundle.Clear()
	vault.state = StateLocked
	if store == nil || store.Close() != nil {
		return ErrClose
	}
	return nil
}

// Close is an alias for Lock and is safe to call more than once.
func (vault *Vault) Close() error {
	return vault.Lock()
}

func (vault *Vault) persistOwnerEnvelope(envelope []byte) error {
	path := filepath.Join(vault.directory, ownerEnvelopeFilename)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return storeNewEnvelopeBytes(path, envelope)
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return ErrEnvelopeUpdate
	}
	file, err := os.CreateTemp(vault.directory, ".owner-envelope-*")
	if err != nil {
		return ErrEnvelopeUpdate
	}
	tempPath := file.Name()
	tempInfo, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return ErrEnvelopeUpdate
	}
	defer removeCreatedFile(tempPath, tempInfo)
	if err := file.Chmod(0o600); err != nil || writeAll(file, envelope) != nil || file.Sync() != nil {
		_ = file.Close()
		return ErrEnvelopeUpdate
	}
	if err := file.Close(); err != nil {
		return ErrEnvelopeUpdate
	}
	currentInfo, err := os.Lstat(path)
	if err != nil || !currentInfo.Mode().IsRegular() || currentInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(info, currentInfo) {
		return ErrEnvelopeUpdate
	}
	if vault.replaceFile == nil || vault.replaceFile(tempPath, path) != nil {
		return ErrEnvelopeUpdate
	}
	return nil
}

func storeNewEnvelopeBytes(path string, envelope []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ErrEnvelopeUpdate
	}
	createdInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return ErrEnvelopeUpdate
	}
	cleanup := func() { removeCreatedFile(path, createdInfo) }
	if err := file.Chmod(0o600); err != nil || writeAll(file, envelope) != nil || file.Sync() != nil {
		_ = file.Close()
		cleanup()
		return ErrEnvelopeUpdate
	}
	if err := file.Close(); err != nil {
		cleanup()
		return ErrEnvelopeUpdate
	}
	return nil
}

func writeAll(file *os.File, data []byte) error {
	for len(data) > 0 {
		written, err := file.Write(data)
		if err != nil {
			return err
		}
		if written == 0 {
			return errors.New("short envelope write")
		}
		data = data[written:]
	}
	return nil
}

func removeCreatedFile(path string, createdInfo os.FileInfo) {
	currentInfo, err := os.Lstat(path)
	if err == nil && currentInfo.Mode().IsRegular() && os.SameFile(createdInfo, currentInfo) {
		_ = os.Remove(path)
	}
}

func installationPath(directory string) (string, error) {
	if directory == "" {
		return "", ErrInvalidInstallation
	}
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return "", ErrInvalidInstallation
	}
	return absolute, nil
}

func validateContext(ctx context.Context) error {
	if ctx == nil {
		return storage.ErrInvalidContext
	}
	return ctx.Err()
}
