// Package backup provides the synthetic-only authenticated backup format
// previously qualified in the isolated SQLite encryption experiment.
package backup

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	sqlite3 "github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/vfs/adiantum"

	"github.com/Leonisaurov/punto-de-venta/internal/keyenvelope"
)

const (
	manifestName         = "manifest.json"
	databaseName         = "database.sqlite"
	ownerEnvelopeName    = "owner.age"
	recoveryEnvelopeName = "recovery.age"
	manifestVersion      = 1
	maxManifestSize      = 64 * 1024
	maxDatabaseSize      = 64 * 1024 * 1024
	maxEnvelopeSize      = 64 * 1024
)

var (
	ErrInvalidBackup        = errors.New("invalid or unauthenticated backup")
	ErrDestinationExists    = errors.New("backup or restore destination already exists")
	ErrConfirmationRequired = errors.New("explicit backup confirmation required")
	ErrReconciliationNeeded = errors.New("older backup requires owner reconciliation")
)

// Manifest contains authenticated, non-secret backup identity and freshness
// metadata. Its sequence does not independently prevent offline rollback.
type Manifest struct {
	Version                int       `json:"version"`
	InstallationID         string    `json:"installation_id"`
	BackupID               string    `json:"backup_id"`
	Sequence               uint64    `json:"sequence"`
	CreatedAt              time.Time `json:"created_at"`
	DatabaseSize           int64     `json:"database_size"`
	DatabaseSHA256         string    `json:"database_sha256"`
	OwnerEnvelopeSHA256    string    `json:"owner_envelope_sha256"`
	RecoveryEnvelopeSHA256 string    `json:"recovery_envelope_sha256"`
	MAC                    string    `json:"hmac_sha256"`
}

type CreateOptions struct {
	SourcePath         string
	DestinationDir     string
	InstallationKeys   keyenvelope.Bundle
	OwnerPassphrase    string
	RecoveryPassphrase string
	Sequence           uint64
	CreatedAt          time.Time
}

type RestoreConfirmation struct {
	Confirmed                 bool
	BackupID                  string
	Sequence                  uint64
	HighestKnownSequence      uint64
	ReconciledThroughSequence uint64
}

type RestoreOptions struct {
	BackupDir       string
	Passphrase      string
	DestinationPath string
	Confirmation    RestoreConfirmation
}

