// Package localtls stores an installation-bound TLS authority in the
// encrypted Vault database. The synthetic app uses ServeWithLease for loopback
// HTTPS; no real-data or production caller is qualified.
package localtls

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/server"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

var (
	ErrInvalidContext       = errors.New("local TLS context is required")
	ErrNotInitialized       = errors.New("installation TLS identity is not initialized")
	ErrInstallationMismatch = errors.New("stored TLS authority belongs to another installation")
	ErrAlreadyInitialized   = errors.New("installation TLS authority is already initialized")
	ErrInvalidSAN           = errors.New("local TLS subject alternative names are invalid")
	ErrInvalidIdentity      = errors.New("stored TLS identity is invalid")
	ErrIdentityGeneration   = errors.New("local TLS identity could not be generated")
	ErrPersistence          = errors.New("local TLS identity could not be persisted")
	ErrConcurrentChange     = errors.New("local TLS identity changed concurrently")
	ErrLoopbackOnly         = errors.New("local HTTPS listener must be bound to loopback")
)

type tlsRecord struct {
	installationID    string
	formatVersion     int
	caCertificate     []byte
	caPrivateKey      []byte
	serverCertificate []byte
	serverPrivateKey  []byte
}

func (record *tlsRecord) clearPrivateMaterial() {
	if record == nil {
		return
	}
	clear(record.caPrivateKey)
	clear(record.serverPrivateKey)
}

func (pair *certificatePair) clearPrivateMaterial() {
	if pair == nil {
		return
	}
	clearECDSAKey(pair.caKey)
	clearECDSAKey(pair.serverKey)
	pair.caKey = nil
	pair.serverKey = nil
}

// Initialize explicitly creates the trust authority and server certificate
// for the currently unlocked installation. It never replaces an existing row.
func Initialize(ctx context.Context, vault *keycustody.Vault, names SubjectAltNames) (RootCertificate, error) {
	if err := validateContext(ctx); err != nil {
		return RootCertificate{}, err
	}
	if vault == nil {
		return RootCertificate{}, keycustody.ErrLocked
	}
	canonicalNames, err := normalizeSANs(names)
	if err != nil {
		return RootCertificate{}, err
	}
	installationID, err := vault.InstallationID()
	if err != nil {
		return RootCertificate{}, err
	}
	if err := ensureIdentityAbsent(ctx, vault, installationID); err != nil {
		return RootCertificate{}, err
	}
	if err := validateContext(ctx); err != nil {
		return RootCertificate{}, err
	}
	record, err := createAuthority(installationID, canonicalNames, time.Now().UTC())
	if err != nil {
		return RootCertificate{}, err
	}
	defer record.clearPrivateMaterial()
	pair, err := validateRecord(record, time.Now().UTC(), true)
	if err != nil {
		return RootCertificate{}, err
	}
	defer pair.clearPrivateMaterial()
	if err := insertIdentity(ctx, vault, record); err != nil {
		if errors.Is(err, ErrPersistence) {
			if exists, checkErr := identityExists(ctx, vault, installationID); checkErr == nil && exists {
				return RootCertificate{}, ErrAlreadyInitialized
			}
		}
		return RootCertificate{}, err
	}
	return rootCertificateInfo(installationID, pair.root)
}

// ExportRootCertificate returns public trust material and fingerprint only.
// Stored rows for another installation identity are never selected as fallback.
func ExportRootCertificate(ctx context.Context, vault *keycustody.Vault) (RootCertificate, error) {
	installationID, err := currentInstallationID(ctx, vault)
	if err != nil {
		return RootCertificate{}, err
	}
	record, err := readIdentity(ctx, vault, installationID)
	if err != nil {
		return RootCertificate{}, err
	}
	defer record.clearPrivateMaterial()
	pair, err := validateRecord(record, time.Now().UTC(), false)
	if err != nil {
		return RootCertificate{}, err
	}
	defer pair.clearPrivateMaterial()
	return rootCertificateInfo(installationID, pair.root)
}

// CurrentServerCertificate reports non-secret metadata for the active leaf.
func CurrentServerCertificate(ctx context.Context, vault *keycustody.Vault) (ServerCertificateInfo, error) {
	installationID, err := currentInstallationID(ctx, vault)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	record, err := readIdentity(ctx, vault, installationID)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer record.clearPrivateMaterial()
	pair, err := validateRecord(record, time.Now().UTC(), true)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer pair.clearPrivateMaterial()
	return pair.serverInfo, nil
}

