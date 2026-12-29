package localtls

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Leonisaurov/punto-de-venta/internal/keycustody"
	"github.com/Leonisaurov/punto-de-venta/internal/storage"
)

func TestInstallationSpecificCAAndServerCertificateProfile(t *testing.T) {
	ctx := context.Background()
	firstVault, firstDirectory, _ := newLocalTLSVault(t, "first")
	firstRoot, err := Initialize(ctx, firstVault, SubjectAltNames{
		DNSNames: []string{"pos.example.local"}, IPAddresses: []string{"127.0.0.1", "::1"},
	})
	if err != nil {
		t.Fatalf("initialize first synthetic TLS authority: %v", err)
	}
	secondVault, _, _ := newLocalTLSVault(t, "second")
	secondRoot, err := Initialize(ctx, secondVault, SubjectAltNames{DNSNames: []string{"pos.example.local"}})
	if err != nil {
		t.Fatalf("initialize second synthetic TLS authority: %v", err)
	}
	if firstRoot.InstallationID == secondRoot.InstallationID || firstRoot.Fingerprint == secondRoot.Fingerprint {
		t.Fatal("separate installations reused a TLS authority or installation binding")
	}
	if !strings.HasPrefix(firstRoot.Fingerprint, "SHA256:") || strings.Count(firstRoot.Fingerprint, ":") != 32 {
		t.Fatalf("root fingerprint is not formatted SHA-256: %q", firstRoot.Fingerprint)
	}
	rootPEM, _ := pem.Decode(firstRoot.PEM)
	if rootPEM == nil || rootPEM.Type != "CERTIFICATE" || bytes.Contains(firstRoot.PEM, []byte("PRIVATE KEY")) {
		t.Fatal("public root export is malformed or contains private-key material")
	}
	root, err := x509.ParseCertificate(rootPEM.Bytes)
	if err != nil {
		t.Fatalf("parse exported root certificate: %v", err)
	}
	material := readLocalTLSMaterial(t, firstVault)
	defer clear(material.caPrivateKey)
	defer clear(material.serverPrivateKey)
	leaf, err := x509.ParseCertificate(material.serverCertificate)
	if err != nil {
		t.Fatalf("parse persisted server certificate: %v", err)
	}
	if !root.IsCA || !root.BasicConstraintsValid || root.MaxPathLen != 0 || !root.MaxPathLenZero || root.KeyUsage&x509.KeyUsageCertSign == 0 || root.Subject.SerialNumber != firstRoot.InstallationID {
		t.Fatalf("CA constraints or signing usage are invalid: %+v", root)
	}
	if !leaf.BasicConstraintsValid || leaf.IsCA || leaf.KeyUsage != x509.KeyUsageDigitalSignature || leaf.Subject.CommonName != "" {
		t.Fatalf("server leaf constraints, key usage, or SAN-only identity are invalid: %+v", leaf)
	}
	if len(leaf.ExtKeyUsage) != 1 || leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || leaf.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		t.Fatalf("server leaf EKU/signature = %v/%v; want serverAuth/ECDSA-SHA256", leaf.ExtKeyUsage, leaf.SignatureAlgorithm)
	}
	if bytes.Equal(material.caPrivateKey, material.serverPrivateKey) {
		t.Fatal("CA and server private keys are not independent")
	}
	if err := verifyLeaf(root, leaf, "pos.example.local"); err != nil {
		t.Fatalf("verify exact DNS SAN chain: %v", err)
	}
	if err := verifyLeaf(root, leaf, "127.0.0.1"); err != nil {
		t.Fatalf("verify exact IPv4 SAN chain: %v", err)
	}
	if err := verifyLeaf(root, leaf, "::1"); err != nil {
		t.Fatalf("verify exact IPv6 SAN chain: %v", err)
	}
	if err := verifyLeaf(root, leaf, "wrong.example.local"); err == nil {
		t.Fatal("wrong hostname unexpectedly verified")
	}
	if err := verifyLeaf(root, leaf, "127.0.0.2"); err == nil {
		t.Fatal("wrong IP address unexpectedly verified")
	}
	secondPEM, _ := pem.Decode(secondRoot.PEM)
	secondCA, err := x509.ParseCertificate(secondPEM.Bytes)
	if err != nil {
		t.Fatalf("parse second installation root: %v", err)
	}
	if err := verifyLeaf(secondCA, leaf, "pos.example.local"); err == nil {
		t.Fatal("unknown installation root unexpectedly verified the leaf")
	}

	if err := firstVault.Close(); err != nil {
		t.Fatalf("close first synthetic Vault: %v", err)
	}
	movedDirectory := filepath.Join(filepath.Dir(firstDirectory), "moved-installation")
	if err := os.Rename(firstDirectory, movedDirectory); err != nil {
		t.Fatalf("move complete synthetic installation: %v", err)
	}
	reopened, err := keycustody.Open(movedDirectory)
	if err != nil {
		t.Fatalf("reopen synthetic installation: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if err := reopened.UnlockOwner(ctx, "synthetic owner passphrase first"); err != nil {
		t.Fatalf("unlock reopened synthetic installation: %v", err)
	}
	reopenedRoot, err := ExportRootCertificate(ctx, reopened)
	if err != nil || reopenedRoot.Fingerprint != firstRoot.Fingerprint || !bytes.Equal(reopenedRoot.PEM, firstRoot.PEM) {
		t.Fatalf("CA changed across restart: root=%+v err=%v", reopenedRoot, err)
	}
	assertPrivateKeyBytesAbsent(t, material.caPrivateKey, material.serverPrivateKey, movedDirectory)
}

