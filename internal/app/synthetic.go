package app

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/Leonisaurov/punto-de-venta/internal/authentication"
	"github.com/Leonisaurov/punto-de-venta/internal/authorization"
	"github.com/Leonisaurov/punto-de-venta/internal/catalogservice"
	"github.com/Leonisaurov/punto-de-venta/internal/credential"
	"github.com/Leonisaurov/punto-de-venta/internal/httpapi"
	"github.com/Leonisaurov/punto-de-venta/internal/identity"
	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/localtls"
	"github.com/Leonisaurov/punto-de-venta/internal/money"
	"github.com/Leonisaurov/punto-de-venta/internal/orderservice"
	"github.com/Leonisaurov/punto-de-venta/internal/owner"
)

const syntheticKDFProfile = credential.CandidateOWASP9MiB

type SyntheticSetup struct {
	StoragePassphrase string
	ActorPassword     string
	// ReadOnlyTestPassword is used only by the isolated HTTPS browser fixture.
	ReadOnlyTestPassword   string
	ConfirmInitialization  bool
	ConfirmOwnerEnrollment func(SyntheticInfo) (bool, error)
}

type SyntheticInfo struct {
	ActorID              string
	CredentialID         string
	ReadOnlyCredentialID string
	RootCertificatePath  string
	RootFingerprint      string
	URL                  string
}