// Create writes an encrypted SQLite online backup and authenticated manifest
// into a new directory. Existing backup directories are never replaced.
func Create(ctx context.Context, options CreateOptions) (Manifest, error) {
	defer options.InstallationKeys.Clear()
	if ctx == nil {
		return Manifest{}, errors.New("backup context is required")
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	if options.SourcePath == "" || options.DestinationDir == "" || options.Sequence == 0 ||
		options.OwnerPassphrase == options.RecoveryPassphrase ||
		keyenvelope.Validate(options.InstallationKeys) != nil {
		return Manifest{}, ErrInvalidBackup
	}
	sourceInfo, err := os.Lstat(options.SourcePath)
	if err != nil || !sourceInfo.Mode().IsRegular() || sourceInfo.Mode()&os.ModeSymlink != 0 || sourceInfo.Size() <= 0 {
		return Manifest{}, errors.New("source database is unavailable")
	}
	destination, err := filepath.Abs(options.DestinationDir)
	if err != nil {
		return Manifest{}, errors.New("resolve backup destination")
	}
	if _, err := os.Lstat(destination); err == nil {
		return Manifest{}, ErrDestinationExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return Manifest{}, errors.New("inspect backup destination")
	}
	parent := filepath.Dir(destination)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return Manifest{}, errors.New("backup destination parent is unavailable")
	}
	stage, err := os.MkdirTemp(parent, ".pvd-backup-stage-")
	if err != nil {
		return Manifest{}, errors.New("create private backup staging directory")
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0o700); err != nil {
		return Manifest{}, errors.New("restrict backup staging directory")
	}

	backupKeys := keyenvelope.Bundle{
		InstallationID:          options.InstallationKeys.InstallationID,
		BackupAuthenticationKey: options.InstallationKeys.BackupAuthenticationKey,
	}
	if _, err := rand.Read(backupKeys.DatabaseKey[:]); err != nil {
		backupKeys.Clear()
		return Manifest{}, errors.New("generate backup database key")
	}
	defer backupKeys.Clear()

	if err := onlineBackup(ctx, options.SourcePath, options.InstallationKeys.DatabaseKey[:], filepath.Join(stage, databaseName), backupKeys.DatabaseKey[:]); err != nil {
		return Manifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}

	ownerEnvelope, err := keyenvelope.Seal(backupKeys, options.OwnerPassphrase)
	if err != nil {
		return Manifest{}, errors.New("protect backup keys with owner passphrase")
	}
	defer clear(ownerEnvelope)
	recoveryEnvelope, err := keyenvelope.Seal(backupKeys, options.RecoveryPassphrase)
	if err != nil {
		return Manifest{}, errors.New("protect backup keys with recovery credential")
	}
	defer clear(recoveryEnvelope)
	ownerPath := filepath.Join(stage, ownerEnvelopeName)
	recoveryPath := filepath.Join(stage, recoveryEnvelopeName)
	if err := writeNewFile(ownerPath, ownerEnvelope); err != nil {
		return Manifest{}, errors.New("write owner backup envelope")
	}
	if err := writeNewFile(recoveryPath, recoveryEnvelope); err != nil {
		return Manifest{}, errors.New("write recovery backup envelope")
	}
	databasePath := filepath.Join(stage, databaseName)
	databaseSize, databaseHash, err := hashFile(databasePath, maxDatabaseSize)
	if err != nil {
		return Manifest{}, errors.New("measure encrypted database backup")
	}
	_, ownerHash, err := hashFile(ownerPath, maxEnvelopeSize)
	if err != nil {
		return Manifest{}, errors.New("measure owner backup envelope")
	}
	_, recoveryHash, err := hashFile(recoveryPath, maxEnvelopeSize)
	if err != nil {
		return Manifest{}, errors.New("measure recovery backup envelope")
	}

	backupID := make([]byte, 16)
	if _, err := rand.Read(backupID); err != nil {
		return Manifest{}, errors.New("generate backup identifier")
	}
	createdAt := options.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	manifest := Manifest{
		Version:                manifestVersion,
		InstallationID:         hex.EncodeToString(backupKeys.InstallationID[:]),
		BackupID:               hex.EncodeToString(backupID),
		Sequence:               options.Sequence,
		CreatedAt:              createdAt.UTC().Round(0),
		DatabaseSize:           databaseSize,
		DatabaseSHA256:         hex.EncodeToString(databaseHash[:]),
		OwnerEnvelopeSHA256:    hex.EncodeToString(ownerHash[:]),
		RecoveryEnvelopeSHA256: hex.EncodeToString(recoveryHash[:]),
	}
	manifest.MAC, err = authenticateManifest(manifest, backupKeys.BackupAuthenticationKey[:])
	if err != nil {
		return Manifest{}, errors.New("authenticate backup manifest")
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return Manifest{}, errors.New("encode backup manifest")
	}
	if err := writeNewFile(filepath.Join(stage, manifestName), manifestBytes); err != nil {
		return Manifest{}, errors.New("write authenticated backup manifest")
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, err
	}
	if err := publishDirectory(stage, destination); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// Inspect authenticates backup metadata and all covered artifact digests,
// returning the age and sequence that must be shown before a restore decision.
func Inspect(directory, passphrase string) (Manifest, error) {
	verified, err := loadVerified(directory, passphrase)
	if err != nil {
		return Manifest{}, err
	}
	defer verified.keys.Clear()
	return verified.manifest, nil
}

// Restore authenticates the selected backup, requires explicit owner
// confirmation and reconciliation, and creates a fresh encrypted database.
// The caller must protect returned fresh keys before publishing an installation.
func Restore(ctx context.Context, options RestoreOptions) (keyenvelope.Bundle, Manifest, error) {
	if ctx == nil {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("restore context is required")
	}
	if err := ctx.Err(); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, err
	}
	destination, err := filepath.Abs(options.DestinationPath)
	if err != nil || options.DestinationPath == "" {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("invalid restore destination")
	}
	if _, err := os.Lstat(destination); err == nil {
		return keyenvelope.Bundle{}, Manifest{}, ErrDestinationExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("inspect restore destination")
	}
	parent := filepath.Dir(destination)
	parentInfo, err := os.Stat(parent)
	if err != nil || !parentInfo.IsDir() {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("restore destination parent is unavailable")
	}

	verified, err := loadVerified(options.BackupDir, options.Passphrase)
	if err != nil {
		return keyenvelope.Bundle{}, Manifest{}, err
	}
	defer verified.keys.Clear()
	confirmation := options.Confirmation
	if !confirmation.Confirmed || confirmation.BackupID != verified.manifest.BackupID || confirmation.Sequence != verified.manifest.Sequence {
		return keyenvelope.Bundle{}, Manifest{}, ErrConfirmationRequired
	}
	if confirmation.HighestKnownSequence > verified.manifest.Sequence && confirmation.ReconciledThroughSequence < confirmation.HighestKnownSequence {
		return keyenvelope.Bundle{}, Manifest{}, ErrReconciliationNeeded
	}
	if err := ctx.Err(); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, err
	}

	stage, err := os.MkdirTemp(parent, ".pvd-restore-stage-")
	if err != nil {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("create private restore staging directory")
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0o700); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("restrict restore staging directory")
	}
	verifiedDatabase := filepath.Join(stage, "verified-backup.sqlite")
	if _, err := copyFileExclusive(verified.databasePath, verifiedDatabase); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, ErrInvalidBackup
	}
	verifiedSize, verifiedHash, err := hashFile(verifiedDatabase, maxDatabaseSize)
	if err != nil || verifiedSize != verified.manifest.DatabaseSize || !equalHexDigest(verified.manifest.DatabaseSHA256, verifiedHash[:]) {
		return keyenvelope.Bundle{}, Manifest{}, ErrInvalidBackup
	}
	stageDatabase := filepath.Join(stage, databaseName)
	newKeys, err := keyenvelope.Generate()
	if err != nil {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("generate fresh installation keys")
	}
	keepKeys := false
	defer func() {
		if !keepKeys {
			newKeys.Clear()
		}
	}()
	if err := onlineRestore(ctx, verifiedDatabase, verified.keys.DatabaseKey[:], stageDatabase, newKeys.DatabaseKey[:]); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, err
	}
	if err := validateRestoredDatabase(ctx, stageDatabase, newKeys.DatabaseKey[:]); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, err
	}
	if _, err := copyFileExclusive(stageDatabase, destination); err != nil {
		return keyenvelope.Bundle{}, Manifest{}, errors.New("publish restored database without replacing existing data")
	}
	keepKeys = true
	return newKeys, verified.manifest, nil
}