func TestExplicitInitializationValidationAndLeafRotation(t *testing.T) {
	ctx := context.Background()
	vault, _, _ := newLocalTLSVault(t, "rotation")
	if _, err := ExportRootCertificate(ctx, vault); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("missing identity export error = %v; want ErrNotInitialized", err)
	}
	invalidNames := []SubjectAltNames{
		{},
		{DNSNames: []string{"*.pos.local"}},
		{DNSNames: []string{"pos..local"}},
		{DNSNames: []string{"pos.local."}},
		{DNSNames: []string{"bad name.local"}},
		{DNSNames: []string{"pos.local", "POS.LOCAL"}},
		{IPAddresses: []string{"not-an-ip"}},
		{IPAddresses: []string{"0.0.0.0"}},
		{IPAddresses: []string{"224.0.0.1"}},
		{IPAddresses: []string{"fe80::1%eth0"}},
		{IPAddresses: []string{"fe80::1"}},
		{IPAddresses: []string{"::ffff:192.0.2.1"}},
		{DNSNames: []string{strings.Repeat("a", 64) + ".local"}},
	}
	tooManyNames := SubjectAltNames{}
	for index := 0; index <= maxSANEntries; index++ {
		tooManyNames.DNSNames = append(tooManyNames.DNSNames, "pos-"+strconv.Itoa(index)+".local")
	}
	invalidNames = append(invalidNames, tooManyNames)
	oversizedSANSet := SubjectAltNames{}
	for index := 0; index < 9; index++ {
		oversizedSANSet.DNSNames = append(oversizedSANSet.DNSNames,
			strings.Repeat("a", 60)+strconv.Itoa(index)+"."+strings.Repeat("b", 63)+"."+strings.Repeat("c", 63)+"."+strings.Repeat("d", 63))
	}
	invalidNames = append(invalidNames, oversizedSANSet)
	for index, names := range invalidNames {
		if _, err := Initialize(ctx, vault, names); !errors.Is(err, ErrInvalidSAN) {
			t.Errorf("invalid SAN set %d error = %v; want ErrInvalidSAN", index, err)
		}
	}
	firstRoot, err := Initialize(ctx, vault, SubjectAltNames{DNSNames: []string{"pos.local"}, IPAddresses: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("explicitly initialize synthetic TLS authority: %v", err)
	}
	before := readLocalTLSMaterial(t, vault)
	defer clear(before.caPrivateKey)
	defer clear(before.serverPrivateKey)
	if _, err := Initialize(ctx, vault, SubjectAltNames{DNSNames: []string{"replacement.local"}}); !errors.Is(err, ErrAlreadyInitialized) {
		t.Fatalf("repeated initialization error = %v; want ErrAlreadyInitialized", err)
	}
	secondExport, err := ExportRootCertificate(ctx, vault)
	if err != nil || secondExport.Fingerprint != firstRoot.Fingerprint {
		t.Fatalf("repeated initialization replaced existing root: %+v, %v", secondExport, err)
	}
	installationID, err := vault.InstallationID()
	if err != nil {
		t.Fatalf("read installation binding for immutable trust tests: %v", err)
	}
	for _, mutation := range []struct {
		name  string
		query string
		args  []any
	}{
		{
			name:  "ca-key-update",
			query: `UPDATE installation_tls_authorities SET ca_private_key_der = server_private_key_der WHERE installation_id = ?`,
			args:  []any{installationID},
		},
		{
			name:  "delete",
			query: `DELETE FROM installation_tls_authorities WHERE installation_id = ?`,
			args:  []any{installationID},
		},
		{
			name:  "replace",
			query: `INSERT OR REPLACE INTO installation_tls_authorities SELECT * FROM installation_tls_authorities WHERE installation_id = ?`,
			args:  []any{installationID},
		},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			assertTLSMutationRejected(t, vault, mutation.query, mutation.args...)
		})
	}
	unchangedRoot, err := ExportRootCertificate(ctx, vault)
	if err != nil || unchangedRoot.Fingerprint != firstRoot.Fingerprint {
		t.Fatalf("rejected SQL mutations changed trust material: %+v, %v", unchangedRoot, err)
	}

	oldLeaf, err := CurrentServerCertificate(ctx, vault)
	if err != nil {
		t.Fatalf("read initial server certificate metadata: %v", err)
	}
	rotated, err := RotateServerCertificate(ctx, vault, SubjectAltNames{
		DNSNames: []string{"counter.local"}, IPAddresses: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("rotate leaf for changed local address: %v", err)
	}
	if rotated.Fingerprint == oldLeaf.Fingerprint || len(rotated.DNSNames) != 1 || rotated.DNSNames[0] != "counter.local" || len(rotated.IPAddresses) != 1 || rotated.IPAddresses[0] != "127.0.0.1" {
		t.Fatalf("rotated leaf metadata = %+v; want a fresh key/cert with exact new SANs", rotated)
	}
	afterRoot, err := ExportRootCertificate(ctx, vault)
	if err != nil || afterRoot.Fingerprint != firstRoot.Fingerprint {
		t.Fatalf("leaf rotation changed the installation CA: %+v, %v", afterRoot, err)
	}
	rotatedMaterial := readLocalTLSMaterial(t, vault)
	defer clear(rotatedMaterial.caPrivateKey)
	defer clear(rotatedMaterial.serverPrivateKey)
	if bytes.Equal(before.serverPrivateKey, rotatedMaterial.serverPrivateKey) {
		t.Fatal("leaf rotation reused the previous server private key")
	}
	rootPEM, _ := pem.Decode(afterRoot.PEM)
	root, _ := x509.ParseCertificate(rootPEM.Bytes)
	leaf, err := x509.ParseCertificate(rotatedMaterial.serverCertificate)
	if err != nil {
		t.Fatalf("parse rotated leaf: %v", err)
	}
	if err := verifyLeaf(root, leaf, "counter.local"); err != nil {
		t.Fatalf("existing trusted root rejected rotated leaf: %v", err)
	}
	renewed, err := RenewServerCertificate(ctx, vault)
	if err != nil {
		t.Fatalf("renew server certificate under same CA: %v", err)
	}
	if renewed.Fingerprint == rotated.Fingerprint || renewed.DNSNames[0] != "counter.local" {
		t.Fatalf("renewed server leaf = %+v; want a new certificate preserving SANs", renewed)
	}
	renewedMaterial := readLocalTLSMaterial(t, vault)
	defer clear(renewedMaterial.caPrivateKey)
	defer clear(renewedMaterial.serverPrivateKey)
	if bytes.Equal(rotatedMaterial.serverPrivateKey, renewedMaterial.serverPrivateKey) {
		t.Fatal("server certificate renewal reused the previous leaf private key")
	}
	renewedLeaf, err := x509.ParseCertificate(renewedMaterial.serverCertificate)
	if err != nil {
		t.Fatalf("parse renewed server certificate: %v", err)
	}
	if err := verifyLeaf(root, renewedLeaf, "counter.local"); err != nil {
		t.Fatalf("existing trusted root rejected renewed leaf: %v", err)
	}
}