// RotateServerCertificate replaces only the server leaf and key. The private
// installation CA and its public trust fingerprint remain unchanged.
func RotateServerCertificate(ctx context.Context, vault *keycustody.Vault, names SubjectAltNames) (ServerCertificateInfo, error) {
	if err := validateContext(ctx); err != nil {
		return ServerCertificateInfo{}, err
	}
	canonicalNames, err := normalizeSANs(names)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	installationID, err := currentInstallationID(ctx, vault)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	record, err := readIdentity(ctx, vault, installationID)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer record.clearPrivateMaterial()
	pair, err := validateRecord(record, time.Now().UTC(), false)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer pair.clearPrivateMaterial()
	return rotateLeaf(ctx, vault, record, pair, canonicalNames)
}

// RenewServerCertificate creates a fresh leaf/key while preserving the active
// certificate SANs and installation CA.
func RenewServerCertificate(ctx context.Context, vault *keycustody.Vault) (ServerCertificateInfo, error) {
	installationID, err := currentInstallationID(ctx, vault)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	record, err := readIdentity(ctx, vault, installationID)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer record.clearPrivateMaterial()
	pair, err := validateRecord(record, time.Now().UTC(), false)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer pair.clearPrivateMaterial()
	names, err := namesFromCertificate(pair.leaf)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	canonicalNames, err := normalizeSANs(names)
	if err != nil {
		return ServerCertificateInfo{}, ErrInvalidIdentity
	}
	return rotateLeaf(ctx, vault, record, pair, canonicalNames)
}

// Serve starts an HTTPS-only listener from the current persisted leaf. The
// caller must stop it before locking the Vault; its leaf key remains in memory
// for the listener lifetime. The CA signing key is cleared before serving.
func Serve(ctx context.Context, vault *keycustody.Vault, listener net.Listener, handler http.Handler) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if !isLoopbackListener(listener) {
		return ErrLoopbackOnly
	}
	installationID, err := currentInstallationID(ctx, vault)
	if err != nil {
		return err
	}
	record, err := readIdentity(ctx, vault, installationID)
	if err != nil {
		return err
	}
	return serveIdentity(ctx, listener, handler, record)
}

// ServeWithLease starts HTTPS from certificate material read through the
// caller's active Vault lease. The lease must remain active until ServeWithLease
// returns, and the caller must release it before locking the Vault.
func ServeWithLease(ctx context.Context, lease *keycustody.StoreLease, listener net.Listener, handler http.Handler) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	if !isLoopbackListener(listener) {
		return ErrLoopbackOnly
	}
	if lease == nil {
		return keycustody.ErrStoreLeaseExpired
	}
	installationID, err := lease.InstallationID()
	if err != nil {
		return mapStoreError(ctx, err)
	}
	if len(installationID) != 32 {
		return ErrInvalidIdentity
	}
	record, err := readIdentityWithLease(ctx, lease, installationID)
	if err != nil {
		return err
	}
	return serveIdentity(ctx, listener, handler, record)
}

func serveIdentity(ctx context.Context, listener net.Listener, handler http.Handler, record tlsRecord) error {
	defer record.clearPrivateMaterial()
	pair, err := validateRecord(record, time.Now().UTC(), true)
	if err != nil {
		return err
	}
	defer pair.clearPrivateMaterial()
	if err := validateContext(ctx); err != nil {
		return err
	}
	certificate := tls.Certificate{
		Certificate: [][]byte{bytes.Clone(pair.leaf.Raw)},
		PrivateKey:  pair.serverKey,
		Leaf:        pair.leaf,
	}
	serverKey := pair.serverKey
	pair.serverKey = nil
	clearECDSAKey(pair.caKey)
	pair.caKey = nil
	record.clearPrivateMaterial()
	defer clearECDSAKey(serverKey)
	config := &tls.Config{
		MinVersion:   tls.VersionTLS12,
		MaxVersion:   tls.VersionTLS13,
		NextProtos:   []string{"http/1.1"},
		Certificates: []tls.Certificate{certificate},
	}
	return server.ServeTLS(ctx, listener, handler, config)
}