type verifiedBackup struct {
	manifest     Manifest
	keys         keyenvelope.Bundle
	databasePath string
}

type unsignedManifest struct {
	Version                int       `json:"version"`
	InstallationID         string    `json:"installation_id"`
	BackupID               string    `json:"backup_id"`
	Sequence               uint64    `json:"sequence"`
	CreatedAt              time.Time `json:"created_at"`
	DatabaseSize           int64     `json:"database_size"`
	DatabaseSHA256         string    `json:"database_sha256"`
	OwnerEnvelopeSHA256    string    `json:"owner_envelope_sha256"`
	RecoveryEnvelopeSHA256 string    `json:"recovery_envelope_sha256"`
}

func loadVerified(directory, passphrase string) (verifiedBackup, error) {
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return verifiedBackup{}, ErrInvalidBackup
	}
	manifestBytes, err := readRegularFile(filepath.Join(directory, manifestName), maxManifestSize)
	if err != nil {
		return verifiedBackup{}, ErrInvalidBackup
	}
	manifest, err := decodeManifest(manifestBytes)
	if err != nil || validateManifest(manifest) != nil {
		return verifiedBackup{}, ErrInvalidBackup
	}
	databasePath := filepath.Join(directory, databaseName)
	databaseSize, databaseHash, err := hashFile(databasePath, maxDatabaseSize)
	if err != nil || databaseSize != manifest.DatabaseSize || !equalHexDigest(manifest.DatabaseSHA256, databaseHash[:]) {
		return verifiedBackup{}, ErrInvalidBackup
	}
	ownerPath := filepath.Join(directory, ownerEnvelopeName)
	ownerEnvelope, err := readRegularFile(ownerPath, maxEnvelopeSize)
	if err != nil || !fileHashMatches(ownerEnvelope, manifest.OwnerEnvelopeSHA256) {
		return verifiedBackup{}, ErrInvalidBackup
	}
	recoveryPath := filepath.Join(directory, recoveryEnvelopeName)
	recoveryEnvelope, err := readRegularFile(recoveryPath, maxEnvelopeSize)
	if err != nil || !fileHashMatches(recoveryEnvelope, manifest.RecoveryEnvelopeSHA256) {
		return verifiedBackup{}, ErrInvalidBackup
	}
	keys, err := keyenvelope.Open(ownerEnvelope, passphrase)
	if err != nil {
		keys, err = keyenvelope.Open(recoveryEnvelope, passphrase)
		if err != nil {
			return verifiedBackup{}, ErrInvalidBackup
		}
	}
	installationID, _ := hex.DecodeString(manifest.InstallationID)
	if !bytes.Equal(installationID, keys.InstallationID[:]) || !verifyManifest(manifest, keys.BackupAuthenticationKey[:]) {
		keys.Clear()
		return verifiedBackup{}, ErrInvalidBackup
	}
	return verifiedBackup{manifest: manifest, keys: keys, databasePath: databasePath}, nil
}