// InitializeSynthetic creates a fresh encrypted installation below an
// application-owned temporary directory. It accepts no existing database path.
func (application *Application) InitializeSynthetic(ctx context.Context, setup SyntheticSetup) (result SyntheticInfo, resultErr error) {
	if application == nil || ctx == nil {
		return SyntheticInfo{}, ErrInvalidConfig
	}
	if err := ctx.Err(); err != nil {
		return SyntheticInfo{}, err
	}
	if !setup.ConfirmInitialization {
		return SyntheticInfo{}, ErrInitializationConfirmationRequired
	}
	if setup.ConfirmOwnerEnrollment == nil {
		return SyntheticInfo{}, ErrOwnerEnrollmentConfirmationRequired
	}
	if setup.StoragePassphrase == "" || setup.ActorPassword == "" {
		return SyntheticInfo{}, ErrInvalidConfig
	}
	if setup.StoragePassphrase == setup.ActorPassword {
		return SyntheticInfo{}, ErrSyntheticSecretsMustDiffer
	}

	application.mu.Lock()
	if application.closed {
		application.mu.Unlock()
		return SyntheticInfo{}, ErrApplicationClosed
	}
	if application.config.Mode != ModeSynthetic || application.config.DataDirectory != "" {
		application.mu.Unlock()
		return SyntheticInfo{}, ErrModeUnavailable
	}
	if application.vault != nil || application.initializing {
		application.mu.Unlock()
		return SyntheticInfo{}, ErrVaultAlreadyAttached
	}
	application.initializing = true
	initializationDone := make(chan struct{})
	application.initializationDone = initializationDone
	application.mu.Unlock()

	root := ""
	var vault *keycustody.Vault
	completed := false
	defer func() {
		if !completed {
			if vault != nil {
				closeErr := vault.Close()
				resultErr = errors.Join(resultErr, closeErr)
				if root != "" && !errors.Is(closeErr, keycustody.ErrStoreLeaseBusy) {
					resultErr = errors.Join(resultErr, removeCreatedSyntheticDirectory(root, application.paths.DataDirectory))
				}
			} else if root != "" {
				resultErr = errors.Join(resultErr, removeCreatedSyntheticDirectory(root, application.paths.DataDirectory))
			}
		}
		application.mu.Lock()
		application.initializing = false
		application.initializationDone = nil
		close(initializationDone)
		application.mu.Unlock()
	}()

	var err error
	root, err = os.MkdirTemp(os.TempDir(), syntheticDirectoryPrefix)
	if err != nil {
		return SyntheticInfo{}, ErrUnsafeSyntheticPath
	}
	if err := os.Chmod(root, 0o700); err != nil {
		return SyntheticInfo{}, ErrUnsafeSyntheticPath
	}
	if err := writeSyntheticMarker(root); err != nil {
		return SyntheticInfo{}, ErrUnsafeSyntheticPath
	}
	installationPath := filepath.Join(root, "installation")
	if !isGeneratedSyntheticInstallation(installationPath) {
		return SyntheticInfo{}, ErrUnsafeSyntheticPath
	}
	if err := ValidateSyntheticSeparation(application.paths.DataDirectory, root); err != nil {
		return SyntheticInfo{}, ErrUnsafeSyntheticPath
	}
	vault, _, err = keycustody.Initialize(ctx, installationPath, setup.StoragePassphrase)
	if err != nil {
		return SyntheticInfo{}, err
	}
	actorID, err := newSyntheticActorID()
	if err != nil {
		return SyntheticInfo{}, err
	}
	roleID, err := newSyntheticOpaqueID()
	if err != nil {
		return SyntheticInfo{}, err
	}
	if err := seedSyntheticIdentity(ctx, vault, actorID, roleID); err != nil {
		return SyntheticInfo{}, err
	}
	credentialID, err := createSyntheticCredential(ctx, vault, actorID, setup.ActorPassword)
	if err != nil {
		return SyntheticInfo{}, err
	}
	readOnlyCredentialID := credential.CredentialID("")
	if setup.ReadOnlyTestPassword != "" {
		readOnlyActorID, err := newSyntheticActorID()
		if err != nil {
			return SyntheticInfo{}, err
		}
		readOnlyRoleID, err := newSyntheticOpaqueID()
		if err != nil {
			return SyntheticInfo{}, err
		}
		if err := seedSyntheticReadOnlyIdentity(ctx, vault, readOnlyActorID, readOnlyRoleID); err != nil {
			return SyntheticInfo{}, err
		}
		readOnlyCredentialID, err = createSyntheticCredential(ctx, vault, readOnlyActorID, setup.ReadOnlyTestPassword)
		if err != nil {
			return SyntheticInfo{}, err
		}
	}
	if _, err := localtls.Initialize(ctx, vault, localtls.SubjectAltNames{IPAddresses: []string{"127.0.0.1"}}); err != nil {
		return SyntheticInfo{}, err
	}
	rootCertificate, err := localtls.ExportRootCertificate(ctx, vault)
	if err != nil {
		return SyntheticInfo{}, err
	}
	rootPath := filepath.Join(root, "root-ca.pem")
	if err := writePublicRoot(rootPath, rootCertificate.PEM); err != nil {
		return SyntheticInfo{}, err
	}
	result = SyntheticInfo{
		ActorID:              actorID.String(),
		CredentialID:         credentialID.String(),
		ReadOnlyCredentialID: string(readOnlyCredentialID),
		RootCertificatePath:  rootPath,
		RootFingerprint:      rootCertificate.Fingerprint,
	}
	confirmed, err := setup.ConfirmOwnerEnrollment(result)
	if err != nil {
		return SyntheticInfo{}, err
	}
	if !confirmed {
		return SyntheticInfo{}, ErrOwnerEnrollmentConfirmationRequired
	}
	enroller, err := owner.NewEnroller(owner.Config{CredentialProfile: syntheticKDFProfile})
	if err != nil {
		return SyntheticInfo{}, err
	}
	if err := enroller.Enroll(ctx, vault, owner.EnrollmentRequest{
		ActorID: actorID, CredentialID: credentialID, Password: setup.ActorPassword,
		ConfirmedLocalAttendedEnrollment: true,
	}); err != nil {
		return SyntheticInfo{}, err
	}
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return catalogservice.SeedSyntheticCatalog(ctx, lease, actorID)
	}); err != nil {
		return SyntheticInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return SyntheticInfo{}, err
	}
	application.mu.Lock()
	application.vault = vault
	application.syntheticRoot = root
	application.syntheticInfo = result
	application.mu.Unlock()
	completed = true
	return result, nil
}

