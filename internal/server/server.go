package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

const shutdownTimeout = 5 * time.Second

var ErrInvalidTLSConfig = errors.New("servidor HTTPS requiere una configuración TLS válida")

func Run(ctx context.Context, address string, handler http.Handler) error {
	if ctx == nil {
		return errors.New("se requiere un contexto HTTP")
	}
	if handler == nil {
		return errors.New("se requiere un handler HTTP")
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("no se pudo escuchar en %q: %w", address, err)
	}
	defer listener.Close()

	return Serve(ctx, listener, handler)
}

func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	if ctx == nil {
		return errors.New("se requiere un contexto HTTP")
	}
	if listener == nil {
		return errors.New("se requiere un listener HTTP")
	}
	if handler == nil {
		return errors.New("se requiere un handler HTTP")
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	serveResult := make(chan error, 1)
	go func() {
		serveResult <- server.Serve(listener)
	}()

	select {
	case err := <-serveResult:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("error al servir HTTP: %w", err)
		}
		return nil
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			serveErr := <-serveResult
			if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				return errors.Join(
					fmt.Errorf("no se pudo cerrar el servidor HTTP de forma gradual: %w", err),
					fmt.Errorf("error al servir HTTP: %w", serveErr),
				)
			}
			return fmt.Errorf("no se pudo cerrar el servidor HTTP de forma gradual: %w", err)
		}

		err := <-serveResult
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("error al servir HTTP: %w", err)
		}
		return nil
	}
}

// ServeTLS serves the supplied handler only through a validated TLS listener.
// It never creates or falls back to a plaintext listener.
func ServeTLS(ctx context.Context, listener net.Listener, handler http.Handler, config *tls.Config) error {
	if err := validateTLSConfig(config); err != nil {
		return err
	}
	if listener == nil {
		return errors.New("se requiere un listener HTTPS")
	}
	return Serve(ctx, tls.NewListener(listener, config.Clone()), handler)
}

func validateTLSConfig(config *tls.Config) error {
	if config == nil || config.MinVersion < tls.VersionTLS12 || config.MinVersion > tls.VersionTLS13 ||
		(config.MaxVersion != 0 && (config.MaxVersion < config.MinVersion || config.MaxVersion > tls.VersionTLS13)) ||
		config.ClientAuth != tls.NoClientCert || config.GetCertificate != nil || config.GetConfigForClient != nil ||
		config.InsecureSkipVerify || config.Renegotiation != tls.RenegotiateNever ||
		len(config.Certificates) != 1 || len(config.CipherSuites) != 0 || len(config.CurvePreferences) != 0 {
		return ErrInvalidTLSConfig
	}
	for _, protocol := range config.NextProtos {
		if protocol != "http/1.1" {
			return ErrInvalidTLSConfig
		}
	}
	certificate := config.Certificates[0]
	if len(certificate.Certificate) != 1 || len(certificate.Certificate[0]) == 0 {
		return ErrInvalidTLSConfig
	}
	leaf, err := x509.ParseCertificate(certificate.Certificate[0])
	now := time.Now().UTC()
	if err != nil || !leaf.BasicConstraintsValid || leaf.IsCA || leaf.Subject.CommonName != "" ||
		leaf.KeyUsage != x509.KeyUsageDigitalSignature || !hasServerAuth(leaf.ExtKeyUsage) ||
		len(leaf.DNSNames)+len(leaf.IPAddresses) == 0 ||
		!now.Before(leaf.NotAfter) || now.Before(leaf.NotBefore) ||
		leaf.SignatureAlgorithm != x509.ECDSAWithSHA256 {
		return ErrInvalidTLSConfig
	}
	publicKey, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || publicKey.Curve != elliptic.P256() || publicKey.X == nil || publicKey.Y == nil || !publicKey.Curve.IsOnCurve(publicKey.X, publicKey.Y) {
		return ErrInvalidTLSConfig
	}
	privateKey, ok := certificate.PrivateKey.(*ecdsa.PrivateKey)
	if !ok || privateKey == nil || privateKey.Curve != elliptic.P256() || privateKey.D == nil ||
		privateKey.D.Sign() <= 0 || privateKey.D.Cmp(privateKey.Curve.Params().N) >= 0 ||
		privateKey.X == nil || privateKey.Y == nil || !privateKey.Curve.IsOnCurve(privateKey.X, privateKey.Y) ||
		privateKey.X.Cmp(publicKey.X) != 0 || privateKey.Y.Cmp(publicKey.Y) != 0 {
		return ErrInvalidTLSConfig
	}
	derivedX, derivedY := privateKey.Curve.ScalarBaseMult(privateKey.D.Bytes())
	if derivedX == nil || derivedY == nil || derivedX.Cmp(privateKey.X) != 0 || derivedY.Cmp(privateKey.Y) != 0 {
		return ErrInvalidTLSConfig
	}
	if certificate.Leaf != nil && !bytes.Equal(certificate.Leaf.Raw, leaf.Raw) {
		return ErrInvalidTLSConfig
	}
	return nil
}

func hasServerAuth(usages []x509.ExtKeyUsage) bool {
	if len(usages) != 1 {
		return false
	}
	return usages[0] == x509.ExtKeyUsageServerAuth
}
