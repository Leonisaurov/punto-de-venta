// Package keyenvelope protects synthetic installation keys with the qualified
// age passphrase format. It does not provide production credential UX.
package keyenvelope

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"os"

	"filippo.io/age"
)

const (
	bundleVersion      = 1
	installationIDSize = 16
	databaseKeySize    = 32
	backupAuthKeySize  = 32
	payloadSize        = 1 + installationIDSize + databaseKeySize + backupAuthKeySize
	maxEnvelopeSize    = 64 * 1024
	maxPassphraseBytes = 1024
	scryptWorkFactor   = 16
)

var (
	ErrInvalidBundle   = errors.New("invalid key bundle")
	ErrInvalidEnvelope = errors.New("invalid or unauthenticated key envelope")
	ErrInvalidPassword = errors.New("invalid passphrase")
)

// Bundle contains random, installation-specific key material. Employee
// credentials and application sessions must never be placed in this value.
type Bundle struct {
	InstallationID          [installationIDSize]byte
	DatabaseKey             [databaseKeySize]byte
	BackupAuthenticationKey [backupAuthKeySize]byte
}

// Generate creates independent random installation identity, database, and
// backup-authentication keys using the operating-system CSPRNG.
func Generate() (Bundle, error) {
	var bundle Bundle
	if _, err := rand.Read(bundle.InstallationID[:]); err != nil {
		bundle.Clear()
		return Bundle{}, errors.New("generate installation identity")
	}
	if _, err := rand.Read(bundle.DatabaseKey[:]); err != nil {
		bundle.Clear()
		return Bundle{}, errors.New("generate database key")
	}
	if _, err := rand.Read(bundle.BackupAuthenticationKey[:]); err != nil {
		bundle.Clear()
		return Bundle{}, errors.New("generate backup authentication key")
	}
	return bundle, nil
}

// GenerateRecoveryCredential creates an independent 256-bit offline recovery
// secret using unpadded RFC 4648 Base32. Callers must protect the returned
// credential separately; it is never logged or persisted by this package.
func GenerateRecoveryCredential() (string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		clear(secret)
		return "", errors.New("generate offline recovery credential")
	}
	credential := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	clear(secret)
	return credential, nil
}

// Clear overwrites the key arrays held by bundle. Go does not guarantee that
// other copies or compiler/runtime temporaries are erased.
func (bundle *Bundle) Clear() {
	clear(bundle.InstallationID[:])
	clear(bundle.DatabaseKey[:])
	clear(bundle.BackupAuthenticationKey[:])
}

// Validate rejects empty key material before it is wrapped or used.
func Validate(bundle Bundle) error {
	if allZero(bundle.InstallationID[:]) || allZero(bundle.DatabaseKey[:]) || allZero(bundle.BackupAuthenticationKey[:]) {
		return ErrInvalidBundle
	}
	return nil
}

// Equal compares two bundles without data-dependent early exits.
func Equal(left, right Bundle) bool {
	leftBytes := encode(left)
	rightBytes := encode(right)
	defer clear(leftBytes)
	defer clear(rightBytes)
	return subtle.ConstantTimeCompare(leftBytes, rightBytes) == 1
}

// Seal encodes a fixed-size key bundle in the established age file format,
// protected by its passphrase recipient. The scrypt cost is fixed at 2^16 and
// decryption rejects higher work factors, bounding this operation to about
// 64 MiB of scrypt memory for the configured r=8 parameter.
func Seal(bundle Bundle, passphrase string) ([]byte, error) {
	if err := Validate(bundle); err != nil {
		return nil, err
	}
	if err := validatePassphrase(passphrase); err != nil {
		return nil, err
	}
	recipient, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return nil, ErrInvalidPassword
	}
	recipient.SetWorkFactor(scryptWorkFactor)

	payload := encode(bundle)
	defer clear(payload)
	var envelope bytes.Buffer
	writer, err := age.Encrypt(&envelope, recipient)
	if err != nil {
		return nil, errors.New("initialize authenticated key envelope")
	}
	if _, err := writer.Write(payload); err != nil {
		_ = writer.Close()
		return nil, errors.New("write authenticated key envelope")
	}
	if err := writer.Close(); err != nil {
		return nil, errors.New("finalize authenticated key envelope")
	}
	if envelope.Len() > maxEnvelopeSize {
		return nil, fmt.Errorf("%w: encoded envelope exceeds size limit", ErrInvalidEnvelope)
	}
	return bytes.Clone(envelope.Bytes()), nil
}