func seedSyntheticReadOnlyIdentity(ctx context.Context, vault *keycustody.Vault, actorID identity.ActorID, roleID string) error {
	return vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name) VALUES (?, ?)`, roleID, "synthetic-read-only-test"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id) VALUES (?, ?)`, actorID.String(), roleID); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, string(authorization.PermissionCatalogRead))
			return err
		})
	})
}

// RunWithReady serves only the initialized synthetic installation over HTTPS.
// The active lease covers the listener lifetime and is released before Close
// locks the Vault.
func (application *Application) RunWithReady(ctx context.Context, onReady func(SyntheticInfo) error) error {
	return application.serveSynthetic(ctx, onReady, nil)
}

// syntheticFixtureHooks are supplied only by the build-tagged test fixture.
// Normal synthetic serving does not associate a session with a test shift.
type syntheticFixtureHooks struct {
	shiftScopes map[credential.CredentialID]string
	start       func(*authentication.Service)
}

func (application *Application) serveSynthetic(ctx context.Context, onReady func(SyntheticInfo) error, fixture func(*keycustody.StoreLease, *authentication.Config, SyntheticInfo) syntheticFixtureHooks) error {
	if application == nil || ctx == nil {
		return ErrInvalidConfig
	}
	application.mu.Lock()
	if application.closed {
		application.mu.Unlock()
		return ErrApplicationClosed
	}
	if application.config.Mode != ModeSynthetic || application.vault == nil || application.syntheticRoot == "" {
		application.mu.Unlock()
		return ErrInvalidConfig
	}
	if application.running || application.initializing {
		application.mu.Unlock()
		return ErrApplicationRunning
	}
	runContext, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	application.running = true
	application.runCancel = cancel
	application.runDone = done
	vault := application.vault
	info := application.syntheticInfo
	address := application.config.ListenAddress
	application.mu.Unlock()
	defer func() {
		cancel()
		application.mu.Lock()
		application.running = false
		application.runCancel = nil
		application.runDone = nil
		close(done)
		application.mu.Unlock()
	}()

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("no se pudo abrir el listener HTTPS sintético: %w", err)
	}
	defer listener.Close()
	if !isSyntheticAddress(listener.Addr().String()) {
		return ErrInvalidConfig
	}
	return vault.WithStoreLease(runContext, func(lease *keycustody.StoreLease) error {
		installationID, err := lease.InstallationID()
		if err != nil {
			return err
		}
		verifier, err := credential.NewLeaseVerifier(lease, syntheticKDFProfile, 1, 0)
		if err != nil {
			return err
		}
		authConfig := authentication.SyntheticConfig()
		authConfig.InstallationScope = "synthetic-" + installationID
		var fixtureHooks syntheticFixtureHooks
		if fixture != nil {
			fixtureHooks = fixture(lease, &authConfig, info)
		}
		sessions, err := authentication.NewService(verifier, authConfig)
		if err != nil {
			return err
		}
		defer sessions.Close()
		if fixtureHooks.start != nil {
			fixtureHooks.start(sessions)
		}
		currency, err := money.NewCurrency("MXN", 2)
		if err != nil {
			return err
		}
		reader, err := catalogservice.NewSessionReader(lease, sessions, currency)
		if err != nil {
			return err
		}
		orders, err := orderservice.New(lease, sessions, currency)
		if err != nil {
			return err
		}
		host := listener.Addr().String()
		handler, err := httpapi.NewSyntheticHandler(httpapi.SyntheticConfig{
			ExpectedHost: host, Transactions: lease, Sessions: sessions, Catalog: reader, Orders: orders,
			FixtureShiftScopes: fixtureHooks.shiftScopes,
			SessionPolicy: authentication.SessionOptions{
				AbsoluteLifetime: authConfig.MaxAbsoluteLifetime, InactivityLifetime: authConfig.MaxInactivityLifetime,
			},
		})
		if err != nil {
			return err
		}
		info.URL = "https://" + host
		if onReady != nil {
			if err := onReady(info); err != nil {
				return err
			}
		}
		return localtls.ServeWithLease(runContext, lease, listener, handler)
	})
}