func TestMalformedAndExpiredIdentityFailClosedWithoutRegeneration(t *testing.T) {
	ctx := context.Background()
	vault, _, _ := newLocalTLSVault(t, "corrupt")
	if _, err := Initialize(ctx, vault, SubjectAltNames{DNSNames: []string{"corrupt.local"}}); err != nil {
		t.Fatalf("initialize corrupt fixture: %v", err)
	}
	original := readLocalTLSMaterial(t, vault)
	defer clear(original.caPrivateKey)
	defer clear(original.serverPrivateKey)
	wrongKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate synthetic mismatched leaf key: %v", err)
	}
	defer clearECDSAKey(wrongKey)
	wrongKeyDER, err := x509.MarshalPKCS8PrivateKey(wrongKey)
	if err != nil {
		t.Fatalf("encode synthetic mismatched leaf key: %v", err)
	}
	if err := updateLocalTLSMaterial(ctx, vault, `UPDATE installation_tls_authorities SET server_private_key_der = ? WHERE installation_id = ?`, wrongKeyDER); err != nil {
		t.Fatalf("corrupt only synthetic server private key: %v", err)
	}
	clear(wrongKeyDER)
	if _, err := ExportRootCertificate(ctx, vault); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("mismatched server key export error = %v; want ErrInvalidIdentity", err)
	}
	if _, err := Initialize(ctx, vault, SubjectAltNames{DNSNames: []string{"replacement.local"}}); !errors.Is(err, ErrAlreadyInitialized) {
		t.Fatalf("corrupt existing identity was silently replaced: %v", err)
	}

	malformedVault, _, _ := newLocalTLSVault(t, "malformed")
	if _, err := Initialize(ctx, malformedVault, SubjectAltNames{DNSNames: []string{"malformed.local"}}); err != nil {
		t.Fatalf("initialize malformed-certificate fixture: %v", err)
	}
	if err := updateLocalTLSMaterial(ctx, malformedVault, `UPDATE installation_tls_authorities SET server_certificate_der = ? WHERE installation_id = ?`, []byte("not a DER certificate")); err != nil {
		t.Fatalf("corrupt synthetic server certificate: %v", err)
	}
	if _, err := ExportRootCertificate(ctx, malformedVault); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("malformed certificate export error = %v; want ErrInvalidIdentity", err)
	}

	mismatchedCAVault, _, _ := newLocalTLSVault(t, "mismatched-ca")
	mismatchedInstallationID, err := mismatchedCAVault.InstallationID()
	if err != nil {
		t.Fatalf("read mismatched CA fixture installation ID: %v", err)
	}
	wrongCAKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate synthetic mismatched CA key: %v", err)
	}
	wrongCAKeyDER, err := x509.MarshalPKCS8PrivateKey(wrongCAKey)
	if err != nil {
		t.Fatalf("encode synthetic mismatched CA key: %v", err)
	}
	defer clear(wrongCAKeyDER)
	defer clearECDSAKey(wrongCAKey)
	if err := insertLocalTLSMaterial(ctx, mismatchedCAVault, mismatchedInstallationID, localTLSMaterial{
		caCertificate: original.caCertificate, caPrivateKey: wrongCAKeyDER,
		serverCertificate: original.serverCertificate, serverPrivateKey: original.serverPrivateKey,
	}); err != nil {
		t.Fatalf("insert synthetic mismatched CA material: %v", err)
	}
	if _, err := ExportRootCertificate(ctx, mismatchedCAVault); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("mismatched CA key export error = %v; want ErrInvalidIdentity", err)
	}

	reboundVault, _, _ := newLocalTLSVault(t, "rebound-ca")
	reboundInstallationID, err := reboundVault.InstallationID()
	if err != nil {
		t.Fatalf("read rebound fixture installation ID: %v", err)
	}
	if err := insertLocalTLSMaterial(ctx, reboundVault, reboundInstallationID, original); err != nil {
		t.Fatalf("insert synthetic authority with the wrong installation binding: %v", err)
	}
	if _, err := ExportRootCertificate(ctx, reboundVault); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("rebound CA export error = %v; want ErrInvalidIdentity", err)
	}

	expiredVault, _, _ := newLocalTLSVault(t, "expired")
	installationID, err := expiredVault.InstallationID()
	if err != nil {
		t.Fatalf("read synthetic installation identifier: %v", err)
	}
	expired := makeExpiredMaterial(t, installationID)
	defer clear(expired.caPrivateKey)
	defer clear(expired.serverPrivateKey)
	if err := insertLocalTLSMaterial(ctx, expiredVault, installationID, expired); err != nil {
		t.Fatalf("insert expired synthetic certificate fixture: %v", err)
	}
	if _, err := ExportRootCertificate(ctx, expiredVault); !errors.Is(err, ErrInvalidIdentity) {
		t.Fatalf("expired identity export error = %v; want ErrInvalidIdentity", err)
	}
}