func onlineBackup(ctx context.Context, sourcePath string, sourceKey []byte, destinationPath string, destinationKey []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sourceName, err := dataSourceName(sourcePath, sourceKey, "rw")
	if err != nil {
		return errors.New("resolve encrypted SQLite source")
	}
	destinationName, err := dataSourceName(destinationPath, destinationKey, "rwc")
	if err != nil {
		return errors.New("resolve encrypted SQLite backup destination")
	}
	source, err := sqlite3.Open(sourceName)
	if err != nil {
		return errors.New("open source for SQLite online backup")
	}
	backupErr := source.Backup("main", destinationName)
	closeErr := source.Close()
	if backupErr != nil || closeErr != nil {
		return errors.New("SQLite encrypted online backup failed")
	}
	return ctx.Err()
}

func onlineRestore(ctx context.Context, sourcePath string, sourceKey []byte, destinationPath string, destinationKey []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	destinationName, err := dataSourceName(destinationPath, destinationKey, "rwc")
	if err != nil {
		return errors.New("resolve encrypted SQLite restore destination")
	}
	sourceName, err := dataSourceName(sourcePath, sourceKey, "ro")
	if err != nil {
		return errors.New("resolve encrypted SQLite restore source")
	}
	destination, err := sqlite3.Open(destinationName)
	if err != nil {
		return errors.New("open fresh encrypted SQLite restore destination")
	}
	if err := destination.Restore("main", sourceName); err != nil {
		_ = destination.Close()
		return errors.New("SQLite encrypted online restore failed")
	}
	if err := destination.Close(); err != nil {
		return errors.New("close SQLite encrypted restore destination")
	}
	return ctx.Err()
}

func validateRestoredDatabase(parent context.Context, path string, key []byte) error {
	dsn, err := dataSourceName(path, key, "rw")
	if err != nil {
		return errors.New("resolve restored encrypted database")
	}
	database, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return errors.New("open restored database for structural validation")
	}
	defer database.Close()
	database.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	var result string
	if err := database.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil || result != "ok" {
		return errors.New("restored database failed SQLite integrity_check")
	}
	return ctx.Err()
}

func decodeManifest(contents []byte) (Manifest, error) {
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Manifest{}, errors.New("trailing manifest data")
	}
	return manifest, nil
}

func validateManifest(manifest Manifest) error {
	if manifest.Version != manifestVersion || manifest.Sequence == 0 || manifest.CreatedAt.IsZero() || manifest.DatabaseSize <= 0 || manifest.DatabaseSize > maxDatabaseSize {
		return ErrInvalidBackup
	}
	for _, value := range []struct {
		text  string
		bytes int
	}{
		{manifest.InstallationID, 16}, {manifest.BackupID, 16},
		{manifest.DatabaseSHA256, sha256.Size}, {manifest.OwnerEnvelopeSHA256, sha256.Size},
		{manifest.RecoveryEnvelopeSHA256, sha256.Size}, {manifest.MAC, sha256.Size},
	} {
		decoded, err := hex.DecodeString(value.text)
		if err != nil || len(decoded) != value.bytes {
			return ErrInvalidBackup
		}
	}
	return nil
}