// Open authenticates and decodes a bounded age envelope. It never creates or
// replaces key material when the envelope is malformed or the passphrase is wrong.
func Open(envelope []byte, passphrase string) (Bundle, error) {
	if len(envelope) == 0 || len(envelope) > maxEnvelopeSize {
		return Bundle{}, ErrInvalidEnvelope
	}
	if err := validatePassphrase(passphrase); err != nil {
		return Bundle{}, err
	}
	identity, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return Bundle{}, ErrInvalidPassword
	}
	identity.SetMaxWorkFactor(scryptWorkFactor)
	reader, err := age.Decrypt(bytes.NewReader(envelope), identity)
	if err != nil {
		return Bundle{}, ErrInvalidEnvelope
	}
	payload, err := io.ReadAll(io.LimitReader(reader, payloadSize+1))
	defer clear(payload)
	if err != nil || len(payload) != payloadSize {
		return Bundle{}, ErrInvalidEnvelope
	}
	bundle, err := decode(payload)
	if err != nil {
		return Bundle{}, ErrInvalidEnvelope
	}
	return bundle, nil
}

// ChangePassphrase unwraps and rewraps the same random keys. It does not
// re-encrypt SQLite pages; an independent recovery envelope remains valid.
func ChangePassphrase(envelope []byte, oldPassphrase, newPassphrase string) ([]byte, error) {
	bundle, err := Open(envelope, oldPassphrase)
	if err != nil {
		return nil, err
	}
	defer bundle.Clear()
	return Seal(bundle, newPassphrase)
}

// StoreNew writes a protected envelope only if path does not already exist.
// It uses restrictive permissions where supported and never removes a path
// unless it can identify the file created by this call.
func StoreNew(path string, bundle Bundle, passphrase string) error {
	envelope, err := Seal(bundle, passphrase)
	if err != nil {
		return err
	}
	defer clear(envelope)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errors.New("create new protected key envelope")
	}
	createdInfo, statErr := file.Stat()
	if statErr != nil {
		_ = file.Close()
		return errors.New("inspect new protected key envelope")
	}
	cleanup := func() { removeCreatedFile(path, createdInfo) }
	if err := writeAll(file, envelope); err != nil {
		_ = file.Close()
		cleanup()
		return errors.New("write protected key envelope")
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		cleanup()
		return errors.New("flush protected key envelope")
	}
	if err := file.Close(); err != nil {
		cleanup()
		return errors.New("close protected key envelope")
	}
	return nil
}

// Load reads a bounded, regular envelope file and authenticates it. Missing or
// invalid recovery material is returned as an error without creating a file.
func Load(path, passphrase string) (Bundle, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > maxEnvelopeSize {
		return Bundle{}, ErrInvalidEnvelope
	}
	file, err := os.Open(path)
	if err != nil {
		return Bundle{}, ErrInvalidEnvelope
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return Bundle{}, ErrInvalidEnvelope
	}
	envelope, err := io.ReadAll(io.LimitReader(file, maxEnvelopeSize+1))
	defer clear(envelope)
	if err != nil || int64(len(envelope)) != info.Size() || len(envelope) > maxEnvelopeSize {
		return Bundle{}, ErrInvalidEnvelope
	}
	return Open(envelope, passphrase)
}

func validatePassphrase(passphrase string) error {
	if len(passphrase) == 0 || len(passphrase) > maxPassphraseBytes {
		return ErrInvalidPassword
	}
	return nil
}

func encode(bundle Bundle) []byte {
	payload := make([]byte, payloadSize)
	payload[0] = bundleVersion
	offset := 1
	copy(payload[offset:], bundle.InstallationID[:])
	offset += installationIDSize
	copy(payload[offset:], bundle.DatabaseKey[:])
	offset += databaseKeySize
	copy(payload[offset:], bundle.BackupAuthenticationKey[:])
	return payload
}

func decode(payload []byte) (Bundle, error) {
	if len(payload) != payloadSize || payload[0] != bundleVersion {
		return Bundle{}, ErrInvalidEnvelope
	}
	var bundle Bundle
	offset := 1
	copy(bundle.InstallationID[:], payload[offset:offset+installationIDSize])
	offset += installationIDSize
	copy(bundle.DatabaseKey[:], payload[offset:offset+databaseKeySize])
	offset += databaseKeySize
	copy(bundle.BackupAuthenticationKey[:], payload[offset:])
	if err := Validate(bundle); err != nil {
		bundle.Clear()
		return Bundle{}, err
	}
	return bundle, nil
}

func writeAll(file *os.File, data []byte) error {
	for len(data) > 0 {
		written, err := file.Write(data)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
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

func allZero(value []byte) bool {
	var combined byte
	for _, current := range value {
		combined |= current
	}
	return combined == 0
}