func TestLoopbackHTTPSUsesTrustedTLSAndNeverFallsBackToHTTP(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	vault, _, _ := newLocalTLSVault(t, "listener")
	root, err := Initialize(ctx, vault, SubjectAltNames{DNSNames: []string{"pos.local"}, IPAddresses: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("initialize loopback TLS identity: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on synthetic loopback address: %v", err)
	}
	defer listener.Close()
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- Serve(ctx, vault, listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "synthetic-tls-ok")
		}))
	}()
	address := "https://" + listener.Addr().String()
	rootPool := x509.NewCertPool()
	if !rootPool.AppendCertsFromPEM(root.PEM) {
		t.Fatal("trusted client could not load exported root PEM")
	}

	for _, version := range []uint16{tls.VersionTLS13, tls.VersionTLS12} {
		transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{
			RootCAs: rootPool, ServerName: "pos.local", MinVersion: version, MaxVersion: version,
		}}
		client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
		response, err := client.Get(address)
		if err != nil {
			transport.CloseIdleConnections()
			t.Fatalf("trusted HTTPS request at TLS version 0x%x: %v", version, err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode != http.StatusOK || string(body) != "synthetic-tls-ok" || response.TLS == nil || response.TLS.Version != version {
			transport.CloseIdleConnections()
			t.Fatalf("trusted HTTPS result at TLS 0x%x: status=%d body=%q TLS=%v readErr=%v", version, response.StatusCode, body, response.TLS, readErr)
		}
		transport.CloseIdleConnections()
	}

	for name, config := range map[string]*tls.Config{
		"untrusted-root": {RootCAs: x509.NewCertPool(), ServerName: "pos.local", MinVersion: tls.VersionTLS12},
		"wrong-host":     {RootCAs: rootPool, ServerName: "other.local", MinVersion: tls.VersionTLS12},
	} {
		transport := &http.Transport{Proxy: nil, TLSClientConfig: config}
		client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
		response, err := client.Get(address)
		if err == nil {
			if response != nil {
				_ = response.Body.Close()
			}
			transport.CloseIdleConnections()
			t.Errorf("%s client unexpectedly accepted loopback HTTPS certificate", name)
		} else {
			transport.CloseIdleConnections()
		}
	}
	plainTransport := &http.Transport{Proxy: nil}
	plainClient := &http.Client{Timeout: 3 * time.Second, Transport: plainTransport}
	plainResponse, plainErr := plainClient.Get("http://" + listener.Addr().String())
	if plainErr == nil {
		body, readErr := io.ReadAll(plainResponse.Body)
		_ = plainResponse.Body.Close()
		if readErr != nil || plainResponse.StatusCode != http.StatusBadRequest || strings.Contains(string(body), "synthetic-tls-ok") {
			plainTransport.CloseIdleConnections()
			t.Fatalf("plaintext request was not rejected by the HTTPS server: status=%d body=%q readErr=%v", plainResponse.StatusCode, body, readErr)
		}
	} else if plainResponse != nil {
		_ = plainResponse.Body.Close()
	}
	plainTransport.CloseIdleConnections()
	cancel()
	select {
	case err := <-serveResult:
		if err != nil {
			t.Fatalf("graceful HTTPS listener shutdown: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("HTTPS listener did not shut down after context cancellation")
	}
}

func TestLoopbackHTTPSLoadsIdentityThroughActiveStoreLease(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	vault, _, _ := newLocalTLSVault(t, "leased-listener")
	root, err := Initialize(ctx, vault, SubjectAltNames{IPAddresses: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("initialize leased loopback TLS identity: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on leased synthetic loopback address: %v", err)
	}
	defer listener.Close()
	leaseReady := make(chan struct{})
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- vault.WithStoreLease(ctx, func(lease *keycustody.StoreLease) error {
			if err := vault.WithStore(func(*storage.Store) error { return nil }); !errors.Is(err, keycustody.ErrStoreLeaseBusy) {
				return errors.New("ordinary Vault store access competed with the HTTPS serving lease")
			}
			close(leaseReady)
			return ServeWithLease(ctx, lease, listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "leased-synthetic-tls-ok")
			}))
		})
	}()
	select {
	case <-leaseReady:
	case <-time.After(2 * time.Second):
		t.Fatal("HTTPS serving lease did not start")
	}
	rootPool := x509.NewCertPool()
	if !rootPool.AppendCertsFromPEM(root.PEM) {
		t.Fatal("trusted client could not load exported root PEM")
	}
	transport := &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: rootPool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12}}
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	response, err := client.Get("https://" + listener.Addr().String())
	if err != nil {
		t.Fatalf("trusted HTTPS request through serving lease: %v", err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	transport.CloseIdleConnections()
	if readErr != nil || response.StatusCode != http.StatusOK || string(body) != "leased-synthetic-tls-ok" || response.TLS == nil {
		t.Fatalf("leased HTTPS result: status=%d body=%q TLS=%v readErr=%v", response.StatusCode, body, response.TLS, readErr)
	}
	cancel()
	select {
	case err := <-serveResult:
		if err != nil {
			t.Fatalf("graceful leased HTTPS shutdown: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("leased HTTPS listener did not shut down after context cancellation")
	}
}

func TestHTTPSListenerRejectsMissingIdentityAndNonLoopbackBeforeServing(t *testing.T) {
	ctx := context.Background()
	vault, _, _ := newLocalTLSVault(t, "listener-guard")
	if err := Serve(ctx, vault, syntheticAddressListener{address: &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 8443}}, http.NotFoundHandler()); !errors.Is(err, ErrLoopbackOnly) {
		t.Fatalf("non-loopback HTTPS listener error = %v; want ErrLoopbackOnly", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on isolated synthetic loopback: %v", err)
	}
	defer listener.Close()
	wrappedLoopback := syntheticAddressListener{inner: listener, address: listener.Addr()}
	if err := Serve(ctx, vault, wrappedLoopback, http.NotFoundHandler()); !errors.Is(err, ErrLoopbackOnly) {
		t.Fatalf("wrapped loopback listener error = %v; want ErrLoopbackOnly", err)
	}
	if err := Serve(ctx, vault, listener, http.NotFoundHandler()); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("HTTPS without explicit identity error = %v; want ErrNotInitialized", err)
	}
}

func TestEncryptedBackupRestoreRequiresNewTrustAuthority(t *testing.T) {
	ctx := context.Background()
	rootDirectory := t.TempDir()
	ownerPassphrase := "synthetic TLS backup owner passphrase"
	sourceDirectory := filepath.Join(rootDirectory, "source")
	sourceVault, recoveryCredential, err := keycustody.Initialize(ctx, sourceDirectory, ownerPassphrase)
	if err != nil {
		t.Fatalf("initialize synthetic TLS source installation: %v", err)
	}
	t.Cleanup(func() { _ = sourceVault.Close() })
	sourceRoot, err := Initialize(ctx, sourceVault, SubjectAltNames{DNSNames: []string{"source.local"}})
	if err != nil {
		t.Fatalf("initialize source trust authority: %v", err)
	}
	sourceMaterial := readLocalTLSMaterial(t, sourceVault)
	defer clear(sourceMaterial.caPrivateKey)
	defer clear(sourceMaterial.serverPrivateKey)
	backupDirectory := filepath.Join(rootDirectory, "encrypted-backup")
	manifest, err := sourceVault.CreateBackup(ctx, keycustody.BackupOptions{
		DestinationDir: backupDirectory, Sequence: 1, OwnerPassphrase: ownerPassphrase, RecoveryCredential: recoveryCredential,
	})
	if err != nil {
		t.Fatalf("create encrypted TLS backup: %v", err)
	}
	assertPrivateKeyBytesAbsent(t, sourceMaterial.caPrivateKey, sourceMaterial.serverPrivateKey, sourceDirectory, backupDirectory)

	restoredDirectory := filepath.Join(rootDirectory, "restored")
	restoredVault, _, _, err := keycustody.RestoreBackup(ctx, keycustody.RestoreBackupOptions{
		BackupDirectory: backupDirectory, BackupCredential: recoveryCredential, DestinationDirectory: restoredDirectory,
		NewOwnerPassphrase: "synthetic restored TLS owner passphrase",
		Confirmation:       keycustody.RestoreConfirmation{Confirmed: true, BackupID: manifest.BackupID, Sequence: manifest.Sequence},
	})
	if err != nil {
		t.Fatalf("restore encrypted synthetic TLS backup: %v", err)
	}
	t.Cleanup(func() { _ = restoredVault.Close() })
	newInstallationID, err := restoredVault.InstallationID()
	if err != nil {
		t.Fatalf("read restored installation identifier: %v", err)
	}
	if newInstallationID == sourceRoot.InstallationID {
		t.Fatal("portable restore reused the source installation identifier")
	}
	if _, err := ExportRootCertificate(ctx, restoredVault); !errors.Is(err, ErrInstallationMismatch) {
		t.Fatalf("restored source CA was silently activated: error=%v; want ErrInstallationMismatch", err)
	}
	newRoot, err := Initialize(ctx, restoredVault, SubjectAltNames{DNSNames: []string{"restored.local"}})
	if err != nil {
		t.Fatalf("explicitly initialize restored installation trust authority: %v", err)
	}
	if newRoot.InstallationID != newInstallationID || newRoot.Fingerprint == sourceRoot.Fingerprint {
		t.Fatalf("restored trust authority was not fresh: %+v", newRoot)
	}
	rows := countLocalTLSAuthorities(t, restoredVault)
	if rows != 2 {
		t.Fatalf("restored encrypted database retained %d TLS authority records; want the preserved source and explicit new identity", rows)
	}
}

type localTLSMaterial struct {
	caCertificate     []byte
	caPrivateKey      []byte
	serverCertificate []byte
	serverPrivateKey  []byte
}

type syntheticAddressListener struct {
	inner   net.Listener
	address net.Addr
}

func (listener syntheticAddressListener) Accept() (net.Conn, error) {
	if listener.inner != nil {
		return listener.inner.Accept()
	}
	return nil, errors.New("synthetic listener must not accept connections")
}

func (listener syntheticAddressListener) Close() error {
	if listener.inner != nil {
		return listener.inner.Close()
	}
	return nil
}

func (listener syntheticAddressListener) Addr() net.Addr { return listener.address }

func newLocalTLSVault(t *testing.T, name string) (*keycustody.Vault, string, string) {
	t.Helper()
	directory := filepath.Join(t.TempDir(), name)
	vault, _, err := keycustody.Initialize(context.Background(), directory, "synthetic owner passphrase "+name)
	if err != nil {
		t.Fatalf("initialize synthetic %s Vault: %v", name, err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	return vault, directory, "synthetic owner passphrase " + name
}

func readLocalTLSMaterial(t *testing.T, vault *keycustody.Vault) localTLSMaterial {
	t.Helper()
	ctx := context.Background()
	installationID, err := vault.InstallationID()
	if err != nil {
		t.Fatalf("read synthetic installation identifier: %v", err)
	}
	var material localTLSMaterial
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(ctx, `SELECT ca_certificate_der, ca_private_key_der, server_certificate_der, server_private_key_der FROM installation_tls_authorities WHERE installation_id = ?`, installationID).Scan(
				&material.caCertificate, &material.caPrivateKey, &material.serverCertificate, &material.serverPrivateKey,
			)
		})
	}); err != nil {
		t.Fatalf("read encrypted synthetic TLS fixture: %v", err)
	}
	return material
}