func authenticateManifest(manifest Manifest, key []byte) (string, error) {
	unsigned := unsignedManifest{
		Version: manifest.Version, InstallationID: manifest.InstallationID, BackupID: manifest.BackupID,
		Sequence: manifest.Sequence, CreatedAt: manifest.CreatedAt, DatabaseSize: manifest.DatabaseSize,
		DatabaseSHA256: manifest.DatabaseSHA256, OwnerEnvelopeSHA256: manifest.OwnerEnvelopeSHA256,
		RecoveryEnvelopeSHA256: manifest.RecoveryEnvelopeSHA256,
	}
	contents, err := json.Marshal(unsigned)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	if _, err := mac.Write(contents); err != nil {
		return "", err
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func verifyManifest(manifest Manifest, key []byte) bool {
	got, err := authenticateManifest(manifest, key)
	if err != nil {
		return false
	}
	gotBytes, gotErr := hex.DecodeString(got)
	wantBytes, wantErr := hex.DecodeString(manifest.MAC)
	return gotErr == nil && wantErr == nil && hmac.Equal(gotBytes, wantBytes)
}

func hashFile(path string, limit int64) (int64, [sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	pathInfo, err := os.Lstat(path)
	if err != nil || !pathInfo.Mode().IsRegular() || pathInfo.Mode()&os.ModeSymlink != 0 {
		return 0, digest, ErrInvalidBackup
	}
	file, err := os.Open(path)
	if err != nil {
		return 0, digest, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(pathInfo, info) || info.Size() <= 0 || info.Size() > limit {
		return 0, digest, ErrInvalidBackup
	}
	hash := sha256.New()
	written, err := io.Copy(hash, io.LimitReader(file, limit+1))
	if err != nil || written != info.Size() || written > limit {
		return 0, digest, ErrInvalidBackup
	}
	copy(digest[:], hash.Sum(nil))
	return written, digest, nil
}

func readRegularFile(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > limit {
		return nil, ErrInvalidBackup
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return nil, ErrInvalidBackup
	}
	contents, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(contents)) != info.Size() || int64(len(contents)) > limit {
		return nil, ErrInvalidBackup
	}
	return contents, nil
}

func fileHashMatches(contents []byte, expected string) bool {
	digest := sha256.Sum256(contents)
	return equalHexDigest(expected, digest[:])
}

func equalHexDigest(expected string, actual []byte) bool {
	decoded, err := hex.DecodeString(expected)
	return err == nil && len(decoded) == len(actual) && hmac.Equal(decoded, actual)
}

func writeNewFile(path string, contents []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	createdInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	cleanup := func() { removeCreatedFile(path, createdInfo) }
	if err := writeAll(file, contents); err != nil {
		_ = file.Close()
		cleanup()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		cleanup()
		return err
	}
	if err := file.Close(); err != nil {
		cleanup()
		return err
	}
	return nil
}

func publishDirectory(stage, destination string) error {
	if err := os.Mkdir(destination, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ErrDestinationExists
		}
		return errors.New("reserve new backup directory")
	}
	destinationInfo, err := os.Lstat(destination)
	if err != nil || !destinationInfo.IsDir() || destinationInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("inspect reserved backup directory")
	}
	created := make([]struct {
		path string
		info os.FileInfo
	}, 0, 4)
	committed := false
	defer func() {
		if committed {
			return
		}
		for _, file := range created {
			removeCreatedFile(file.path, file.info)
		}
		removeCreatedDirectory(destination, destinationInfo)
	}()
	for _, name := range []string{databaseName, ownerEnvelopeName, recoveryEnvelopeName, manifestName} {
		path := filepath.Join(destination, name)
		info, err := copyFileExclusive(filepath.Join(stage, name), path)
		if err != nil {
			return errors.New("publish complete backup without replacing existing artifacts")
		}
		created = append(created, struct {
			path string
			info os.FileInfo
		}{path: path, info: info})
	}
	committed = true
	return nil
}

func copyFileExclusive(sourcePath, destinationPath string) (os.FileInfo, error) {
	pathInfo, err := os.Lstat(sourcePath)
	if err != nil || !pathInfo.Mode().IsRegular() || pathInfo.Mode()&os.ModeSymlink != 0 {
		return nil, ErrInvalidBackup
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	sourceInfo, err := source.Stat()
	if err != nil || !os.SameFile(pathInfo, sourceInfo) {
		return nil, ErrInvalidBackup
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
	if _, err := io.Copy(destination, source); err != nil {
		_ = destination.Close()
		cleanup()
		return nil, err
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
	if err == nil && currentInfo.Mode().IsRegular() && currentInfo.Mode()&os.ModeSymlink == 0 && os.SameFile(createdInfo, currentInfo) {
		_ = os.Remove(path)
	}
}

func removeCreatedDirectory(path string, createdInfo os.FileInfo) {
	currentInfo, err := os.Lstat(path)
	if err == nil && currentInfo.IsDir() && currentInfo.Mode()&os.ModeSymlink == 0 && os.SameFile(createdInfo, currentInfo) {
		_ = os.Remove(path)
	}
}

func dataSourceName(path string, key []byte, mode string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", errors.New("resolve SQLite path")
	}
	query := url.Values{}
	query.Set("hexkey", hex.EncodeToString(key))
	query.Set("mode", mode)
	query.Set("vfs", "adiantum")
	uri := url.URL{Scheme: "file", RawQuery: query.Encode()}
	uriPath := filepath.ToSlash(absolute)
	if runtime.GOOS == "windows" {
		uri.Opaque = uriPath
	} else {
		uri.Path = uriPath
	}
	return uri.String(), nil
}

func (manifest Manifest) String() string {
	return fmt.Sprintf("backup %s sequence %d created %s", manifest.BackupID, manifest.Sequence, manifest.CreatedAt.UTC().Format(time.RFC3339))
}