func seedSyntheticIdentity(ctx context.Context, vault *keycustody.Vault, actorID identity.ActorID, roleID string) error {
	return vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		return lease.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `INSERT INTO roles (role_id, name) VALUES (?, ?)`, roleID, "synthetic-operator"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO actors (actor_id, role_id) VALUES (?, ?)`, actorID.String(), roleID); err != nil {
				return err
			}
			for _, permission := range []authorization.Permission{
				authorization.PermissionCatalogRead,
				authorization.PermissionCatalogCreate,
				authorization.PermissionCatalogEdit,
				authorization.PermissionCatalogPriceModify,
				authorization.PermissionCatalogArchive,
				authorization.PermissionOrdersRead,
				authorization.PermissionOrdersDraftEdit,
				authorization.PermissionOrdersTableAssign,
				authorization.PermissionOrdersTableManage,
			} {
				if _, err := tx.ExecContext(ctx, `INSERT INTO role_permission_grants (role_id, permission_id) VALUES (?, ?)`, roleID, string(permission)); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func createSyntheticCredential(ctx context.Context, vault *keycustody.Vault, actorID identity.ActorID, password string) (credential.CredentialID, error) {
	var credentialID credential.CredentialID
	if err := vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
		verifier, err := credential.NewLeaseVerifier(lease, syntheticKDFProfile, 1, 0)
		if err != nil {
			return err
		}
		credentialID, err = verifier.CreatePasswordCredential(ctx, actorID, password)
		return err
	}); err != nil {
		return "", err
	}
	return credentialID, nil
}

func newSyntheticActorID() (identity.ActorID, error) {
	value, err := newSyntheticOpaqueID()
	if err != nil {
		return "", err
	}
	return identity.ParseActorID(value)
}

func newSyntheticOpaqueID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func writeSyntheticMarker(root string) error {
	marker, err := os.OpenFile(filepath.Join(root, syntheticMarkerFilename), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := marker.WriteString("synthetic-only temporary installation\n"); err != nil {
		_ = marker.Close()
		return err
	}
	return marker.Close()
}

func writePublicRoot(path string, pem []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(pem); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func removeOwnedSyntheticDirectory(root, persistentPath string) error {
	return removeSyntheticDirectory(root, persistentPath, true)
}

func removeCreatedSyntheticDirectory(root, persistentPath string) error {
	return removeSyntheticDirectory(root, persistentPath, false)
}

func removeSyntheticDirectory(root, persistentPath string, requireMarker bool) error {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil || filepath.Clean(absoluteRoot) != absoluteRoot || !strings.HasPrefix(filepath.Base(absoluteRoot), syntheticDirectoryPrefix) {
		return ErrUnsafeSyntheticPath
	}
	tempDirectory, err := filepath.Abs(os.TempDir())
	if err != nil || !pathEqual(filepath.Dir(absoluteRoot), filepath.Clean(tempDirectory)) {
		return ErrUnsafeSyntheticPath
	}
	rootInfo, err := os.Lstat(absoluteRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return ErrUnsafeSyntheticPath
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return ErrUnsafeSyntheticPath
	}
	if requireMarker {
		markerPath := filepath.Join(absoluteRoot, syntheticMarkerFilename)
		markerInfo, err := os.Lstat(markerPath)
		if err != nil || !markerInfo.Mode().IsRegular() || markerInfo.Mode()&os.ModeSymlink != 0 {
			return ErrUnsafeSyntheticPath
		}
		marker, err := os.ReadFile(markerPath)
		if err != nil || string(marker) != "synthetic-only temporary installation\n" {
			return ErrUnsafeSyntheticPath
		}
	}
	if err := ValidateSyntheticSeparation(persistentPath, absoluteRoot); err != nil {
		return ErrUnsafeSyntheticPath
	}
	return os.RemoveAll(absoluteRoot)
}
