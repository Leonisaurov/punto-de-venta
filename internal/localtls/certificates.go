package localtls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"sort"
	"strings"
	"time"
)

const (
	certificateFormatVersion  = 1
	maxSANEntries             = 32
	maxDNSNameBytes           = 253
	maxCertificateDERBytes    = 8192
	maxPrivateKeyDERBytes     = 4096
	certificateBackdate       = 5 * time.Minute
	caValidity                = 5 * 365 * 24 * time.Hour
	serverCertificateValidity = 90 * 24 * time.Hour
	maxSANValueBytes          = 2048
)

type SubjectAltNames struct {
	DNSNames    []string
	IPAddresses []string
}

type RootCertificate struct {
	InstallationID string
	PEM            []byte
	Fingerprint    string
	Subject        string
	SerialNumber   string
	NotBefore      time.Time
	NotAfter       time.Time
}

type ServerCertificateInfo struct {
	Fingerprint string
	DNSNames    []string
	IPAddresses []string
	NotBefore   time.Time
	NotAfter    time.Time
}

type normalizedSANs struct {
	dnsNames []string
	ipAddrs  []net.IP
	ipText   []string
}

type certificatePair struct {
	root       *x509.Certificate
	leaf       *x509.Certificate
	caKey      *ecdsa.PrivateKey
	serverKey  *ecdsa.PrivateKey
	serverInfo ServerCertificateInfo
}

func normalizeSANs(input SubjectAltNames) (normalizedSANs, error) {
	if len(input.DNSNames) > maxSANEntries || len(input.IPAddresses) > maxSANEntries ||
		len(input.DNSNames)+len(input.IPAddresses) == 0 || len(input.DNSNames)+len(input.IPAddresses) > maxSANEntries {
		return normalizedSANs{}, ErrInvalidSAN
	}
	result := normalizedSANs{
		dnsNames: make([]string, 0, len(input.DNSNames)),
		ipAddrs:  make([]net.IP, 0, len(input.IPAddresses)),
		ipText:   make([]string, 0, len(input.IPAddresses)),
	}
	dnsSeen := make(map[string]struct{}, len(input.DNSNames))
	totalSANBytes := 0
	for _, name := range input.DNSNames {
		if !validDNSName(name) {
			return normalizedSANs{}, ErrInvalidSAN
		}
		totalSANBytes += len(name)
		if totalSANBytes > maxSANValueBytes {
			return normalizedSANs{}, ErrInvalidSAN
		}
		if _, exists := dnsSeen[name]; exists {
			return normalizedSANs{}, ErrInvalidSAN
		}
		dnsSeen[name] = struct{}{}
		result.dnsNames = append(result.dnsNames, name)
	}
	ipSeen := make(map[netip.Addr]struct{}, len(input.IPAddresses))
	for _, value := range input.IPAddresses {
		if len(value) > net.IPv6len*2+7 {
			return normalizedSANs{}, ErrInvalidSAN
		}
		address, err := netip.ParseAddr(value)
		if err != nil || address.Zone() != "" || address.Is4In6() || address.IsUnspecified() ||
			address.IsMulticast() || address.IsLinkLocalUnicast() || address.String() != value ||
			address == netip.MustParseAddr("255.255.255.255") {
			return normalizedSANs{}, ErrInvalidSAN
		}
		if _, exists := ipSeen[address]; exists {
			return normalizedSANs{}, ErrInvalidSAN
		}
		totalSANBytes += len(address.AsSlice())
		if totalSANBytes > maxSANValueBytes {
			return normalizedSANs{}, ErrInvalidSAN
		}
		ipSeen[address] = struct{}{}
		result.ipAddrs = append(result.ipAddrs, net.IP(address.AsSlice()))
		result.ipText = append(result.ipText, address.String())
	}
	sort.Strings(result.dnsNames)
	for i := 0; i < len(result.ipText); i++ {
		for j := i + 1; j < len(result.ipText); j++ {
			if result.ipText[j] < result.ipText[i] {
				result.ipText[i], result.ipText[j] = result.ipText[j], result.ipText[i]
				result.ipAddrs[i], result.ipAddrs[j] = result.ipAddrs[j], result.ipAddrs[i]
			}
		}
	}
	return result, nil
}