func isLoopbackListener(listener net.Listener) bool {
	tcpListener, ok := listener.(*net.TCPListener)
	if !ok || tcpListener == nil {
		return false
	}
	address, ok := tcpListener.Addr().(*net.TCPAddr)
	return ok && address.IP != nil && address.IP.IsLoopback()
}

func rotateLeaf(ctx context.Context, vault *keycustody.Vault, record tlsRecord, pair *certificatePair, names normalizedSANs) (ServerCertificateInfo, error) {
	if err := validateContext(ctx); err != nil {
		return ServerCertificateInfo{}, err
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return ServerCertificateInfo{}, ErrIdentityGeneration
	}
	defer clearECDSAKey(serverKey)
	if bytes.Equal(record.caPrivateKey, record.serverPrivateKey) {
		return ServerCertificateInfo{}, ErrInvalidIdentity
	}
	if serverKey.X.Cmp(pair.caKey.X) == 0 && serverKey.Y.Cmp(pair.caKey.Y) == 0 {
		return ServerCertificateInfo{}, ErrIdentityGeneration
	}
	updatedCertificate, err := createServerCertificate(pair.root, pair.caKey, &serverKey.PublicKey, names, time.Now().UTC())
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer clear(updatedCertificate)
	updatedPrivateKey, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil || len(updatedPrivateKey) == 0 || len(updatedPrivateKey) > maxPrivateKeyDERBytes {
		return ServerCertificateInfo{}, ErrIdentityGeneration
	}
	defer clear(updatedPrivateKey)
	if err := validateContext(ctx); err != nil {
		return ServerCertificateInfo{}, err
	}
	updated := tlsRecord{
		installationID:    record.installationID,
		formatVersion:     record.formatVersion,
		caCertificate:     record.caCertificate,
		caPrivateKey:      record.caPrivateKey,
		serverCertificate: updatedCertificate,
		serverPrivateKey:  updatedPrivateKey,
	}
	newPair, err := validateRecord(updated, time.Now().UTC(), true)
	if err != nil {
		return ServerCertificateInfo{}, err
	}
	defer newPair.clearPrivateMaterial()
	err = vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, `UPDATE installation_tls_authorities
				SET server_certificate_der = ?, server_private_key_der = ?
				WHERE installation_id = ? AND format_version = ? AND ca_certificate_der = ? AND ca_private_key_der = ?
				AND server_certificate_der = ? AND server_private_key_der = ?`,
				updatedCertificate, updatedPrivateKey, record.installationID, record.formatVersion,
				record.caCertificate, record.caPrivateKey, record.serverCertificate, record.serverPrivateKey)
			if err != nil {
				return err
			}
			rows, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if rows != 1 {
				return ErrConcurrentChange
			}
			return nil
		})
	})
	if err != nil {
		return ServerCertificateInfo{}, mapStoreError(ctx, err)
	}
	return newPair.serverInfo, nil
}

func validateRecord(record tlsRecord, now time.Time, requireCurrentLeaf bool) (*certificatePair, error) {
	if record.formatVersion != certificateFormatVersion || len(record.installationID) != 32 || now.IsZero() ||
		len(record.caCertificate) == 0 || len(record.caCertificate) > maxCertificateDERBytes ||
		len(record.serverCertificate) == 0 || len(record.serverCertificate) > maxCertificateDERBytes {
		return nil, ErrInvalidIdentity
	}
	root, err := x509.ParseCertificate(record.caCertificate)
	if err != nil || !validRootCertificate(root, now, record.installationID) {
		return nil, ErrInvalidIdentity
	}
	caKey, err := parseP256PrivateKey(record.caPrivateKey)
	if err != nil || !sameECDSAPublicKey(&caKey.PublicKey, root.PublicKey) {
		clearECDSAKey(caKey)
		return nil, ErrInvalidIdentity
	}
	leaf, err := x509.ParseCertificate(record.serverCertificate)
	if err != nil || !validServerCertificate(leaf, root, now, requireCurrentLeaf) {
		clearECDSAKey(caKey)
		return nil, ErrInvalidIdentity
	}
	serverKey, err := parseP256PrivateKey(record.serverPrivateKey)
	if err != nil || !sameECDSAPublicKey(&serverKey.PublicKey, leaf.PublicKey) {
		clearECDSAKey(caKey)
		clearECDSAKey(serverKey)
		return nil, ErrInvalidIdentity
	}
	if sameECDSAPublicKey(&caKey.PublicKey, &serverKey.PublicKey) {
		clearECDSAKey(caKey)
		clearECDSAKey(serverKey)
		return nil, ErrInvalidIdentity
	}
	return &certificatePair{root: root, leaf: leaf, caKey: caKey, serverKey: serverKey, serverInfo: serverCertificateInfo(leaf)}, nil
}