func updateLocalTLSMaterial(ctx context.Context, vault *keycustody.Vault, statement string, value []byte) error {
	installationID, err := vault.InstallationID()
	if err != nil {
		return err
	}
	return vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, statement, value, installationID)
			return err
		})
	})
}

func insertLocalTLSMaterial(ctx context.Context, vault *keycustody.Vault, installationID string, material localTLSMaterial) error {
	return vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO installation_tls_authorities (installation_id, format_version, ca_certificate_der, ca_private_key_der, server_certificate_der, server_private_key_der) VALUES (?, 1, ?, ?, ?, ?)`,
				installationID, material.caCertificate, material.caPrivateKey, material.serverCertificate, material.serverPrivateKey,
			)
			return err
		})
	})
}

func countLocalTLSAuthorities(t *testing.T, vault *keycustody.Vault) int {
	t.Helper()
	var count int
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(context.Background(), func(tx *sql.Tx) error {
			return tx.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM installation_tls_authorities`).Scan(&count)
		})
	}); err != nil {
		t.Fatalf("count encrypted TLS authority rows: %v", err)
	}
	return count
}

func assertTLSMutationRejected(t *testing.T, vault *keycustody.Vault, statement string, arguments ...any) {
	t.Helper()
	var statementErr error
	if err := vault.WithStore(func(store *storage.Store) error {
		return store.Transaction(context.Background(), func(tx *sql.Tx) error {
			_, statementErr = tx.ExecContext(context.Background(), statement, arguments...)
			return nil
		})
	}); err != nil {
		t.Fatalf("run isolated TLS immutability transaction: %v", err)
	}
	if statementErr == nil {
		t.Fatalf("SQL mutation unexpectedly succeeded: %s", statement)
	}
}