func validDNSName(name string) bool {
	if name == "" || len(name) > maxDNSNameBytes || name != strings.ToLower(name) || strings.HasSuffix(name, ".") || strings.Contains(name, "*") {
		return false
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range []byte(label) {
			if !((character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || character == '-') {
				return false
			}
		}
	}
	return true
}

func createAuthority(installationID string, names normalizedSANs, now time.Time) (tlsRecord, error) {
	if now.IsZero() {
		return tlsRecord{}, ErrInvalidIdentity
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tlsRecord{}, ErrIdentityGeneration
	}
	defer clearECDSAKey(caKey)
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tlsRecord{}, ErrIdentityGeneration
	}
	defer clearECDSAKey(serverKey)
	if caKey.X.Cmp(serverKey.X) == 0 && caKey.Y.Cmp(serverKey.Y) == 0 {
		return tlsRecord{}, ErrIdentityGeneration
	}
	caSerial, err := randomSerialNumber()
	if err != nil {
		return tlsRecord{}, ErrIdentityGeneration
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "Punto de Venta installation root CA", SerialNumber: installationID},
		NotBefore:             now.Add(-certificateBackdate),
		NotAfter:              now.Add(caValidity),
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return tlsRecord{}, ErrIdentityGeneration
	}
	caCertificate, err := x509.ParseCertificate(caDER)
	if err != nil {
		clear(caDER)
		return tlsRecord{}, ErrIdentityGeneration
	}
	serverCertificate, err := createServerCertificate(caCertificate, caKey, &serverKey.PublicKey, names, now)
	if err != nil {
		clear(caDER)
		return tlsRecord{}, err
	}
	caPrivateDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		clear(caDER)
		clear(serverCertificate)
		return tlsRecord{}, ErrIdentityGeneration
	}
	serverPrivateDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		clear(caDER)
		clear(serverCertificate)
		clear(caPrivateDER)
		return tlsRecord{}, ErrIdentityGeneration
	}
	return tlsRecord{
		installationID:    installationID,
		formatVersion:     certificateFormatVersion,
		caCertificate:     caDER,
		caPrivateKey:      caPrivateDER,
		serverCertificate: serverCertificate,
		serverPrivateKey:  serverPrivateDER,
	}, nil
}

func createServerCertificate(ca *x509.Certificate, caKey *ecdsa.PrivateKey, publicKey *ecdsa.PublicKey, names normalizedSANs, now time.Time) ([]byte, error) {
	if ca == nil || caKey == nil || publicKey == nil || !now.Before(ca.NotAfter.Add(-time.Hour)) {
		return nil, ErrInvalidIdentity
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, ErrIdentityGeneration
	}
	notAfter := now.Add(serverCertificateValidity)
	if notAfter.After(ca.NotAfter.Add(-time.Hour)) {
		notAfter = ca.NotAfter.Add(-time.Hour)
	}
	if !notAfter.After(now.Add(-certificateBackdate)) {
		return nil, ErrInvalidIdentity
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{Organization: []string{"Punto de Venta local server"}},
		NotBefore:             now.Add(-certificateBackdate),
		NotAfter:              notAfter,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
		DNSNames:              append([]string(nil), names.dnsNames...),
		IPAddresses:           cloneIPs(names.ipAddrs),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		AuthorityKeyId:        bytes.Clone(ca.SubjectKeyId),
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, template, ca, publicKey, caKey)
	if err != nil {
		return nil, ErrIdentityGeneration
	}
	if len(certificateDER) == 0 || len(certificateDER) > maxCertificateDERBytes {
		clear(certificateDER)
		return nil, ErrIdentityGeneration
	}
	return certificateDER, nil
}

func randomSerialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 159)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, err
	}
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	return serial, nil
}