func validRootCertificate(certificate *x509.Certificate, now time.Time, installationID string) bool {
	if certificate == nil || certificate.SerialNumber == nil || certificate.SerialNumber.Sign() <= 0 || certificate.SerialNumber.BitLen() > 159 ||
		!certificate.IsCA || !certificate.BasicConstraintsValid || certificate.MaxPathLen != 0 || !certificate.MaxPathLenZero ||
		certificate.Subject.SerialNumber != installationID ||
		certificate.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign || certificate.SignatureAlgorithm != x509.ECDSAWithSHA256 ||
		!certificate.NotBefore.Before(certificate.NotAfter) || certificate.NotAfter.Sub(certificate.NotBefore) > caValidity+certificateBackdate ||
		now.Before(certificate.NotBefore) || !now.Before(certificate.NotAfter) {
		return false
	}
	return certificate.CheckSignatureFrom(certificate) == nil
}

func validServerCertificate(certificate, root *x509.Certificate, now time.Time, requireCurrent bool) bool {
	if certificate == nil || root == nil || certificate.SerialNumber == nil || certificate.SerialNumber.Sign() <= 0 || certificate.SerialNumber.BitLen() > 159 ||
		certificate.IsCA || !certificate.BasicConstraintsValid || certificate.Subject.CommonName != "" ||
		certificate.KeyUsage != x509.KeyUsageDigitalSignature || len(certificate.ExtKeyUsage) != 1 || certificate.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth ||
		certificate.SignatureAlgorithm != x509.ECDSAWithSHA256 || !certificate.NotBefore.Before(certificate.NotAfter) ||
		certificate.NotBefore.Before(root.NotBefore) || certificate.NotAfter.After(root.NotAfter) ||
		certificate.NotAfter.Sub(certificate.NotBefore) > serverCertificateValidity+certificateBackdate {
		return false
	}
	publicKey, ok := certificate.PublicKey.(*ecdsa.PublicKey)
	if !ok || publicKey.Curve != elliptic.P256() || publicKey.X == nil || publicKey.Y == nil || !publicKey.Curve.IsOnCurve(publicKey.X, publicKey.Y) {
		return false
	}
	if _, err := namesFromCertificate(certificate); err != nil || certificate.CheckSignatureFrom(root) != nil {
		return false
	}
	verificationTime := now
	if verificationTime.Before(certificate.NotBefore) {
		verificationTime = certificate.NotBefore
	}
	if !verificationTime.Before(certificate.NotAfter) {
		verificationTime = certificate.NotAfter.Add(-time.Second)
	}
	if verificationTime.Before(root.NotBefore) || !verificationTime.Before(root.NotAfter) {
		return false
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	if _, err := certificate.Verify(x509.VerifyOptions{
		Roots: roots, CurrentTime: verificationTime,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return false
	}
	return !requireCurrent || (!now.Before(certificate.NotBefore) && now.Before(certificate.NotAfter))
}

func sameECDSAPublicKey(left *ecdsa.PublicKey, right any) bool {
	rightKey, ok := right.(*ecdsa.PublicKey)
	return ok && left != nil && rightKey != nil && left.Curve == elliptic.P256() && rightKey.Curve == elliptic.P256() &&
		left.X != nil && left.Y != nil && rightKey.X != nil && rightKey.Y != nil &&
		left.Curve.IsOnCurve(left.X, left.Y) && rightKey.Curve.IsOnCurve(rightKey.X, rightKey.Y) &&
		left.X.Cmp(rightKey.X) == 0 && left.Y.Cmp(rightKey.Y) == 0
}

func ensureIdentityAbsent(ctx context.Context, vault *keycustody.Vault, installationID string) error {
	exists, err := identityExists(ctx, vault, installationID)
	if err != nil {
		return err
	}
	if exists {
		return ErrAlreadyInitialized
	}
	return nil
}

func identityExists(ctx context.Context, vault *keycustody.Vault, installationID string) (bool, error) {
	var count int
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_tls_authorities WHERE installation_id = ?`, installationID).Scan(&count)
		})
	})
	if err != nil {
		return false, mapStoreError(ctx, err)
	}
	return count != 0, nil
}

func insertIdentity(ctx context.Context, vault *keycustody.Vault, record tlsRecord) error {
	if err := validateContext(ctx); err != nil {
		return err
	}
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO installation_tls_authorities
				(installation_id, format_version, ca_certificate_der, ca_private_key_der, server_certificate_der, server_private_key_der)
				VALUES (?, ?, ?, ?, ?, ?)`,
				record.installationID, record.formatVersion, record.caCertificate, record.caPrivateKey, record.serverCertificate, record.serverPrivateKey)
			return err
		})
	})
	if err != nil {
		return mapStoreError(ctx, err)
	}
	return nil
}