func verifyLeaf(root, leaf *x509.Certificate, serverName string) error {
	pool := x509.NewCertPool()
	pool.AddCert(root)
	_, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: serverName, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err
}

func makeExpiredMaterial(t *testing.T, installationID string) localTLSMaterial {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate expired test CA key: %v", err)
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate expired test server key: %v", err)
	}
	serial := big.NewInt(1)
	expiredAt := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	caTemplate := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "synthetic expired CA", SerialNumber: installationID},
		NotBefore: expiredAt.Add(-time.Hour), NotAfter: expiredAt,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true,
		MaxPathLen: 0, MaxPathLenZero: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create expired synthetic CA: %v", err)
	}
	caCertificate, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse expired synthetic CA: %v", err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{},
		NotBefore: expiredAt.Add(-time.Hour), NotAfter: expiredAt,
		DNSNames: []string{"expired.local"}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true,
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caCertificate, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create expired synthetic server certificate: %v", err)
	}
	caPrivate, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		t.Fatalf("encode expired synthetic CA key: %v", err)
	}
	serverPrivate, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatalf("encode expired synthetic server key: %v", err)
	}
	return localTLSMaterial{caCertificate: caDER, caPrivateKey: caPrivate, serverCertificate: serverDER, serverPrivateKey: serverPrivate}
}

func assertPrivateKeyBytesAbsent(t *testing.T, caPrivateKey, serverPrivateKey []byte, directories ...string) {
	t.Helper()
	if len(directories) == 0 {
		t.Fatal("private-key artifact scan requires paths and both synthetic keys")
	}
	for _, root := range directories {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
				return nil
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if bytes.Contains(contents, caPrivateKey) || bytes.Contains(contents, serverPrivateKey) {
				return errors.New("synthetic TLS private key appeared in plaintext artifact")
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan only synthetic TLS installation/backup artifacts: %v", err)
		}
	}
}