func parseP256PrivateKey(encoded []byte) (*ecdsa.PrivateKey, error) {
	if len(encoded) == 0 || len(encoded) > maxPrivateKeyDERBytes {
		return nil, errors.New("invalid private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(encoded)
	if err != nil {
		return nil, errors.New("invalid private key")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key == nil || key.Curve != elliptic.P256() || key.D == nil || key.D.Sign() <= 0 || key.D.Cmp(key.Curve.Params().N) >= 0 ||
		key.X == nil || key.Y == nil || !key.Curve.IsOnCurve(key.X, key.Y) {
		return nil, errors.New("invalid private key")
	}
	derivedX, derivedY := key.Curve.ScalarBaseMult(key.D.Bytes())
	if derivedX == nil || derivedY == nil || derivedX.Cmp(key.X) != 0 || derivedY.Cmp(key.Y) != 0 {
		return nil, errors.New("invalid private key")
	}
	return key, nil
}

func clearECDSAKey(key *ecdsa.PrivateKey) {
	if key == nil {
		return
	}
	if key.D != nil {
		key.D.SetInt64(0)
	}
	if key.X != nil {
		key.X.SetInt64(0)
	}
	if key.Y != nil {
		key.Y.SetInt64(0)
	}
}

func cloneIPs(addresses []net.IP) []net.IP {
	cloned := make([]net.IP, len(addresses))
	for i, address := range addresses {
		cloned[i] = bytes.Clone(address)
	}
	return cloned
}

func namesFromCertificate(certificate *x509.Certificate) (SubjectAltNames, error) {
	if certificate == nil || len(certificate.EmailAddresses) != 0 || len(certificate.URIs) != 0 {
		return SubjectAltNames{}, ErrInvalidIdentity
	}
	names := SubjectAltNames{DNSNames: append([]string(nil), certificate.DNSNames...)}
	for _, address := range certificate.IPAddresses {
		parsed, err := netip.ParseAddr(address.String())
		if err != nil || parsed.Is4In6() || !bytes.Equal(address, parsed.AsSlice()) {
			return SubjectAltNames{}, ErrInvalidIdentity
		}
		names.IPAddresses = append(names.IPAddresses, parsed.String())
	}
	if _, err := normalizeSANs(names); err != nil {
		return SubjectAltNames{}, ErrInvalidIdentity
	}
	return names, nil
}

func rootCertificateInfo(installationID string, certificate *x509.Certificate) (RootCertificate, error) {
	if certificate == nil || len(certificate.Raw) == 0 || len(certificate.Raw) > maxCertificateDERBytes {
		return RootCertificate{}, ErrInvalidIdentity
	}
	publicPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Raw})
	if len(publicPEM) == 0 {
		return RootCertificate{}, ErrInvalidIdentity
	}
	return RootCertificate{
		InstallationID: installationID,
		PEM:            publicPEM,
		Fingerprint:    certificateFingerprint(certificate.Raw),
		Subject:        certificate.Subject.String(),
		SerialNumber:   certificate.SerialNumber.String(),
		NotBefore:      certificate.NotBefore.UTC(),
		NotAfter:       certificate.NotAfter.UTC(),
	}, nil
}

func serverCertificateInfo(certificate *x509.Certificate) ServerCertificateInfo {
	info := ServerCertificateInfo{
		Fingerprint: certificateFingerprint(certificate.Raw),
		DNSNames:    append([]string(nil), certificate.DNSNames...),
		NotBefore:   certificate.NotBefore.UTC(),
		NotAfter:    certificate.NotAfter.UTC(),
	}
	for _, address := range certificate.IPAddresses {
		info.IPAddresses = append(info.IPAddresses, address.String())
	}
	return info
}

func certificateFingerprint(der []byte) string {
	digest := sha256.Sum256(der)
	encoded := strings.ToUpper(hex.EncodeToString(digest[:]))
	var fingerprint strings.Builder
	fingerprint.Grow(len(encoded) + 7)
	fingerprint.WriteString("SHA256:")
	for i := 0; i < len(encoded); i += 2 {
		if i > 0 {
			fingerprint.WriteByte(':')
		}
		fingerprint.WriteString(encoded[i : i+2])
	}
	return fingerprint.String()
}