func readIdentity(ctx context.Context, vault *keycustody.Vault, installationID string) (tlsRecord, error) {
	if err := validateContext(ctx); err != nil {
		return tlsRecord{}, err
	}
	var record tlsRecord
	err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			var err error
			record, err = readIdentityTx(ctx, tx, installationID)
			return err
		})
	})
	if err != nil {
		record.clearPrivateMaterial()
		return tlsRecord{}, mapStoreError(ctx, err)
	}
	return record, nil
}

func readIdentityWithLease(ctx context.Context, lease *keycustody.StoreLease, installationID string) (tlsRecord, error) {
	if err := validateContext(ctx); err != nil {
		return tlsRecord{}, err
	}
	var record tlsRecord
	err := lease.Transaction(ctx, func(tx *sql.Tx) error {
		var err error
		record, err = readIdentityTx(ctx, tx, installationID)
		return err
	})
	if err != nil {
		record.clearPrivateMaterial()
		return tlsRecord{}, mapStoreError(ctx, err)
	}
	return record, nil
}

func readIdentityTx(ctx context.Context, tx *sql.Tx, installationID string) (tlsRecord, error) {
	if err := validateContext(ctx); err != nil {
		return tlsRecord{}, err
	}
	if tx == nil || len(installationID) != 32 {
		return tlsRecord{}, ErrInvalidIdentity
	}
	var record tlsRecord
	err := tx.QueryRowContext(ctx, `SELECT installation_id, format_version, ca_certificate_der, ca_private_key_der, server_certificate_der, server_private_key_der
		FROM installation_tls_authorities WHERE installation_id = ?`, installationID).Scan(
		&record.installationID, &record.formatVersion, &record.caCertificate, &record.caPrivateKey, &record.serverCertificate, &record.serverPrivateKey)
	if !errors.Is(err, sql.ErrNoRows) {
		if err != nil {
			record.clearPrivateMaterial()
			return tlsRecord{}, err
		}
		return record, nil
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM installation_tls_authorities`).Scan(&count); err != nil {
		return tlsRecord{}, err
	}
	if count == 0 {
		return tlsRecord{}, ErrNotInitialized
	}
	return tlsRecord{}, ErrInstallationMismatch
}

func currentInstallationID(ctx context.Context, vault *keycustody.Vault) (string, error) {
	if err := validateContext(ctx); err != nil {
		return "", err
	}
	if vault == nil {
		return "", keycustody.ErrLocked
	}
	installationID, err := vault.InstallationID()
	if err != nil {
		return "", err
	}
	if len(installationID) != 32 {
		return "", ErrInvalidIdentity
	}
	return installationID, nil
}

func validateContext(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalidContext
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return nil
}

func mapStoreError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
	}
	for _, known := range []error{
		ErrNotInitialized, ErrInstallationMismatch, ErrAlreadyInitialized, ErrConcurrentChange,
		keycustody.ErrLocked, keycustody.ErrStoreLeaseExpired,
	} {
		if errors.Is(err, known) {
			return known
		}
	}
	return ErrPersistence
}
